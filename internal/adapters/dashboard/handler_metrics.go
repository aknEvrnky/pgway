package dashboard

import (
	"net/http"
	"time"

	"github.com/aknEvrnky/pgway/internal/application/core/domain"
)

// metricRanges are the supported lookback windows. 1h and 6h read the
// 1-minute tier, 24h the 5-minute tier.
var metricRanges = map[string]time.Duration{
	"1h":  time.Hour,
	"6h":  6 * time.Hour,
	"24h": 24 * time.Hour,
}

func (a *Adapter) metricsSummary(w http.ResponseWriter, r *http.Request) {
	if a.metrics == nil {
		writeError(w, http.StatusServiceUnavailable, "metrics unavailable")
		return
	}

	q := r.URL.Query()
	rng, ok := metricRanges[q.Get("range")]
	if !ok {
		writeError(w, http.StatusBadRequest, `range must be one of "1h", "6h", "24h"`)
		return
	}

	summary, err := a.metrics.MetricsSummary(r.Context(), domain.MetricsSummaryQuery{
		Range:      rng,
		Entrypoint: q.Get("entrypoint"),
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, summary)
}

func (a *Adapter) metricsSeries(w http.ResponseWriter, r *http.Request) {
	if a.metrics == nil {
		writeError(w, http.StatusServiceUnavailable, "metrics unavailable")
		return
	}

	q := r.URL.Query()
	rng, ok := metricRanges[q.Get("range")]
	if !ok {
		writeError(w, http.StatusBadRequest, `range must be one of "1h", "6h", "24h"`)
		return
	}

	query := domain.MetricsSeriesQuery{
		Metric:     q.Get("metric"),
		Range:      rng,
		Entrypoint: q.Get("entrypoint"),
	}
	if err := query.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	series, err := a.metrics.MetricsSeries(r.Context(), query)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, series)
}
