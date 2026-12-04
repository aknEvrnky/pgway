<script setup lang="ts">
import type { MetricCardData } from '~/types'

const { summary, loading: metricsLoading, error: metricsError, refresh: refreshMetrics } = useMetrics()
const { activeCount, totalCount, loading: agentsLoading, refresh: refreshAgents } = useAgents()

onMounted(() => {
  refreshMetrics().catch(() => {})
  refreshAgents().catch(() => {})
})

const transferBytes = computed(() => {
  const s = summary.value
  if (!s) return null
  return (s.bytes_in || 0) + (s.bytes_out || 0)
})

const metrics = computed<MetricCardData[]>(() => {
  const loading = metricsLoading.value && !summary.value
  const hours = summary.value ? Math.max(1, Math.round(summary.value.range_seconds / 3600)) : null
  const rangeLabel = hours != null ? `Last ${hours}h` : '—'

  return [
    {
      label: 'Total Requests',
      value: loading ? '…' : formatCompactCount(summary.value?.total_requests),
      icon: 'analytics',
      subtitle: metricsError.value ? metricsError.value : rangeLabel,
    },
    {
      label: 'Requests / Sec',
      value: loading ? '…' : formatReqPerSec(summary.value?.req_per_sec),
      icon: 'speed',
      subtitle: metricsError.value ? 'Unavailable' : 'Average over range',
    },
    {
      label: 'Transfer',
      value: loading ? '…' : formatBytes(transferBytes.value ?? undefined),
      icon: 'hub',
      subtitle: metricsError.value
        ? 'Unavailable'
        : summary.value
          ? `${formatBytes(summary.value.bytes_in)} in · ${formatBytes(summary.value.bytes_out)} out`
          : 'Bytes over range',
    },
    {
      label: 'Active Agents',
      value: agentsLoading.value && totalCount.value === 0 ? '…' : String(activeCount.value),
      icon: 'dns',
      badge: totalCount.value > 0
        ? { text: `${totalCount.value} TOTAL`, variant: 'primary' as const }
        : { text: 'NONE', variant: 'warning' as const },
      subtitle: 'From agent registry',
    },
  ]
})
</script>

<template>
  <section class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-4 gap-6">
    <MoleculesMetricCard v-for="(m, i) in metrics" :key="i" :data="m">
      <template #icon>
        <span v-if="m.icon === 'analytics'" class="text-primary bg-primary/10 p-2 rounded-lg inline-flex">
          <svg class="w-5 h-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5">
            <path d="M18 20V10M12 20V4M6 20v-6" stroke-linecap="round" stroke-linejoin="round" />
          </svg>
        </span>
        <span v-else-if="m.icon === 'speed'" class="text-primary bg-primary/10 p-2 rounded-lg inline-flex">
          <svg class="w-5 h-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5">
            <path d="M13 2L3 14h9l-1 8 10-12h-9l1-8z" stroke-linecap="round" stroke-linejoin="round" />
          </svg>
        </span>
        <span v-else-if="m.icon === 'hub'" class="text-primary bg-primary/10 p-2 rounded-lg inline-flex">
          <svg class="w-5 h-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5">
            <path d="M4 14h6v6H4zM14 4h6v6h-6zM14 14h6v6h-6zM4 4h6v6H4z" stroke-linejoin="round" />
            <path d="M10 7h4M7 10v4M17 10v4M10 17h4" stroke-linecap="round" />
          </svg>
        </span>
        <span v-else class="text-primary bg-primary/10 p-2 rounded-lg inline-flex">
          <svg class="w-5 h-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5">
            <rect x="2" y="3" width="20" height="6" rx="1" />
            <rect x="2" y="15" width="20" height="6" rx="1" />
            <circle cx="6" cy="6" r="1" fill="currentColor" />
            <circle cx="6" cy="18" r="1" fill="currentColor" />
          </svg>
        </span>
      </template>
    </MoleculesMetricCard>
  </section>
</template>
