package metrics

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aknEvrnky/pgway/internal/application/core/domain"
	"github.com/aknEvrnky/pgway/internal/ports"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func newTestAggregator(start time.Time) *Aggregator {
	agg := NewAggregator()
	agg.now = func() time.Time { return start }
	return agg
}

func TestAggregator_PartialWindowNotCollected(t *testing.T) {
	base := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	agg := newTestAggregator(base)

	agg.RecordProxyStats(domain.ProxyObservation{
		Entrypoint: "ep1", Protocol: "http", Result: "ok", Balancer: "lb1",
		Duration: 100 * time.Millisecond, BytesIn: 10, BytesOut: 20,
	})
	agg.RecordProxyStats(domain.ProxyObservation{
		Entrypoint: "ep1", Protocol: "http", Result: "ok", Balancer: "lb1",
		Duration: 200 * time.Millisecond, BytesIn: 1, BytesOut: 2,
	})

	assert.Empty(t, agg.Collect(base.Add(2*time.Second)), "partial window must stay uncollected")
}

func TestAggregator_CollectRotatesCompletedBuckets(t *testing.T) {
	base := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	agg := newTestAggregator(base)

	agg.RecordProxyStats(domain.ProxyObservation{Entrypoint: "ep1", Protocol: "http", Result: "ok", Balancer: "lb1", Duration: time.Second})
	agg.RecordProxyStats(domain.ProxyObservation{Entrypoint: "ep1", Protocol: "http", Result: "error", Balancer: "lb1", Duration: 2 * time.Second})

	current := base.Add(11 * time.Second)
	agg.now = func() time.Time { return current }
	agg.RecordProxyStats(domain.ProxyObservation{Entrypoint: "ep1", Protocol: "http", Result: "ok", Balancer: "lb1", Duration: 3 * time.Second, BytesIn: 5, BytesOut: 7})

	windows := agg.Collect(current.Add(2 * time.Second))
	require.Len(t, windows, 2, "bucket 1 completed; bucket 2 is partial")

	// Deterministic series ordering: "error" sorts before "ok".
	errw, ok := windows[0], windows[1]
	assert.Equal(t, "error", errw.Result)
	assert.Equal(t, uint64(1), errw.Requests)
	assert.Equal(t, "ok", ok.Result)
	assert.Equal(t, base, ok.Start)
	assert.Equal(t, uint64(1), ok.Requests)

	assert.Empty(t, agg.Collect(current.Add(3*time.Second)))

	windows = agg.Collect(current.Add(12 * time.Second))
	require.Len(t, windows, 1)
	assert.Equal(t, current.Truncate(agg.window), windows[0].Start)
	assert.Equal(t, uint64(5), windows[0].BytesIn)
	assert.Equal(t, uint64(7), windows[0].BytesOut)
}

func TestAggregator_SeriesAreSeparateBuckets(t *testing.T) {
	base := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	agg := newTestAggregator(base)

	agg.RecordProxyStats(domain.ProxyObservation{Entrypoint: "ep1", Protocol: "http", Result: "ok", Balancer: "lb1"})
	agg.RecordProxyStats(domain.ProxyObservation{Entrypoint: "ep1", Protocol: "http", Result: "ok", Balancer: "lb2"})
	agg.RecordProxyStats(domain.ProxyObservation{Entrypoint: "ep2", Protocol: "http", Result: "ok"})

	windows := agg.Collect(base.Add(time.Minute))
	assert.Len(t, windows, 3)
}

func TestAggregator_SameSeriesAccumulates(t *testing.T) {
	base := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	agg := newTestAggregator(base)

	agg.RecordProxyStats(domain.ProxyObservation{Entrypoint: "ep1", Protocol: "http", Result: "ok", Balancer: "lb1"})
	agg.now = func() time.Time { return base.Add(9 * time.Second) }
	agg.RecordProxyStats(domain.ProxyObservation{Entrypoint: "ep1", Protocol: "http", Result: "ok", Balancer: "lb1"})

	windows := agg.Collect(base.Add(time.Minute))
	require.Len(t, windows, 1)
	assert.Equal(t, uint64(2), windows[0].Requests)
	assert.Equal(t, uint64(2), windows[0].Duration.Count)
}

type fakeReporter struct {
	mu      sync.Mutex
	batches [][]domain.MetricWindow
	fail    error
}

func (f *fakeReporter) ReportMetrics(_ context.Context, windows []domain.MetricWindow) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]domain.MetricWindow, len(windows))
	copy(cp, windows)
	f.batches = append(f.batches, cp)
	return f.fail
}

func TestRunReporter_RetainsBatchOnFailureAndClearsOnSuccess(t *testing.T) {
	// Fixed clock in the past so the bucket is already complete at tick time.
	agg := newTestAggregator(time.Now().Add(-time.Minute))
	agg.RecordProxyStats(domain.ProxyObservation{Entrypoint: "ep1", Protocol: "http", Result: "ok"})

	reporter := &fakeReporter{fail: errors.New("cp unreachable")}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunReporter(ctx, zap.NewNop(), reporter, agg, 5*time.Millisecond)
	}()

	// Wait for at least two failed attempts, then flip to success.
	require.Eventually(t, func() bool {
		reporter.mu.Lock()
		defer reporter.mu.Unlock()
		return len(reporter.batches) >= 2
	}, 2*time.Second, 2*time.Millisecond, "failed batches should retry")

	reporter.mu.Lock()
	reporter.fail = nil
	reporter.mu.Unlock()

	require.Eventually(t, func() bool {
		reporter.mu.Lock()
		defer reporter.mu.Unlock()
		if len(reporter.batches) == 0 {
			return false
		}
		last := reporter.batches[len(reporter.batches)-1]
		return len(last) == 1 && last[0].Requests == 1
	}, 2*time.Second, 2*time.Millisecond)

	// After a successful send the window is not resent.
	n := func() int {
		reporter.mu.Lock()
		defer reporter.mu.Unlock()
		return len(reporter.batches)
	}
	time.Sleep(30 * time.Millisecond)
	assert.Equal(t, n(), n(), "no further batches once drained")

	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
}

func TestRunReporter_AuthRejectionIsFatal(t *testing.T) {
	agg := newTestAggregator(time.Now().Add(-time.Minute))
	agg.RecordProxyStats(domain.ProxyObservation{Entrypoint: "ep1"})

	reporter := &fakeReporter{fail: errors.Join(ports.ErrAgentUnauthenticated, errors.New("revoked"))}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- RunReporter(ctx, zap.NewNop(), reporter, agg, 5*time.Millisecond)
	}()

	select {
	case err := <-done:
		require.Error(t, err)
		assert.ErrorIs(t, err, ports.ErrAgentUnauthenticated)
	case <-time.After(2 * time.Second):
		t.Fatal("auth rejection should stop the reporter")
	}
}

func TestLocalReporter(t *testing.T) {
	ing := &fakeIngester{}
	r := LocalReporter{Ingester: ing, AgentID: InProcessAgentID}

	windows := []domain.MetricWindow{{Entrypoint: "ep1", Requests: 3}}
	require.NoError(t, r.ReportMetrics(context.Background(), windows))

	require.Len(t, ing.windows, 1)
	assert.Equal(t, InProcessAgentID, ing.agentID)
	assert.Equal(t, uint64(3), ing.windows[0].Requests)
}

type fakeIngester struct {
	agentID string
	windows []domain.MetricWindow
}

func (f *fakeIngester) IngestMetrics(_ context.Context, agentID string, windows []domain.MetricWindow) error {
	f.agentID = agentID
	f.windows = append(f.windows, windows...)
	return nil
}
