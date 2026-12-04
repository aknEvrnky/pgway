package metrics

import (
	"context"
	"testing"
	"time"

	"github.com/aknEvrnky/pgway/internal/application/core/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestStore(now time.Time) *Store {
	s := NewStore()
	s.now = func() time.Time { return now }
	return s
}

func window(start time.Time, entrypoint string, requests uint64, bytes ...int64) domain.MetricWindow {
	w := domain.MetricWindow{
		Start:      start,
		Entrypoint: entrypoint,
		Protocol:   "http",
		Result:     "ok",
		Requests:   requests,
	}
	if len(bytes) > 0 {
		w.BytesIn = uint64(bytes[0])
	}
	if len(bytes) > 1 {
		w.BytesOut = uint64(bytes[1])
	}
	return w
}

func TestIngest_RequiresAgent(t *testing.T) {
	s := NewStore()
	err := s.IngestMetrics(context.Background(), "", []domain.MetricWindow{window(time.Now(), "ep1", 1)})
	require.ErrorIs(t, err, ErrAgentRequired)
	assert.NoError(t, s.IngestMetrics(context.Background(), "a1", nil))
}

func TestIngest_DeduplicatesRetriedWindows(t *testing.T) {
	now := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	s := newTestStore(now)
	start := now.Add(-time.Minute)

	w := window(start, "ep1", 5)
	require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{w}))
	// Agent retry of the same completed window: dropped, not double-counted.
	require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{w}))

	// Force the window into m1 to observe merged totals.
	s.Rollup(now)
	sum, err := s.MetricsSummary(context.Background(), domain.MetricsSummaryQuery{Range: time.Hour})
	require.NoError(t, err)
	assert.Equal(t, uint64(5), sum.TotalRequests)
}

func TestRollup_CrossAgentMergeAndTiers(t *testing.T) {
	// 12:03:50 — raw windows from 12:02 are complete for the 12:02 minute.
	now := time.Date(2026, 9, 27, 12, 3, 50, 0, time.UTC)
	s := newTestStore(now)

	minute := now.Truncate(time.Minute).Add(-time.Minute) // 12:02
	a := window(minute.Add(10*time.Second), "ep1", 2)
	b := window(minute.Add(30*time.Second), "ep1", 3)
	c := window(minute.Add(20*time.Second), "ep1", 4)

	require.NoError(t, s.IngestMetrics(context.Background(), "agent-a", []domain.MetricWindow{a}))
	require.NoError(t, s.IngestMetrics(context.Background(), "agent-b", []domain.MetricWindow{b, c}))

	// Before rollup the raw tier keeps windows per agent; queries already
	// see them so the dashboard does not lag behind the rollup cadence.
	sum, err := s.MetricsSummary(context.Background(), domain.MetricsSummaryQuery{Range: time.Hour})
	require.NoError(t, err)
	assert.Equal(t, uint64(9), sum.TotalRequests, "raw windows are queryable before rollup")

	s.Rollup(now)

	sum, err = s.MetricsSummary(context.Background(), domain.MetricsSummaryQuery{Range: time.Hour})
	require.NoError(t, err)
	assert.Equal(t, uint64(9), sum.TotalRequests, "cross-agent windows of the same minute merge, no double count after rollup")

	// 1h range reads the m1 tier at 1m steps.
	series, err := s.MetricsSeries(context.Background(), domain.MetricsSeriesQuery{
		Metric: domain.MetricsMetricRequests, Range: time.Hour,
	})
	require.NoError(t, err)
	assert.Equal(t, time.Minute, series.Step)
	require.Len(t, series.Points, 60, "now=12:03:50 → minutes 12:03..11:04")

	var found float64
	for _, p := range series.Points {
		if p.Time.Equal(minute) {
			found = p.Value
		}
	}
	assert.InDelta(t, 9.0/60.0, found, 1e-9, "req/s = minute total / step seconds")
}

func TestRollup_M1ToF5(t *testing.T) {
	// 12:07 — the 12:00–12:05 block is complete.
	now := time.Date(2026, 9, 27, 12, 7, 0, 0, time.UTC)
	s := newTestStore(now)

	block := now.Truncate(5 * time.Minute).Add(-5 * time.Minute) // 12:00
	for m := range 5 {
		require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{
			window(block.Add(time.Duration(m)*time.Minute), "ep1", 10),
		}))
	}
	// One still-open minute stays in m1.
	openMinute := block.Add(5 * time.Minute) // 12:05
	require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{
		window(openMinute.Add(10*time.Second), "ep1", 7),
	}))

	s.Rollup(now)

	// 24h range reads m5 at 5m steps; the complete block holds 50 requests.
	series, err := s.MetricsSeries(context.Background(), domain.MetricsSeriesQuery{
		Metric: domain.MetricsMetricRequests, Range: 24 * time.Hour,
	})
	require.NoError(t, err)
	assert.Equal(t, 5*time.Minute, series.Step)

	var blockValue float64
	for _, p := range series.Points {
		if p.Time.Equal(block) {
			blockValue = p.Value
		}
	}
	assert.InDelta(t, 50.0/300.0, blockValue, 1e-9)

	// m1 keeps serving short ranges: complete block minutes stay in m1
	// alongside the open minute (50 + 7).
	sum, err := s.MetricsSummary(context.Background(), domain.MetricsSummaryQuery{Range: time.Hour})
	require.NoError(t, err)
	assert.Equal(t, uint64(57), sum.TotalRequests, "m1 retains rolled minutes until its own retention")

	// Rolling again is idempotent (windows already moved are gone from m1).
	s.Rollup(now.Add(time.Minute))
	series, err = s.MetricsSeries(context.Background(), domain.MetricsSeriesQuery{
		Metric: domain.MetricsMetricRequests, Range: 24 * time.Hour,
	})
	require.NoError(t, err)
	for _, p := range series.Points {
		if p.Time.Equal(block) {
			assert.InDelta(t, 50.0/300.0, p.Value, 1e-9, "no double rollup")
		}
	}
}

func TestRollup_LateWindowMergesIntoRolledMinute(t *testing.T) {
	now := time.Date(2026, 9, 27, 12, 2, 30, 0, time.UTC)
	s := newTestStore(now)

	minute := now.Truncate(time.Minute).Add(-2 * time.Minute) // 12:00
	require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{
		window(minute.Add(10*time.Second), "ep1", 1),
	}))
	s.Rollup(now)

	// A straggler report for the same minute arrives after the rollup.
	require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{
		window(minute.Add(40*time.Second), "ep1", 2),
	}))
	s.Rollup(now.Add(time.Second))

	sum, err := s.MetricsSummary(context.Background(), domain.MetricsSummaryQuery{Range: time.Hour})
	require.NoError(t, err)
	assert.Equal(t, uint64(3), sum.TotalRequests)
}

func TestRollup_PrunesRetention(t *testing.T) {
	now := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	s := newTestStore(now)

	old := now.Add(-25 * time.Hour)
	fresh := now.Add(-time.Hour)
	require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{
		window(old, "ep1", 1),
	}))
	s.Rollup(now.Add(-24 * time.Hour)) // rolls old into m1 at a time when it was fresh
	require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{
		window(fresh, "ep1", 1),
	}))

	s.Rollup(now)

	// The 25h-old window is pruned from m1; the fresh one (1h ago) was
	// rolled into m1 and remains queryable.
	sum, err := s.MetricsSummary(context.Background(), domain.MetricsSummaryQuery{Range: 6 * time.Hour})
	require.NoError(t, err)
	assert.Equal(t, uint64(1), sum.TotalRequests)
}

func TestSummary_EntrypointFilterAndReqPerSec(t *testing.T) {
	now := time.Date(2026, 9, 27, 12, 30, 0, 0, time.UTC)
	s := newTestStore(now)

	// 30 minutes of history: 60 requests on ep1, 30 on ep2.
	minute := now.Truncate(time.Minute)
	for m := range 30 {
		at := minute.Add(-time.Duration(30-m) * time.Minute)
		require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{
			window(at, "ep1", 2, 100, 50),
			window(at, "ep2", 1, 10, 5),
		}))
	}
	s.Rollup(now)

	sum, err := s.MetricsSummary(context.Background(), domain.MetricsSummaryQuery{Range: time.Hour, Entrypoint: "ep1"})
	require.NoError(t, err)
	assert.Equal(t, uint64(60), sum.TotalRequests)
	assert.Equal(t, uint64(3000), sum.BytesIn)
	assert.Equal(t, uint64(1500), sum.BytesOut)
	assert.InDelta(t, 60.0/1800.0, sum.ReqPerSec, 1e-9, "coverage-aware denominator (30m of data in a 1h range)")

	all, err := s.MetricsSummary(context.Background(), domain.MetricsSummaryQuery{Range: time.Hour})
	require.NoError(t, err)
	assert.Equal(t, uint64(90), all.TotalRequests)
}

func TestSummary_FreshStore(t *testing.T) {
	s := NewStore()
	sum, err := s.MetricsSummary(context.Background(), domain.MetricsSummaryQuery{Range: time.Hour})
	require.NoError(t, err)
	assert.Zero(t, sum.TotalRequests)
	assert.Zero(t, sum.ReqPerSec)
}

func TestSeries_MetricsAndZeroFill(t *testing.T) {
	now := time.Date(2026, 9, 27, 12, 5, 0, 0, time.UTC)
	s := newTestStore(now)

	minute := now.Truncate(time.Minute).Add(-time.Minute) // 12:04
	w := window(minute, "ep1", 60)
	w.Duration.Observe(0.1)
	w.Duration.Observe(0.5)
	w.BytesIn, w.BytesOut = 600, 300
	require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{w}))
	s.Rollup(now)

	tests := []struct {
		metric string
		want   float64
	}{
		{domain.MetricsMetricRequests, 1.0},
		{domain.MetricsMetricBytes, 15.0},
	}
	for _, tt := range tests {
		series, err := s.MetricsSeries(context.Background(), domain.MetricsSeriesQuery{
			Metric: tt.metric, Range: time.Hour,
		})
		require.NoError(t, err)
		require.Len(t, series.Points, 61)

		// Newest point is the current (still open) minute → zero.
		assert.Zero(t, series.Points[len(series.Points)-1].Value)
		var value float64
		for _, p := range series.Points {
			if p.Time.Equal(minute) {
				value = p.Value
			}
		}
		assert.InDelta(t, tt.want, value, 1e-9, tt.metric)
		assert.GreaterOrEqual(t, series.Points[0].Time, now.Add(-time.Hour), "points cover the range")
	}

	// Ascending time order.
	series, err := s.MetricsSeries(context.Background(), domain.MetricsSeriesQuery{
		Metric: domain.MetricsMetricRequests, Range: time.Hour,
	})
	require.NoError(t, err)
	for i := 1; i < len(series.Points); i++ {
		assert.True(t, series.Points[i-1].Time.Before(series.Points[i].Time))
	}
}

func TestSeries_LatencyP95(t *testing.T) {
	now := time.Date(2026, 9, 27, 12, 5, 0, 0, time.UTC)
	s := newTestStore(now)

	minute := now.Truncate(time.Minute).Add(-time.Minute)
	w := window(minute, "ep1", 0)
	for range 100 {
		w.Duration.Observe(0.1)
	}
	w.Requests = 100
	require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{w}))
	s.Rollup(now)

	series, err := s.MetricsSeries(context.Background(), domain.MetricsSeriesQuery{
		Metric: domain.MetricsMetricLatencyP95, Range: time.Hour,
	})
	require.NoError(t, err)
	assert.Equal(t, "s", series.Unit)

	var p95 float64
	for _, p := range series.Points {
		if p.Time.Equal(minute) {
			p95 = p.Value
		}
	}
	// All 100 observations sit in bucket (0.05, 0.1]; p95 interpolates
	// 95% into that bucket: 0.05 + 0.95*(0.1-0.05) — identical to
	// Prometheus histogram_quantile for a single populated bucket.
	assert.InDelta(t, 0.0975, p95, 1e-9)
}

func TestQueries_Validation(t *testing.T) {
	s := NewStore()

	_, err := s.MetricsSummary(context.Background(), domain.MetricsSummaryQuery{})
	require.Error(t, err)

	_, err = s.MetricsSeries(context.Background(), domain.MetricsSeriesQuery{Metric: "bogus", Range: time.Hour})
	require.Error(t, err)
}

func TestSeries_EntrypointFilter(t *testing.T) {
	now := time.Date(2026, 9, 27, 12, 5, 0, 0, time.UTC)
	s := newTestStore(now)

	minute := now.Truncate(time.Minute).Add(-time.Minute)
	require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{
		window(minute, "ep1", 10),
		window(minute, "ep2", 90),
	}))
	s.Rollup(now)

	series, err := s.MetricsSeries(context.Background(), domain.MetricsSeriesQuery{
		Metric: domain.MetricsMetricRequests, Range: time.Hour, Entrypoint: "ep2",
	})
	require.NoError(t, err)

	var value float64
	for _, p := range series.Points {
		if p.Time.Equal(minute) {
			value = p.Value
		}
	}
	assert.InDelta(t, 1.5, value, 1e-9, "90 req in a minute from ep2 only")
}

// Windows that have been ingested but not yet rolled into the 1-minute tier
// (the open minute, or the last window of a just-closed minute) must be
// visible to queries; otherwise the dashboard lags by up to two minutes.
func TestQueries_IncludeUnrolledRawWindows(t *testing.T) {
	now := time.Date(2026, 9, 27, 12, 5, 30, 0, time.UTC)
	s := newTestStore(now)
	minute := now.Truncate(time.Minute) // 12:05, open minute

	// Rolled history: 12:03 (60 req) is in m1 after Rollup.
	require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{
		window(minute.Add(-2*time.Minute), "ep1", 60, 600, 300),
	}))
	s.Rollup(now)

	// Fresh, unrolled: two 10s windows in the open minute plus a straggler
	// belonging to the already-closed 12:04 minute.
	w1 := window(minute, "ep1", 10, 100, 50)
	w1.Duration.Observe(0.2)
	w2 := window(minute.Add(10*time.Second), "ep1", 20, 200, 100)
	w2.Duration.Observe(0.2)
	straggler := window(minute.Add(-10*time.Second), "ep1", 30, 300, 150)
	require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{w1, w2, straggler}))

	sum, err := s.MetricsSummary(context.Background(), domain.MetricsSummaryQuery{Range: time.Hour})
	require.NoError(t, err)
	assert.Equal(t, uint64(120), sum.TotalRequests, "60 rolled + 60 unrolled")
	assert.Equal(t, uint64(1200), sum.BytesIn)
	assert.Equal(t, uint64(600), sum.BytesOut)

	series, err := s.MetricsSeries(context.Background(), domain.MetricsSeriesQuery{
		Metric: domain.MetricsMetricRequests, Range: time.Hour,
	})
	require.NoError(t, err)
	got := map[time.Time]float64{}
	for _, p := range series.Points {
		got[p.Time] = p.Value
	}
	assert.InDelta(t, 60.0/60, got[minute.Add(-2*time.Minute)], 1e-9)
	assert.InDelta(t, 30.0/60, got[minute.Add(-time.Minute)], 1e-9, "straggler in closed minute")
	assert.InDelta(t, 30.0/60, got[minute], 1e-9, "open minute")

	// Once rolled, nothing is double-counted.
	s.now = func() time.Time { return now.Add(time.Minute) }
	s.Rollup(now.Add(time.Minute))
	sum, err = s.MetricsSummary(context.Background(), domain.MetricsSummaryQuery{Range: time.Hour})
	require.NoError(t, err)
	assert.Equal(t, uint64(120), sum.TotalRequests)
}

func TestSeries_UnrolledRawWindowsLongRange(t *testing.T) {
	now := time.Date(2026, 9, 27, 12, 5, 30, 0, time.UTC)
	s := newTestStore(now)
	require.NoError(t, s.IngestMetrics(context.Background(), "a1", []domain.MetricWindow{
		window(now.Truncate(time.Minute), "ep1", 300),
	}))

	sum, err := s.MetricsSummary(context.Background(), domain.MetricsSummaryQuery{Range: 24 * time.Hour})
	require.NoError(t, err)
	assert.Equal(t, uint64(300), sum.TotalRequests)

	series, err := s.MetricsSeries(context.Background(), domain.MetricsSeriesQuery{
		Metric: domain.MetricsMetricRequests, Range: 24 * time.Hour,
	})
	require.NoError(t, err)
	assert.InDelta(t, 1.0, series.Points[len(series.Points)-1].Value, 1e-9, "300 req / 300 s step")
}
