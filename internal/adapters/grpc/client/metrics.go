package client

import (
	"context"

	controlplanev1 "github.com/aknEvrnky/pgway/gen/pgway/controlplane/v1"
	"github.com/aknEvrnky/pgway/internal/application/core/domain"
	"github.com/aknEvrnky/pgway/internal/ports"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var _ ports.MetricsReporter = (*Client)(nil)

// ReportMetrics ships completed metric windows; identity comes from the
// agent bearer token. Unauthenticated responses surface as
// ports.ErrAgentUnauthenticated so the reporter loop can stop fatally.
func (c *Client) ReportMetrics(ctx context.Context, windows []domain.MetricWindow) error {
	pb := &controlplanev1.ReportMetricsRequest{Windows: make([]*controlplanev1.MetricWindow, 0, len(windows))}
	for _, w := range windows {
		pb.Windows = append(pb.Windows, windowToProto(w))
	}
	_, err := c.metrics.ReportMetrics(ctx, pb)
	return mapAgentAuth(err)
}

func windowToProto(w domain.MetricWindow) *controlplanev1.MetricWindow {
	h := &controlplanev1.Histogram{
		BucketCounts: make([]uint64, len(w.Duration.Counts)),
		SumSeconds:   w.Duration.Sum,
		Count:        w.Duration.Count,
	}
	for i, count := range w.Duration.Counts {
		h.BucketCounts[i] = count
	}
	return &controlplanev1.MetricWindow{
		Start:      timestamppb.New(w.Start),
		Entrypoint: w.Entrypoint,
		Protocol:   w.Protocol,
		Result:     w.Result,
		Balancer:   w.Balancer,
		Requests:   w.Requests,
		BytesIn:    w.BytesIn,
		BytesOut:   w.BytesOut,
		Duration:   h,
	}
}
