import type {
  MetricsRange,
  MetricsSeries,
  MetricsSeriesMetric,
  MetricsSummary,
} from '~/types'

const RANGE_OPTIONS: MetricsRange[] = ['1h', '6h', '24h']

export function useMetrics() {
  const { apiFetch } = useApi()

  const range = useState<MetricsRange>('metrics-range', () => '1h')
  const summary = useState<MetricsSummary | null>('metrics-summary', () => null)
  const series = useState<MetricsSeries | null>('metrics-series', () => null)
  const loading = useState('metrics-loading', () => false)
  const error = useState<string | null>('metrics-error', () => null)

  async function fetchSummary(r: MetricsRange = range.value, entrypoint?: string) {
    const params = new URLSearchParams({ range: r })
    if (entrypoint) params.set('entrypoint', entrypoint)
    return apiFetch<MetricsSummary>(`/api/v1/metrics/summary?${params}`)
  }

  async function fetchSeries(
    metric: MetricsSeriesMetric,
    r: MetricsRange = range.value,
    entrypoint?: string,
  ) {
    const params = new URLSearchParams({ metric, range: r })
    if (entrypoint) params.set('entrypoint', entrypoint)
    return apiFetch<MetricsSeries>(`/api/v1/metrics/series?${params}`)
  }

  async function refresh(opts: { metric?: MetricsSeriesMetric, entrypoint?: string } = {}) {
    loading.value = true
    error.value = null
    try {
      const metric = opts.metric ?? 'requests'
      const [sum, ser] = await Promise.all([
        fetchSummary(range.value, opts.entrypoint),
        fetchSeries(metric, range.value, opts.entrypoint),
      ])
      summary.value = sum
      series.value = ser
      return { summary: sum, series: ser }
    }
    catch (e: unknown) {
      error.value = e instanceof Error ? e.message : 'failed to load metrics'
      throw e
    }
    finally {
      loading.value = false
    }
  }

  function setRange(next: MetricsRange) {
    if (!RANGE_OPTIONS.includes(next)) return
    range.value = next
  }

  return {
    range,
    rangeOptions: RANGE_OPTIONS,
    summary,
    series,
    loading,
    error,
    fetchSummary,
    fetchSeries,
    refresh,
    setRange,
  }
}

/** Compact display for large counters (1.2k, 3.4M). */
export function formatCompactCount(n: number | undefined | null): string {
  if (n == null || !Number.isFinite(n)) return '—'
  const abs = Math.abs(n)
  if (abs >= 1_000_000_000) return `${trimFixed(n / 1_000_000_000)}B`
  if (abs >= 1_000_000) return `${trimFixed(n / 1_000_000)}M`
  if (abs >= 1_000) return `${trimFixed(n / 1_000)}k`
  if (abs >= 10) return String(Math.round(n))
  if (abs >= 1) return trimFixed(n)
  if (abs > 0) return n.toFixed(2)
  return '0'
}

/** Rate with unit suffix (req/s). */
export function formatReqPerSec(n: number | undefined | null): string {
  if (n == null || !Number.isFinite(n)) return '—'
  if (n >= 1000) return `${formatCompactCount(n)}/s`
  if (n >= 10) return `${Math.round(n)}/s`
  if (n >= 1) return `${trimFixed(n)}/s`
  if (n > 0) return `${n.toFixed(2)}/s`
  return '0/s'
}

/** Byte totals (1.2 KB, 3.4 MB). */
export function formatBytes(n: number | undefined | null): string {
  if (n == null || !Number.isFinite(n)) return '—'
  const abs = Math.abs(n)
  if (abs >= 1 << 30) return `${trimFixed(n / (1 << 30))} GB`
  if (abs >= 1 << 20) return `${trimFixed(n / (1 << 20))} MB`
  if (abs >= 1 << 10) return `${trimFixed(n / (1 << 10))} KB`
  return `${Math.round(n)} B`
}

function trimFixed(n: number): string {
  const s = n.toFixed(1)
  return s.endsWith('.0') ? s.slice(0, -2) : s
}

/** Map UI toggle labels (1H) to API range (1h). */
export function metricsRangeFromToggle(label: string): MetricsRange {
  const lower = label.toLowerCase() as MetricsRange
  if (lower === '1h' || lower === '6h' || lower === '24h') return lower
  return '1h'
}

export function metricsRangeToToggle(r: MetricsRange): string {
  return r.toUpperCase()
}
