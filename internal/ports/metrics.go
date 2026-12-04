package ports

import (
	"context"

	"github.com/aknEvrnky/pgway/internal/application/core/domain"
)

// ProxyStatsRecorder records finished proxy attempts into the internal
// dashboard metrics pipeline. Implemented by the data-plane aggregator;
// hot-path handlers call it next to the OTel instruments.
type ProxyStatsRecorder interface {
	RecordProxyStats(rec domain.ProxyObservation)
}

// MetricsReporter ships completed metric windows to the control plane.
// Agent identity is bound at the implementation (bearer token over gRPC,
// fixed local agent ID for the all-in-one in-process wiring).
type MetricsReporter interface {
	ReportMetrics(ctx context.Context, windows []domain.MetricWindow) error
}

// MetricsIngester receives metric windows reported by one agent. The gRPC
// MetricsService derives the agent ID from the authenticated principal.
type MetricsIngester interface {
	IngestMetrics(ctx context.Context, agentID string, windows []domain.MetricWindow) error
}

// MetricsQuery serves dashboard metric reads.
type MetricsQuery interface {
	MetricsSummary(ctx context.Context, q domain.MetricsSummaryQuery) (domain.MetricsSummary, error)
	MetricsSeries(ctx context.Context, q domain.MetricsSeriesQuery) (domain.MetricsSeries, error)
}
