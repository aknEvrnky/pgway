// Package metrics aggregates data-plane proxy outcomes into fixed windows
// and reports them to the control plane. It is the DP-side half of the
// internal dashboard metrics pipeline (the CP-side store lives under
// application/controlplane/metrics).
package metrics

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/aknEvrnky/pgway/internal/application/core/domain"
	"github.com/aknEvrnky/pgway/internal/application/dataplane/agenthost"
	"github.com/aknEvrnky/pgway/internal/ports"
	"go.uber.org/zap"
)

// Defaults for the internal metrics pipeline. v1 keeps these fixed; they are
// package constants rather than config until a tuning need materializes.
const (
	// DefaultWindow is the aggregation bucket length.
	DefaultWindow = 10 * time.Second
	// DefaultReportInterval is how often completed windows are shipped to CP.
	DefaultReportInterval = 10 * time.Second
	// InProcessAgentID identifies the all-in-one pgway binary when the
	// aggregator reports straight into the in-process CP store.
	InProcessAgentID = "pgway-in-process"
	// maxPendingWindows bounds the retry buffer while CP is unreachable.
	// Windows beyond the cap are dropped oldest-first: dashboard metrics are
	// best-effort, never a reason to exhaust DP memory.
	maxPendingWindows = 50_000
)

type seriesKey struct {
	entrypoint string
	protocol   string
	result     string
	balancer   string
}

var (
	_ ports.ProxyStatsRecorder = (*Aggregator)(nil)
	_ ports.MetricsReporter    = LocalReporter{}
)

// Aggregator folds proxy observations into window-bucketed MetricWindows.
// The current (partial) bucket stays in memory until it completes; Collect
// rotates and drains completed buckets.
type Aggregator struct {
	window time.Duration
	now    func() time.Time

	mu           sync.Mutex
	currentStart time.Time
	current      map[seriesKey]*domain.MetricWindow
	done         []domain.MetricWindow
}

// NewAggregator returns an aggregator with DefaultWindow buckets.
func NewAggregator() *Aggregator {
	return &Aggregator{
		window:  DefaultWindow,
		now:     time.Now,
		current: make(map[seriesKey]*domain.MetricWindow),
	}
}

// RecordProxyStats folds one finished proxy attempt into its window.
func (a *Aggregator) RecordProxyStats(rec domain.ProxyObservation) {
	bucket := a.now().Truncate(a.window)

	a.mu.Lock()
	defer a.mu.Unlock()

	if !bucket.Equal(a.currentStart) {
		a.rotateLocked()
		a.currentStart = bucket
	}

	key := seriesKey{rec.Entrypoint, rec.Protocol, rec.Result, rec.Balancer}
	w, ok := a.current[key]
	if !ok {
		w = &domain.MetricWindow{
			Start:      bucket,
			Entrypoint: rec.Entrypoint,
			Protocol:   rec.Protocol,
			Result:     rec.Result,
			Balancer:   rec.Balancer,
		}
		a.current[key] = w
	}
	w.Observe(rec)
}

// Collect rotates a stale current bucket and returns all completed windows
// since the previous Collect. The current partial bucket is retained.
func (a *Aggregator) Collect(now time.Time) []domain.MetricWindow {
	a.mu.Lock()
	defer a.mu.Unlock()

	if len(a.current) > 0 && !a.currentStart.Add(a.window).After(now) {
		a.rotateLocked()
	}
	windows := a.done
	a.done = nil
	return windows
}

// rotateLocked folds the current bucket into the completed list. Caller holds mu.
func (a *Aggregator) rotateLocked() {
	if len(a.current) == 0 {
		a.currentStart = time.Time{}
		return
	}
	for _, w := range a.current {
		a.done = append(a.done, *w)
	}
	// Deterministic order keeps report payloads and tests stable.
	sort.Slice(a.done, func(i, j int) bool {
		if !a.done[i].Start.Equal(a.done[j].Start) {
			return a.done[i].Start.Before(a.done[j].Start)
		}
		return a.seriesOf(a.done[i]) < a.seriesOf(a.done[j])
	})
	a.current = make(map[seriesKey]*domain.MetricWindow)
	a.currentStart = time.Time{}
}

func (a *Aggregator) seriesOf(w domain.MetricWindow) string {
	return w.Entrypoint + "\x00" + w.Protocol + "\x00" + w.Result + "\x00" + w.Balancer
}

// LocalReporter reports into an in-process MetricsIngester; the composition
// root of the all-in-one binary uses it instead of a gRPC loopback.
type LocalReporter struct {
	Ingester ports.MetricsIngester
	AgentID  string
}

// ReportMetrics implements ports.MetricsReporter.
func (r LocalReporter) ReportMetrics(ctx context.Context, windows []domain.MetricWindow) error {
	return r.Ingester.IngestMetrics(ctx, r.AgentID, windows)
}

// RunReporter periodically ships completed windows until ctx is canceled.
// Delivery is at-least-once: failed batches are retained and retried on the
// next tick (bounded by maxPendingWindows). A rejected agent token is fatal,
// mirroring the heartbeat loop semantics.
func RunReporter(
	ctx context.Context,
	log *zap.Logger,
	reporter ports.MetricsReporter,
	agg *Aggregator,
	interval time.Duration,
) error {
	if log == nil {
		log = zap.NewNop()
	}
	if interval <= 0 {
		interval = DefaultReportInterval
	}

	var pending []domain.MetricWindow
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			pending = append(pending, agg.Collect(time.Now())...)
			if len(pending) == 0 {
				continue
			}

			if err := reporter.ReportMetrics(ctx, pending); err != nil {
				if isAuthRejected(err) {
					return err
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				log.Warn("metrics report failed; will retry", zap.Error(err), zap.Int("pending", len(pending)))
				if overflow := len(pending) - maxPendingWindows; overflow > 0 {
					pending = append(pending[:0], pending[overflow:]...)
					log.Warn("metrics pending buffer full; dropped oldest windows", zap.Int("dropped", overflow))
				}
			} else {
				pending = nil
			}
		}
	}
}

func isAuthRejected(err error) bool {
	return agenthost.IsAuthRejected(err)
}
