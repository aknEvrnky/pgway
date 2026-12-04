package domain

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// Fixed histogram bucket boundaries (seconds) shared by the OTel instruments
// and the internal dashboard metrics pipeline. One bound set keeps dashboard
// percentiles consistent with what a Prometheus/Grafana view of the OTLP
// export reports.
var durationBounds = [...]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 300}

// MetricsMaxDuration caps reported durations. Observations above it land in
// the overflow bucket; percentiles drawn from that bucket underestimate.
const MetricsMaxDuration = 300.0

// MetricsDurationBounds returns a copy of the fixed histogram boundaries.
func MetricsDurationBounds() []float64 {
	b := make([]float64, len(durationBounds))
	copy(b, durationBounds[:])
	return b
}

// WindowHistogram is a fixed-boundary latency histogram with one overflow
// bucket. Bucket counts merge by plain addition, which makes rollups and
// cross-agent merges exact and order-independent.
type WindowHistogram struct {
	Counts [len(durationBounds) + 1]uint64 `json:"counts"`
	Sum    float64                         `json:"sum"`
	Count  uint64                          `json:"count"`
}

// Observe folds one duration (seconds) into the histogram.
func (h *WindowHistogram) Observe(seconds float64) {
	if seconds < 0 {
		seconds = 0
	}
	h.Counts[histogramBucket(seconds)]++
	h.Sum += seconds
	h.Count++
}

// histogramBucket returns the index of the bucket covering seconds.
// Bucket i covers (bounds[i-1], bounds[i]]; the last bucket is overflow.
func histogramBucket(seconds float64) int {
	return sort.SearchFloat64s(durationBounds[:], seconds)
}

// Percentile returns the q-quantile (0..1) using the Prometheus
// histogram_quantile algorithm: first cumulative bucket reaching q*count,
// with linear interpolation inside that bucket. The overflow bucket is capped
// at MetricsMaxDuration.
func (h WindowHistogram) Percentile(q float64) float64 {
	if h.Count == 0 {
		return 0
	}
	if q < 0 {
		q = 0
	}
	if q > 1 {
		q = 1
	}
	rank := q * float64(h.Count)

	var prev uint64
	for i, c := range h.Counts {
		if c == 0 {
			continue
		}
		cum := prev + c
		if float64(cum) < rank {
			prev = cum
			continue
		}
		lower := 0.0
		if i > 0 {
			lower = durationBounds[i-1]
		}
		upper := MetricsMaxDuration
		if i < len(durationBounds) {
			upper = durationBounds[i]
		}
		fraction := (rank - float64(prev)) / float64(c)
		return lower + fraction*(upper-lower)
	}
	return MetricsMaxDuration
}

// Merge adds other into h.
func (h *WindowHistogram) Merge(other WindowHistogram) {
	for i, c := range other.Counts {
		h.Counts[i] += c
	}
	h.Sum += other.Sum
	h.Count += other.Count
}

// ProxyObservation is one finished proxy attempt feeding the internal
// dashboard metrics pipeline. Balancer is empty when no balancer was reached
// (early rejects such as oversized bodies or an unreachable control plane).
type ProxyObservation struct {
	Entrypoint string
	Protocol   string
	Result     string
	Balancer   string
	Duration   time.Duration
	BytesIn    int64
	BytesOut   int64
}

// MetricWindow aggregates observations for one (start, series) bucket.
// Windows are additive: Merge sums counters and merges the histogram.
type MetricWindow struct {
	Start      time.Time       `json:"start"`
	Entrypoint string          `json:"entrypoint"`
	Protocol   string          `json:"protocol"`
	Result     string          `json:"result"`
	Balancer   string          `json:"balancer,omitempty"`
	Requests   uint64          `json:"requests"`
	BytesIn    uint64          `json:"bytes_in"`
	BytesOut   uint64          `json:"bytes_out"`
	Duration   WindowHistogram `json:"duration"`
}

// Observe folds one observation into the window.
func (w *MetricWindow) Observe(o ProxyObservation) {
	w.Requests++
	if o.BytesIn > 0 {
		w.BytesIn += uint64(o.BytesIn)
	}
	if o.BytesOut > 0 {
		w.BytesOut += uint64(o.BytesOut)
	}
	w.Duration.Observe(o.Duration.Seconds())
}

// Merge adds other into w. Starts and series dimensions must match; callers
// group by key before merging.
func (w *MetricWindow) Merge(other MetricWindow) {
	w.Requests += other.Requests
	w.BytesIn += other.BytesIn
	w.BytesOut += other.BytesOut
	w.Duration.Merge(other.Duration)
}

// Metric names accepted by MetricsSeriesQuery.
const (
	MetricsMetricRequests   = "requests"
	MetricsMetricBytes      = "bytes"
	MetricsMetricLatencyP95 = "latency_p95"
)

// MetricsSummaryQuery selects aggregate totals over a lookback range,
// optionally narrowed to one entrypoint.
type MetricsSummaryQuery struct {
	Range      time.Duration
	Entrypoint string
}

// Validate checks the query shape.
func (q MetricsSummaryQuery) Validate() error {
	if q.Range <= 0 {
		return fmt.Errorf("metrics range must be > 0")
	}
	return nil
}

// MetricsSummary is the aggregate answer for a summary query.
type MetricsSummary struct {
	Range         time.Duration
	TotalRequests uint64
	ReqPerSec     float64
	BytesIn       uint64
	BytesOut      uint64
}

// MarshalJSON emits range as whole seconds (not Go's default nanoseconds).
func (s MetricsSummary) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		RangeSeconds  float64 `json:"range_seconds"`
		TotalRequests uint64  `json:"total_requests"`
		ReqPerSec     float64 `json:"req_per_sec"`
		BytesIn       uint64  `json:"bytes_in"`
		BytesOut      uint64  `json:"bytes_out"`
	}{
		RangeSeconds:  s.Range.Seconds(),
		TotalRequests: s.TotalRequests,
		ReqPerSec:     s.ReqPerSec,
		BytesIn:       s.BytesIn,
		BytesOut:      s.BytesOut,
	})
}

// MetricsSeriesQuery selects a per-step series over a lookback range.
type MetricsSeriesQuery struct {
	Metric     string
	Range      time.Duration
	Entrypoint string
}

// Validate checks the query shape.
func (q MetricsSeriesQuery) Validate() error {
	if q.Range <= 0 {
		return fmt.Errorf("metrics range must be > 0")
	}
	switch q.Metric {
	case MetricsMetricRequests, MetricsMetricBytes, MetricsMetricLatencyP95:
		return nil
	default:
		return fmt.Errorf("metrics metric must be one of %q, %q, %q",
			MetricsMetricRequests, MetricsMetricBytes, MetricsMetricLatencyP95)
	}
}

// MetricsPoint is one step value in a series.
type MetricsPoint struct {
	Time  time.Time `json:"t"`
	Value float64   `json:"value"`
}

// MetricsSeries is the per-step answer for a series query.
type MetricsSeries struct {
	Metric string
	Step   time.Duration
	Unit   string
	Points []MetricsPoint
}

// MarshalJSON emits step as whole seconds (not Go's default nanoseconds).
func (s MetricsSeries) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Metric      string         `json:"metric"`
		StepSeconds float64        `json:"step_seconds"`
		Unit        string         `json:"unit"`
		Points      []MetricsPoint `json:"points"`
	}{
		Metric:      s.Metric,
		StepSeconds: s.Step.Seconds(),
		Unit:        s.Unit,
		Points:      s.Points,
	})
}
