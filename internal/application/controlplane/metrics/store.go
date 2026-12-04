// Package metrics is the control-plane half of the internal dashboard
// metrics pipeline: it ingests per-agent window reports, rolls them into
// 1-minute and 5-minute tiers, and serves aggregate queries for the
// dashboard API. Everything is in-memory by design; restarts lose history,
// which is acceptable for live dashboards (OTel remains the system of
// record for long-term observability).
package metrics

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/aknEvrnky/pgway/internal/application/core/domain"
	"github.com/aknEvrnky/pgway/internal/ports"
)

// ErrAgentRequired signals a metrics report without an agent identity.
var ErrAgentRequired = errors.New("agent id required for metrics ingest")

// Retention and cadence constants. v1 keeps them fixed.
const (
	// rawRetention bounds tier-0 (10s windows reported by agents).
	rawRetention = time.Hour
	// m1Retention bounds the 1-minute tier.
	m1Retention = 24 * time.Hour
	// m5Retention bounds the 5-minute tier.
	m5Retention = 7 * 24 * time.Hour
	// seenTTL bounds duplicate suppression for at-least-once reports.
	seenTTL = 10 * time.Minute
	// defaultRollupEvery is the rollup/prune cadence.
	defaultRollupEvery = time.Minute
)

type seriesKey struct {
	entrypoint string
	protocol   string
	result     string
	balancer   string
}

type seenKey struct {
	agent  string
	start  time.Time
	series seriesKey
}

// m1Window is a 1-minute tier entry. rolled marks windows already merged
// into the 5-minute tier: m5 is built by copy-merge while m1 keeps serving
// range queries until its own retention expires, so each window must fold
// into m5 exactly once.
type m1Window struct {
	w      domain.MetricWindow
	rolled bool
}

// Store keeps metric windows in three tiers: raw per-agent 10s windows
// (dedupe buffer), cross-agent 1-minute windows (serves ranges up to 6h)
// and cross-agent 5-minute windows (serves longer ranges).
type Store struct {
	now          func() time.Time
	rollupEvery  time.Duration
	stepForRange func(time.Duration) time.Duration

	mu   sync.RWMutex
	seen map[seenKey]time.Time
	raw  map[string]map[seriesKey][]domain.MetricWindow
	m1   map[seriesKey][]m1Window
	m5   map[seriesKey][]domain.MetricWindow
}

var (
	_ ports.MetricsIngester = (*Store)(nil)
	_ ports.MetricsQuery    = (*Store)(nil)
)

// NewStore returns an empty metrics store.
func NewStore() *Store {
	return &Store{
		now:          time.Now,
		rollupEvery:  defaultRollupEvery,
		stepForRange: stepForRange,
		seen:         make(map[seenKey]time.Time),
		raw:          make(map[string]map[seriesKey][]domain.MetricWindow),
		m1:           make(map[seriesKey][]m1Window),
		m5:           make(map[seriesKey][]domain.MetricWindow),
	}
}

// stepForRange maps a lookback range to its series step (and thereby tier).
func stepForRange(r time.Duration) time.Duration {
	if r <= 6*time.Hour {
		return time.Minute
	}
	return 5 * time.Minute
}

// IngestMetrics records windows reported by one agent. Duplicate
// (agent, start, series) windows are dropped, which makes the at-least-once
// reporting channel effectively exactly-once: agents never re-report a
// completed window with different values.
func (s *Store) IngestMetrics(_ context.Context, agentID string, windows []domain.MetricWindow) error {
	if agentID == "" {
		return ErrAgentRequired
	}
	if len(windows) == 0 {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	for _, w := range windows {
		k := seenKey{agent: agentID, start: w.Start, series: seriesKey{w.Entrypoint, w.Protocol, w.Result, w.Balancer}}
		if last, ok := s.seen[k]; ok && now.Sub(last) < seenTTL {
			continue
		}
		s.seen[k] = now

		agentSeries := s.raw[agentID]
		if agentSeries == nil {
			agentSeries = make(map[seriesKey][]domain.MetricWindow)
			s.raw[agentID] = agentSeries
		}
		key := k.series
		agentSeries[key] = append(agentSeries[key], w)
	}
	return nil
}

// Run drives rollup and retention until ctx is canceled.
func (s *Store) Run(ctx context.Context) {
	ticker := time.NewTicker(s.rollupEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.Rollup(now)
		}
	}
}

// Rollup folds completed raw windows into the 1-minute tier, completed
// 1-minute windows into the 5-minute tier, and prunes expired data.
func (s *Store) Rollup(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	minuteFloor := now.Truncate(time.Minute)
	fiveFloor := now.Truncate(5 * time.Minute)

	// Tier 0 → tier 1 (cross-agent merge happens naturally: windows from
	// different agents with the same minute and series merge into one).
	// Stragglers extending an already-rolled minute also fold into m5.
	for agent, series := range s.raw {
		for key, windows := range series {
			var keep []domain.MetricWindow
			for _, w := range windows {
				if w.Start.Before(minuteFloor) {
					if mergeTier1(s.m1, key, w) {
						mergeTier(s.m5, key, w, 5*time.Minute)
					}
				} else {
					keep = append(keep, w)
				}
			}
			if len(keep) == 0 {
				delete(series, key)
			} else {
				series[key] = keep
			}
		}
		if len(series) == 0 {
			delete(s.raw, agent)
		}
	}

	// Tier 1 → tier 2: 1-minute windows whose 5-minute block completed are
	// copy-merged into m5 (marked rolled); m1 keeps them until its own
	// retention so short-range queries stay exact.
	for key, windows := range s.m1 {
		for i := range windows {
			if windows[i].rolled || !windows[i].w.Start.Before(fiveFloor) {
				continue
			}
			mergeTier(s.m5, key, windows[i].w, 5*time.Minute)
			windows[i].rolled = true
		}
	}

	// Retention.
	for k, at := range s.seen {
		if now.Sub(at) >= seenTTL {
			delete(s.seen, k)
		}
	}
	rawCutoff := now.Add(-rawRetention)
	for agent, series := range s.raw {
		for key, windows := range series {
			keep := windows[:0]
			for _, w := range windows {
				if w.Start.Before(rawCutoff) {
					continue
				}
				keep = append(keep, w)
			}
			if len(keep) == 0 {
				delete(series, key)
			} else {
				series[key] = keep
			}
		}
		if len(series) == 0 {
			delete(s.raw, agent)
		}
	}
	pruneM1(s.m1, now.Add(-m1Retention))
	pruneM(s.m5, now.Add(-m5Retention))
}

// mergeTier1 merges w into the 1-minute tier window covering w.Start. It
// reports whether that minute was already rolled into the 5-minute tier so
// the caller can route the straggler's contribution to m5 as well.
func mergeTier1(tier map[seriesKey][]m1Window, key seriesKey, w domain.MetricWindow) (alreadyRolled bool) {
	start := w.Start.Truncate(time.Minute)
	windows := tier[key]
	for i := range windows {
		if windows[i].w.Start.Equal(start) {
			windows[i].w.Merge(w)
			return windows[i].rolled
		}
	}
	tier[key] = append(windows, m1Window{w: w})
	return false
}

// mergeTier merges w into the tier window covering w.Start at the given
// resolution, creating it when absent.
func mergeTier(tier map[seriesKey][]domain.MetricWindow, key seriesKey, w domain.MetricWindow, resolution time.Duration) {
	start := w.Start.Truncate(resolution)
	windows := tier[key]
	for i := range windows {
		if windows[i].Start.Equal(start) {
			windows[i].Merge(w)
			return
		}
	}
	folded := w
	folded.Start = start
	tier[key] = append(windows, folded)
}

// pruneM1 drops 1-minute tier windows older than the cutoff.
func pruneM1(tier map[seriesKey][]m1Window, cutoff time.Time) {
	for key, windows := range tier {
		keep := windows[:0]
		for _, w := range windows {
			if w.w.Start.Before(cutoff) {
				continue
			}
			keep = append(keep, w)
		}
		if len(keep) == 0 {
			delete(tier, key)
		} else {
			tier[key] = keep
		}
	}
}

// pruneM drops tier windows that ended before cutoff.
func pruneM(tier map[seriesKey][]domain.MetricWindow, cutoff time.Time) {
	for key, windows := range tier {
		keep := windows[:0]
		for _, w := range windows {
			if w.Start.Before(cutoff) {
				continue
			}
			keep = append(keep, w)
		}
		if len(keep) == 0 {
			delete(tier, key)
		} else {
			tier[key] = keep
		}
	}
}

// MetricsSummary aggregates totals over the lookback range.
func (s *Store) MetricsSummary(_ context.Context, q domain.MetricsSummaryQuery) (domain.MetricsSummary, error) {
	if err := q.Validate(); err != nil {
		return domain.MetricsSummary{}, err
	}

	now := s.now()
	from := now.Add(-q.Range)

	s.mu.RLock()
	defer s.mu.RUnlock()

	var sum domain.MetricsSummary
	var earliest time.Time
	collect := func(w domain.MetricWindow) {
		if w.Start.Before(from) {
			return
		}
		sum.TotalRequests += w.Requests
		sum.BytesIn += w.BytesIn
		sum.BytesOut += w.BytesOut
		if earliest.IsZero() || w.Start.Before(earliest) {
			earliest = w.Start
		}
	}
	matches := func(key seriesKey) bool {
		return q.Entrypoint == "" || key.entrypoint == q.Entrypoint
	}

	s.forEachWindowLocked(q.Range > 6*time.Hour, matches, collect)

	// Denominator is the range unless data covers less (fresh install);
	// never smaller than one step so the rate cannot explode.
	denom := q.Range.Seconds()
	if !earliest.IsZero() {
		if coverage := now.Sub(earliest).Seconds(); coverage < denom {
			denom = coverage
		}
	}
	if denom < 1 {
		denom = 1
	}
	sum.Range = q.Range
	sum.ReqPerSec = float64(sum.TotalRequests) / denom
	return sum, nil
}

// MetricsSeries returns per-step values over the lookback range. Steps with
// no data are emitted as zero points so charts render a full axis.
func (s *Store) MetricsSeries(_ context.Context, q domain.MetricsSeriesQuery) (domain.MetricsSeries, error) {
	if err := q.Validate(); err != nil {
		return domain.MetricsSeries{}, err
	}

	now := s.now()
	step := s.stepForRange(q.Range)
	from := now.Add(-q.Range)

	s.mu.RLock()
	defer s.mu.RUnlock()

	buckets := make(map[time.Time]*domain.MetricWindow)
	collect := func(w domain.MetricWindow) {
		if w.Start.Before(from) {
			return
		}
		b := w.Start.Truncate(step)
		if existing, ok := buckets[b]; ok {
			existing.Merge(w)
		} else {
			folded := w
			buckets[b] = &folded
		}
	}
	matches := func(key seriesKey) bool {
		return q.Entrypoint == "" || key.entrypoint == q.Entrypoint
	}

	s.forEachWindowLocked(step > time.Minute, matches, collect)

	series := domain.MetricsSeries{
		Metric: q.Metric,
		Step:   step,
		Unit:   seriesUnit(q.Metric),
	}

	for t := now.Truncate(step); !t.Before(from); t = t.Add(-step) {
		var value float64
		if w, ok := buckets[t]; ok {
			value = seriesValue(q.Metric, *w, step)
		}
		series.Points = append(series.Points, domain.MetricsPoint{Time: t, Value: value})
	}

	// Emit oldest → newest.
	for i, j := 0, len(series.Points)-1; i < j; i, j = i+1, j-1 {
		series.Points[i], series.Points[j] = series.Points[j], series.Points[i]
	}
	return series, nil
}

// forEachWindowLocked feeds fn every window visible to queries: the chosen
// rolled-up tier plus raw windows not yet folded into it. Rollup removes raw
// windows as it merges them into m1, so the two sets are disjoint and nothing
// is double-counted; including raw keeps the open minute (and a just-closed
// minute's last window) visible instead of lagging until the next rollup.
// Caller holds mu (read).
func (s *Store) forEachWindowLocked(useM5 bool, matches func(seriesKey) bool, fn func(domain.MetricWindow)) {
	if useM5 {
		for key, windows := range s.m5 {
			if !matches(key) {
				continue
			}
			for _, w := range windows {
				fn(w)
			}
		}
	} else {
		for key, windows := range s.m1 {
			if !matches(key) {
				continue
			}
			for _, mw := range windows {
				fn(mw.w)
			}
		}
	}
	for _, series := range s.raw {
		for key, windows := range series {
			if !matches(key) {
				continue
			}
			for _, w := range windows {
				fn(w)
			}
		}
	}
}

func seriesUnit(metric string) string {
	switch metric {
	case domain.MetricsMetricBytes:
		return "B/s"
	case domain.MetricsMetricLatencyP95:
		return "s"
	default:
		return "req/s"
	}
}

func seriesValue(metric string, w domain.MetricWindow, step time.Duration) float64 {
	switch metric {
	case domain.MetricsMetricBytes:
		return float64(w.BytesIn+w.BytesOut) / step.Seconds()
	case domain.MetricsMetricLatencyP95:
		return w.Duration.Percentile(0.95)
	default:
		return float64(w.Requests) / step.Seconds()
	}
}
