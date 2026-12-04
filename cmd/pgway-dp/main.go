package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aknEvrnky/pgway/internal/adapters/agentstate"
	grpcclient "github.com/aknEvrnky/pgway/internal/adapters/grpc/client"
	"github.com/aknEvrnky/pgway/internal/adapters/http"
	"github.com/aknEvrnky/pgway/internal/adapters/probes"
	"github.com/aknEvrnky/pgway/internal/adapters/proxy/net"
	"github.com/aknEvrnky/pgway/internal/adapters/pubsub/memory"
	"github.com/aknEvrnky/pgway/internal/application/core/domain"
	"github.com/aknEvrnky/pgway/internal/application/dataplane/agenthost"
	"github.com/aknEvrnky/pgway/internal/application/dataplane/api"
	"github.com/aknEvrnky/pgway/internal/application/dataplane/consumer"
	dpmetrics "github.com/aknEvrnky/pgway/internal/application/dataplane/metrics"
	"github.com/aknEvrnky/pgway/internal/platform/config"
	"github.com/aknEvrnky/pgway/internal/platform/logger"
	"github.com/aknEvrnky/pgway/internal/platform/metrics"
	"github.com/aknEvrnky/pgway/internal/platform/tracing"
	"github.com/aknEvrnky/pgway/internal/platform/version"
	"go.uber.org/zap"
)

type changeWatcher struct {
	client *grpcclient.Client
	pub    *memory.PubSub
}

func (w changeWatcher) Watch(ctx context.Context, afterConnect func(context.Context) error) error {
	return w.client.Watch(ctx, w.pub, afterConnect)
}

func main() {
	configPath := flag.String("config", "", "path to config file (default: search /etc/pgway, $HOME/.pgway, .)")
	showVersion := flag.Bool("v", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		_, _ = fmt.Fprintln(os.Stdout, version.Line("pgway-dp"))
		return
	}

	if err := config.Load(*configPath); err != nil {
		zap.L().Fatal("load configuration", zap.Error(err))
	}

	cfg := config.Get()
	if err := logger.SetLevel(cfg.LogLevel); err != nil {
		zap.L().Fatal("set log level", zap.Error(err))
	}
	zap.L().Info("starting", zap.String("version", version.String()), zap.String("commit", version.Commit))

	stopMetrics, err := metrics.Setup(context.Background(), metrics.Config{
		Enabled:        cfg.Otel.Enabled,
		Endpoint:       cfg.Otel.Endpoint,
		ServiceName:    cfg.Otel.ServiceName,
		ExportInterval: cfg.Otel.ExportInterval,
		Insecure:       cfg.Otel.Insecure,
		Version:        version.String(),
	}, "pgway-dp")
	if err != nil {
		zap.L().Fatal("init metrics", zap.Error(err))
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := stopMetrics(shutdownCtx); err != nil {
			zap.L().Warn("metrics shutdown", zap.Error(err))
		}
	}()

	stopTracing, err := tracing.Setup(context.Background(), tracing.Config{
		Enabled:     cfg.Otel.Enabled && cfg.Otel.TracesEnabled,
		Endpoint:    cfg.Otel.Endpoint,
		ServiceName: cfg.Otel.ServiceName,
		Insecure:    cfg.Otel.Insecure,
		SampleRatio: cfg.Otel.TraceSampleRatio,
		Version:     version.String(),
	}, "pgway-dp")
	if err != nil {
		zap.L().Fatal("init tracing", zap.Error(err))
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := stopTracing(shutdownCtx); err != nil {
			zap.L().Warn("tracing shutdown", zap.Error(err))
		}
	}()

	lock, err := agentstate.NewLock(cfg.Agent.StatePath).Acquire()
	if err != nil {
		zap.L().Fatal("acquire agent lock", zap.Error(err))
	}
	defer lock.Close()

	cpClient, err := grpcclient.NewClient(cfg.GRPC.DialTarget(), "", grpcclient.KeepaliveConfig{
		Interval: cfg.GRPC.KeepaliveInterval,
		Timeout:  cfg.GRPC.KeepaliveTimeout,
	})
	if err != nil {
		zap.L().Fatal("connect to control plane", zap.Error(err), zap.String("addr", cfg.GRPC.DialTarget()))
	}
	defer cpClient.Close()

	runErr := make(chan error, 2)

	link := agenthost.NewLinkState(agenthost.LinkStateConfig{
		Strategy:             cfg.Dataplane.CPDisconnectStrategy,
		UnreachableThreshold: cfg.Dataplane.CPDisconnectUnreachableThreshold,
		RecoverThreshold:     cfg.Dataplane.CPDisconnectRecoverThreshold,
		Log:                  zap.L(),
	})

	// Probes start before bootstrap so liveness answers while CP is
	// unreachable at startup; readiness stays bootstrap_pending until the
	// first successful bootstrap.
	gate := probes.NewReadyGate(probes.ReadyGateConfig{
		Link:             link,
		RequireGRPC:      false,
		RequireBootstrap: true,
	})
	var probeAdapter *probes.Adapter
	if cfg.Probes.Enabled {
		probeAdapter = probes.New(cfg.Probes.ListenAddr, gate)
		go func() {
			// Log at the source: main's select reads runErr only after
			// bootstrap, which can wait forever while CP is down.
			if err := probeAdapter.Run(); err != nil {
				zap.L().Error("probes server failed", zap.Error(err))
				runErr <- err
			}
		}()
	}

	agent := domain.Agent{
		Id:      cfg.Agent.Name,
		Version: version.String(),
		Labels:  cfg.Agent.Labels,
	}
	if agent.Hostname == "" {
		hostname, err := os.Hostname()
		if err != nil {
			zap.L().Fatal("resolve hostname", zap.Error(err))
		}
		agent.Hostname = hostname
	}

	store := agentstate.NewStore(cfg.Agent.StatePath)
	boot, err := agenthost.BootstrapCredentialsWithRetry(
		context.Background(),
		zap.L(),
		store,
		cfg.Agent.RegistrationToken,
		agent,
		cpClient,
		agenthost.RetryOptions{},
	)
	if err != nil {
		zap.L().Fatal("agent bootstrap", zap.Error(err))
	}
	cpClient.SetToken(boot.AgentToken)
	zap.L().Info("agent ready", zap.String("agent_id", boot.AgentID))

	app := api.NewApplication(cpClient, cpClient, zap.L())
	ctx := context.Background()

	if err := agenthost.RetryTransient(ctx, zap.L(), "initial snapshot",
		func(c context.Context) error { return app.Bootstrap(c) },
		agenthost.IsAuthRejected,
		agenthost.RetryOptions{},
	); err != nil {
		zap.L().Fatal("bootstrap", zap.Error(err))
	}
	gate.MarkBootstrapped()

	proxyTransport := net.NewAdapter(net.TransportConfig{
		MaxIdleConns:        cfg.Proxy.MaxIdleConns,
		MaxIdleConnsPerHost: cfg.Proxy.MaxIdleConnsPerHost,
		IdleConnTimeout:     cfg.Proxy.IdleConnTimeout,
		DialTimeout:         cfg.Proxy.DialTimeout,
		DNSCacheEnabled:     cfg.Proxy.DNSCache.Enabled,
		DNSCacheTTL:         cfg.Proxy.DNSCache.TTL,
	})
	agg := dpmetrics.NewAggregator()
	httpAdapter, err := http.NewHttpAdapter(ctx, app, proxyTransport, int64(cfg.Proxy.MaxRequestBodyBytes), link, agg)
	if err != nil {
		zap.L().Fatal("init http adapter", zap.Error(err))
	}

	localBus := memory.NewPubSub(10)
	eventConsumer := consumer.NewConsumer(zap.L(), localBus, consumer.CoalesceConfig{
		Window:    cfg.Dataplane.EventCoalesceWindow,
		MaxBuffer: cfg.Dataplane.EventCoalesceMaxBuffer,
	}, app, httpAdapter)

	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	hbErr := make(chan error, 1)
	watchErr := make(chan error, 1)
	consumeErr := make(chan error, 1)
	metricsErr := make(chan error, 1)

	go func() {
		zap.L().Info("gateway started")
		runErr <- httpAdapter.Run(sigCtx)
	}()

	go func() {
		hbErr <- agenthost.RunHeartbeat(sigCtx, zap.L(), cpClient, cfg.Agent.HeartbeatInterval, agenthost.HeartbeatOptions{
			OnSuccess: link.TouchHeartbeat,
		})
	}()

	go func() {
		metricsErr <- dpmetrics.RunReporter(sigCtx, zap.L(), cpClient, agg, dpmetrics.DefaultReportInterval)
	}()

	go func() {
		consumeErr <- eventConsumer.ConsumeEvents(sigCtx)
	}()

	go func() {
		watchErr <- agenthost.RunWatch(sigCtx, zap.L(), changeWatcher{client: cpClient, pub: localBus}, func(c context.Context) error {
			return agenthost.Resync(c, app, httpAdapter)
		}, agenthost.WatchOptions{
			OnConnected:    link.MarkWatchUp,
			OnDisconnected: link.MarkWatchDown,
		})
	}()

	select {
	case <-sigCtx.Done():
	case err := <-runErr:
		zap.L().Error("server failed", zap.Error(err))
		stop()
	case err := <-hbErr:
		if err != nil && sigCtx.Err() == nil {
			zap.L().Error("heartbeat stopped", zap.Error(err))
			stop()
		}
	case err := <-metricsErr:
		if err != nil && sigCtx.Err() == nil {
			zap.L().Error("metrics reporter stopped", zap.Error(err))
			stop()
		}
	case err := <-watchErr:
		if err != nil && sigCtx.Err() == nil {
			zap.L().Error("watch stopped", zap.Error(err))
			stop()
		}
	case err := <-consumeErr:
		if err != nil && sigCtx.Err() == nil {
			zap.L().Error("event consumer stopped", zap.Error(err))
			stop()
		}
	}

	gate.MarkShuttingDown()

	deregCtx, deregCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := cpClient.Deregister(deregCtx); err != nil {
		zap.L().Warn("deregister agent", zap.Error(err))
	}
	deregCancel()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if probeAdapter != nil {
		if err := probeAdapter.Shutdown(shutdownCtx); err != nil {
			zap.L().Error("probes shutdown", zap.Error(err))
		}
	}

	if err := httpAdapter.Shutdown(shutdownCtx); err != nil {
		zap.L().Error("http shutdown", zap.Error(err))
	}
}
