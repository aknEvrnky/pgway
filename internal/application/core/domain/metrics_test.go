package domain

import (
	"encoding/json"
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHistogramBucket(t *testing.T) {
	tests := []struct {
		name    string
		seconds float64
		want    int
	}{
		{"zero", 0, 0},
		{"first bound inclusive", 0.005, 0},
		{"just above first", 0.0051, 1},
		{"mid bucket", 0.4, 6},
		{"exact bound", 1, 7},
		{"below max", 299.9, 13},
		{"max inclusive", 300, 13},
		{"overflow", 300.1, 14},
		{"huge", 9999, 14},
		{"negative clamped", -1, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, histogramBucket(tt.seconds))
		})
	}
}

func TestWindowHistogram_Observe(t *testing.T) {
	var h WindowHistogram
	h.Observe(0.1)
	h.Observe(0.2)
	h.Observe(0.3)

	assert.Equal(t, uint64(3), h.Count)
	assert.InDelta(t, 0.6, h.Sum, 1e-9)
	assert.Equal(t, uint64(1), h.Counts[4]) // (0.05, 0.1]
	assert.Equal(t, uint64(1), h.Counts[5]) // (0.1, 0.25]
	assert.Equal(t, uint64(1), h.Counts[6]) // (0.25, 0.5]
}

func TestWindowHistogram_Percentile(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		var h WindowHistogram
		assert.Equal(t, float64(0), h.Percentile(0.95))
	})

	t.Run("single bucket interpolates within bounds", func(t *testing.T) {
		var h WindowHistogram
		for range 4 {
			h.Observe(0.3) // (0.25, 0.5]
		}
		// rank = 0.5*4 = 2 of 4 in a bucket spanning [0.25, 0.5] → 0.375
		assert.InDelta(t, 0.375, h.Percentile(0.5), 1e-9)
	})

	t.Run("cross bucket cumulative", func(t *testing.T) {
		var h WindowHistogram
		h.Observe(0.005) // bucket 0, spans [0, 0.005]
		h.Observe(0.05)  // bucket 3, spans (0.025, 0.05]
		h.Observe(0.25)  // bucket 5, spans (0.1, 0.25]
		h.Observe(0.5)   // bucket 6, spans (0.25, 0.5]

		// p25 = rank 1 → single count in bucket 0 interpolates to its upper bound
		assert.InDelta(t, 0.005, h.Percentile(0.25), 1e-9)
		// p50 = rank 2 → bucket 3 upper bound
		assert.InDelta(t, 0.05, h.Percentile(0.5), 1e-9)
		// p100 = rank 4 → bucket 6 upper bound
		assert.InDelta(t, 0.5, h.Percentile(1.0), 1e-9)
	})

	t.Run("overflow capped at max", func(t *testing.T) {
		var h WindowHistogram
		h.Observe(400)
		assert.InDelta(t, MetricsMaxDuration, h.Percentile(0.99), 1e-9)
	})

	t.Run("q clamped", func(t *testing.T) {
		var h WindowHistogram
		h.Observe(2) // bucket 8, spans (1, 2.5]
		assert.InDelta(t, 2.5, h.Percentile(5), 1e-9)
		assert.InDelta(t, 1.0, h.Percentile(-1), 1e-9)
	})
}

func TestWindowHistogram_Merge(t *testing.T) {
	var a, b WindowHistogram
	a.Observe(0.1)
	a.Observe(0.7)
	b.Observe(0.2)
	b.Observe(301)

	var want WindowHistogram
	want.Observe(0.1)
	want.Observe(0.7)
	want.Observe(0.2)
	want.Observe(301)

	a.Merge(b)
	assert.Equal(t, want, a)
}

// Merge must be associative and lossless so tier rollups (many small windows
// into one big window) never distort percentiles.
func TestWindowHistogram_MergeLosslessRollup(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	observations := make([]float64, 0, 500)
	for range 500 {
		observations = append(observations, rng.ExpFloat64())
	}

	var one WindowHistogram
	for _, v := range observations {
		one.Observe(v)
	}

	// Split into 10 windows of 50, merge them in a different order.
	var merged WindowHistogram
	for offset := 9; offset >= 0; offset-- {
		var w WindowHistogram
		for i := 0; i < 50; i++ {
			w.Observe(observations[offset*50+i])
		}
		merged.Merge(w)
	}

	assert.Equal(t, one.Count, merged.Count)
	assert.InDelta(t, one.Sum, merged.Sum, 1e-9)
	assert.Equal(t, one.Counts, merged.Counts)
	for _, q := range []float64{0.5, 0.95, 0.99} {
		assert.InDelta(t, one.Percentile(q), merged.Percentile(q), 1e-9)
	}
}

func TestMetricWindow_ObserveMerge(t *testing.T) {
	base := time.Now()
	w := MetricWindow{Start: base, Entrypoint: "ep1", Protocol: "http", Result: "ok"}
	w.Observe(ProxyObservation{
		Entrypoint: "ep1", Protocol: "http", Result: "ok", Balancer: "lb1",
		Duration: 100 * time.Millisecond, BytesIn: 10, BytesOut: 20,
	})

	other := MetricWindow{Start: base, Entrypoint: "ep1", Protocol: "http", Result: "ok"}
	other.Observe(ProxyObservation{
		Duration: 200 * time.Millisecond, BytesIn: 1, BytesOut: 2,
	})

	w.Merge(other)
	assert.Equal(t, uint64(2), w.Requests)
	assert.Equal(t, uint64(11), w.BytesIn)
	assert.Equal(t, uint64(22), w.BytesOut)
	assert.Equal(t, uint64(2), w.Duration.Count)
}

func TestMetricWindow_ObserveNegativeBytes(t *testing.T) {
	w := MetricWindow{}
	w.Observe(ProxyObservation{BytesIn: -5, BytesOut: -5})
	assert.Equal(t, uint64(1), w.Requests)
	assert.Zero(t, w.BytesIn)
	assert.Zero(t, w.BytesOut)
}

func TestMetricsSummaryQuery_Validate(t *testing.T) {
	assert.NoError(t, MetricsSummaryQuery{Range: time.Hour}.Validate())
	err := MetricsSummaryQuery{}.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "range")
}

func TestMetricsSeriesQuery_Validate(t *testing.T) {
	valid := MetricsSeriesQuery{Metric: MetricsMetricRequests, Range: time.Hour}
	assert.NoError(t, valid.Validate())

	err := MetricsSeriesQuery{Metric: "bogus", Range: time.Hour}.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "metric")

	err = MetricsSeriesQuery{Metric: MetricsMetricBytes}.Validate()
	require.Error(t, err)
}

func TestMetricsDurationBounds(t *testing.T) {
	b := MetricsDurationBounds()
	require.Len(t, b, 14)
	assert.Equal(t, 0.005, b[0])
	assert.Equal(t, 300.0, b[len(b)-1])

	b[0] = 999 // copy, not alias
	assert.Equal(t, 0.005, MetricsDurationBounds()[0])
	assert.False(t, math.IsNaN(b[0]))
}

func TestMetricsSummary_MarshalJSONSeconds(t *testing.T) {
	raw, err := json.Marshal(MetricsSummary{
		Range:         time.Hour,
		TotalRequests: 10,
		ReqPerSec:     1.5,
		BytesIn:       2,
		BytesOut:      3,
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"range_seconds": 3600,
		"total_requests": 10,
		"req_per_sec": 1.5,
		"bytes_in": 2,
		"bytes_out": 3
	}`, string(raw))
}

func TestMetricsSeries_MarshalJSONSeconds(t *testing.T) {
	ts := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	raw, err := json.Marshal(MetricsSeries{
		Metric: MetricsMetricRequests,
		Step:   time.Minute,
		Unit:   "req/s",
		Points: []MetricsPoint{{Time: ts, Value: 2.5}},
	})
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.Equal(t, "requests", got["metric"])
	assert.Equal(t, float64(60), got["step_seconds"])
	assert.Equal(t, "req/s", got["unit"])
	points := got["points"].([]any)
	require.Len(t, points, 1)
	p := points[0].(map[string]any)
	assert.Equal(t, 2.5, p["value"])
}
