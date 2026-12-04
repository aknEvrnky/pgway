package dashboard_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aknEvrnky/pgway/internal/adapters/dashboard"
	"github.com/aknEvrnky/pgway/internal/application/core/domain"
	"github.com/aknEvrnky/pgway/internal/platform/config"
	"github.com/aknEvrnky/pgway/internal/ports"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeMetricsQuery struct {
	summary domain.MetricsSummary
	series  domain.MetricsSeries
	err     error
}

func (f *fakeMetricsQuery) MetricsSummary(context.Context, domain.MetricsSummaryQuery) (domain.MetricsSummary, error) {
	return f.summary, f.err
}

func (f *fakeMetricsQuery) MetricsSeries(context.Context, domain.MetricsSeriesQuery) (domain.MetricsSeries, error) {
	return f.series, f.err
}

func testAdapterWithMetrics(t *testing.T, metrics ports.MetricsQuery) http.Handler {
	t.Helper()
	a := dashboard.NewAdapter(
		&fakeCP{},
		&fakeAuth{principal: userPrincipal()},
		nil, nil, nil,
		metrics,
		config.DashboardConfig{ListenAddr: "127.0.0.1:0", RateLimitRPS: 0, CORSAllowOrigins: []string{}},
		30*time.Second,
	)
	return a.Handler()
}

func TestMetricsSummary_OK(t *testing.T) {
	h := testAdapterWithMetrics(t, &fakeMetricsQuery{
		summary: domain.MetricsSummary{
			Range:         time.Hour,
			TotalRequests: 42,
			ReqPerSec:     0.5,
			BytesIn:       100,
			BytesOut:      200,
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/metrics/summary?range=1h", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var got map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, float64(3600), got["range_seconds"])
	assert.Equal(t, float64(42), got["total_requests"])
	assert.Equal(t, 0.5, got["req_per_sec"])
	assert.Equal(t, float64(100), got["bytes_in"])
	assert.Equal(t, float64(200), got["bytes_out"])
}

func TestMetricsSummary_InvalidRange(t *testing.T) {
	h := testAdapterWithMetrics(t, &fakeMetricsQuery{})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/metrics/summary?range=2h", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestMetricsSummary_Unavailable(t *testing.T) {
	h := testAdapterWithMetrics(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/metrics/summary?range=1h", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

func TestMetricsSeries_OK(t *testing.T) {
	ts := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	h := testAdapterWithMetrics(t, &fakeMetricsQuery{
		series: domain.MetricsSeries{
			Metric: domain.MetricsMetricRequests,
			Step:   time.Minute,
			Unit:   "req/s",
			Points: []domain.MetricsPoint{{Time: ts, Value: 1.5}},
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/metrics/series?metric=requests&range=1h&entrypoint=ep1", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var got struct {
		Metric      string  `json:"metric"`
		StepSeconds float64 `json:"step_seconds"`
		Unit        string  `json:"unit"`
		Points      []struct {
			T     time.Time `json:"t"`
			Value float64   `json:"value"`
		} `json:"points"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, "requests", got.Metric)
	assert.Equal(t, float64(60), got.StepSeconds)
	assert.Equal(t, "req/s", got.Unit)
	require.Len(t, got.Points, 1)
	assert.Equal(t, 1.5, got.Points[0].Value)
}

func TestMetricsSeries_InvalidMetric(t *testing.T) {
	h := testAdapterWithMetrics(t, &fakeMetricsQuery{})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/metrics/series?metric=cpu&range=1h", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}
