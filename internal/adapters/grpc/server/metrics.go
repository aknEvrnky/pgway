package server

import (
	"context"

	controlplanev1 "github.com/aknEvrnky/pgway/gen/pgway/controlplane/v1"
	"github.com/aknEvrnky/pgway/internal/application/core/domain"
	"github.com/aknEvrnky/pgway/internal/ports"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// MetricsServer adapts the agent metrics reporting RPC onto the CP ingester.
type MetricsServer struct {
	controlplanev1.UnimplementedMetricsServiceServer

	ingester ports.MetricsIngester
}

func NewMetricsServer(ingester ports.MetricsIngester) *MetricsServer {
	return &MetricsServer{ingester: ingester}
}

func (s *MetricsServer) ReportMetrics(ctx context.Context, req *controlplanev1.ReportMetricsRequest) (*controlplanev1.ReportMetricsResponse, error) {
	if err := requireAgent(ctx); err != nil {
		return nil, err
	}

	principal, _ := ports.PrincipalFromContext(ctx)
	windows := make([]domain.MetricWindow, 0, len(req.GetWindows()))
	for _, pb := range req.GetWindows() {
		w, err := windowFromProto(pb)
		if err != nil {
			return nil, err
		}
		windows = append(windows, w)
	}

	if err := s.ingester.IngestMetrics(ctx, principal.Agent.Id, windows); err != nil {
		return nil, status.Errorf(codes.Internal, "ingest: %v", err)
	}

	return &controlplanev1.ReportMetricsResponse{Accepted: int32(len(windows))}, nil
}

func windowFromProto(pb *controlplanev1.MetricWindow) (domain.MetricWindow, error) {
	if pb.GetStart() == nil {
		return domain.MetricWindow{}, status.Error(codes.InvalidArgument, "metric window start is required")
	}
	h := pb.GetDuration()
	if h == nil {
		return domain.MetricWindow{}, status.Error(codes.InvalidArgument, "metric window duration histogram is required")
	}
	if len(h.GetBucketCounts()) != len(domain.MetricsDurationBounds())+1 {
		return domain.MetricWindow{}, status.Errorf(codes.InvalidArgument,
			"histogram bucket_counts must have %d entries", len(domain.MetricsDurationBounds())+1)
	}

	w := domain.MetricWindow{
		Start:      pb.GetStart().AsTime(),
		Entrypoint: pb.GetEntrypoint(),
		Protocol:   pb.GetProtocol(),
		Result:     pb.GetResult(),
		Balancer:   pb.GetBalancer(),
		Requests:   pb.GetRequests(),
		BytesIn:    pb.GetBytesIn(),
		BytesOut:   pb.GetBytesOut(),
	}
	for i, c := range h.GetBucketCounts() {
		w.Duration.Counts[i] = c
	}
	w.Duration.Sum = h.GetSumSeconds()
	w.Duration.Count = h.GetCount()
	return w, nil
}
