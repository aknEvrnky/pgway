package client

import (
	"context"
	"testing"
	"time"

	controlplanev1 "github.com/aknEvrnky/pgway/gen/pgway/controlplane/v1"
	"github.com/aknEvrnky/pgway/internal/application/core/domain"
	"github.com/aknEvrnky/pgway/internal/ports"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type stubMetricsService struct {
	controlplanev1.MetricsServiceClient
	got     *controlplanev1.ReportMetricsRequest
	respErr error
}

func (s *stubMetricsService) ReportMetrics(_ context.Context, req *controlplanev1.ReportMetricsRequest, _ ...grpc.CallOption) (*controlplanev1.ReportMetricsResponse, error) {
	if s.respErr != nil {
		return nil, s.respErr
	}
	s.got = req
	return &controlplanev1.ReportMetricsResponse{Accepted: int32(len(req.GetWindows()))}, nil
}

func TestReportMetrics_SerializesWindows(t *testing.T) {
	stub := &stubMetricsService{}
	c := &Client{}
	c.metrics = stub

	start := time.Date(2026, 9, 27, 12, 0, 10, 0, time.UTC)
	w := domain.MetricWindow{
		Start: start, Entrypoint: "ep1", Protocol: "connect", Result: "ok", Balancer: "lb1",
		Requests: 5, BytesIn: 100, BytesOut: 200,
	}
	w.Duration.Observe(0.1)
	w.Duration.Observe(0.3)

	require.NoError(t, c.ReportMetrics(context.Background(), []domain.MetricWindow{w}))

	require.Len(t, stub.got.GetWindows(), 1)
	pb := stub.got.GetWindows()[0]
	assert.True(t, pb.GetStart().AsTime().Equal(start))
	assert.Equal(t, "ep1", pb.GetEntrypoint())
	assert.Equal(t, uint64(5), pb.GetRequests())
	assert.Equal(t, uint64(100), pb.GetBytesIn())
	assert.Equal(t, uint64(200), pb.GetBytesOut())
	require.Len(t, pb.GetDuration().GetBucketCounts(), len(domain.MetricsDurationBounds())+1)
	assert.Equal(t, uint64(2), pb.GetDuration().GetCount())
}

func TestReportMetrics_MapsUnauthenticated(t *testing.T) {
	c := &Client{}
	c.metrics = &stubMetricsService{respErr: status.Error(codes.Unauthenticated, "token revoked")}

	err := c.ReportMetrics(context.Background(), []domain.MetricWindow{{Entrypoint: "ep1"}})
	require.Error(t, err)
	assert.ErrorIs(t, err, ports.ErrAgentUnauthenticated)
}

func TestReportMetrics_LeavesTransientErrorsUntouched(t *testing.T) {
	c := &Client{}
	c.metrics = &stubMetricsService{respErr: status.Error(codes.Unavailable, "cp restarting")}

	err := c.ReportMetrics(context.Background(), []domain.MetricWindow{{Entrypoint: "ep1"}})
	require.Error(t, err)
	assert.NotErrorIs(t, err, ports.ErrAgentUnauthenticated)
}
