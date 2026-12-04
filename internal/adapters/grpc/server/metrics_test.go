package server

import (
	"context"
	"testing"
	"time"

	controlplanev1 "github.com/aknEvrnky/pgway/gen/pgway/controlplane/v1"
	"github.com/aknEvrnky/pgway/internal/application/core/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type mockIngester struct {
	agentID string
	windows []domain.MetricWindow
	err     error
}

func (m *mockIngester) IngestMetrics(_ context.Context, agentID string, windows []domain.MetricWindow) error {
	m.agentID = agentID
	m.windows = append(m.windows, windows...)
	return m.err
}

func validWindowPB(start time.Time) *controlplanev1.MetricWindow {
	buckets := make([]uint64, len(domain.MetricsDurationBounds())+1)
	buckets[4] = 2
	return &controlplanev1.MetricWindow{
		Start:      timestamppb.New(start),
		Entrypoint: "ep1",
		Protocol:   "http",
		Result:     "ok",
		Balancer:   "lb1",
		Requests:   2,
		BytesIn:    10,
		BytesOut:   20,
		Duration: &controlplanev1.Histogram{
			BucketCounts: buckets,
			SumSeconds:   0.2,
			Count:        2,
		},
	}
}

func TestMetricsServer_ReportMetrics(t *testing.T) {
	start := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)

	t.Run("requires agent principal", func(t *testing.T) {
		ing := &mockIngester{}
		srv := NewMetricsServer(ing)

		_, err := srv.ReportMetrics(ctxWithUser(domain.RoleAdmin, "a"), &controlplanev1.ReportMetricsRequest{})
		assertCode(t, err, codes.PermissionDenied)

		_, err = srv.ReportMetrics(context.Background(), &controlplanev1.ReportMetricsRequest{})
		assertCode(t, err, codes.Unauthenticated)
		assert.Empty(t, ing.windows)
	})

	t.Run("roundtrips windows with agent identity", func(t *testing.T) {
		ing := &mockIngester{}
		srv := NewMetricsServer(ing)

		resp, err := srv.ReportMetrics(ctxWithAgent("agent-7"), &controlplanev1.ReportMetricsRequest{
			Windows: []*controlplanev1.MetricWindow{validWindowPB(start)},
		})
		require.NoError(t, err)
		assert.EqualValues(t, 1, resp.GetAccepted())

		require.Len(t, ing.windows, 1)
		assert.Equal(t, "agent-7", ing.agentID)
		w := ing.windows[0]
		assert.True(t, w.Start.Equal(start))
		assert.Equal(t, "ep1", w.Entrypoint)
		assert.Equal(t, "lb1", w.Balancer)
		assert.Equal(t, uint64(2), w.Requests)
		assert.Equal(t, uint64(10), w.BytesIn)
		assert.Equal(t, uint64(20), w.BytesOut)
		assert.Equal(t, uint64(2), w.Duration.Count)
		assert.Equal(t, uint64(2), w.Duration.Counts[4])
		assert.InDelta(t, 0.2, w.Duration.Sum, 1e-9)
	})

	t.Run("empty batch is a no-op", func(t *testing.T) {
		ing := &mockIngester{}
		srv := NewMetricsServer(ing)

		resp, err := srv.ReportMetrics(ctxWithAgent("a1"), &controlplanev1.ReportMetricsRequest{})
		require.NoError(t, err)
		assert.EqualValues(t, 0, resp.GetAccepted())
		assert.Empty(t, ing.windows)
	})

	t.Run("invalid windows rejected", func(t *testing.T) {
		srv := NewMetricsServer(&mockIngester{})
		agentCtx := ctxWithAgent("a1")

		noStart := validWindowPB(start)
		noStart.Start = nil
		_, err := srv.ReportMetrics(agentCtx, &controlplanev1.ReportMetricsRequest{Windows: []*controlplanev1.MetricWindow{noStart}})
		assertCode(t, err, codes.InvalidArgument)

		noHist := validWindowPB(start)
		noHist.Duration = nil
		_, err = srv.ReportMetrics(agentCtx, &controlplanev1.ReportMetricsRequest{Windows: []*controlplanev1.MetricWindow{noHist}})
		assertCode(t, err, codes.InvalidArgument)

		shortHist := validWindowPB(start)
		shortHist.Duration.BucketCounts = shortHist.Duration.BucketCounts[:3]
		_, err = srv.ReportMetrics(agentCtx, &controlplanev1.ReportMetricsRequest{Windows: []*controlplanev1.MetricWindow{shortHist}})
		assertCode(t, err, codes.InvalidArgument)
	})

	t.Run("ingest failure maps to internal", func(t *testing.T) {
		srv := NewMetricsServer(&mockIngester{err: assert.AnError})
		_, err := srv.ReportMetrics(ctxWithAgent("a1"), &controlplanev1.ReportMetricsRequest{
			Windows: []*controlplanev1.MetricWindow{validWindowPB(start)},
		})
		assertCode(t, err, codes.Internal)
	})
}
