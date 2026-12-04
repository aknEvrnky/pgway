<script setup lang="ts">
const { range, series, loading, error, refresh, setRange } = useMetrics()

const toggleLabel = computed({
  get: () => metricsRangeToToggle(range.value),
  set: (label: string) => {
    setRange(metricsRangeFromToggle(label))
  },
})

watch(range, () => {
  refresh({ metric: 'requests' }).catch(() => {})
})

const points = computed(() => series.value?.points ?? [])

const maxValue = computed(() => {
  let max = 0
  for (const p of points.value) {
    if (p.value > max) max = p.value
  }
  return max > 0 ? max : 1
})

const yTicks = computed(() => {
  const top = maxValue.value
  return [
    formatCompactCount(top),
    formatCompactCount(top * 0.66),
    formatCompactCount(top * 0.33),
    '0',
  ]
})

function barHeight(value: number) {
  return `${Math.max(2, (value / maxValue.value) * 100)}%`
}

function pointTitle(t: string, value: number) {
  let when = t
  try {
    when = new Date(t).toLocaleString()
  }
  catch { /* keep raw */ }
  return `${when}: ${formatCompactCount(value)} ${series.value?.unit || 'req/s'}`
}
</script>

<template>
  <div class="bg-surface-container rounded-xl ghost-border p-6 flex flex-col min-h-[280px]">
    <div class="flex justify-between items-center mb-8 gap-3">
      <div>
        <h3 class="text-sm font-bold text-white">Throughput Trends</h3>
        <p class="text-[10px] text-slate-500 uppercase tracking-wider">
          Requests / sec
        </p>
      </div>
      <MoleculesTimeRangeToggle v-model="toggleLabel" />
    </div>

    <div v-if="loading && !points.length" class="flex-1 flex items-center justify-center text-sm text-on-surface-variant">
      Loading series…
    </div>
    <div v-else-if="error && !points.length" class="flex-1 flex items-center justify-center text-sm text-red-400 text-center px-4">
      {{ error }}
    </div>
    <div v-else-if="!points.length" class="flex-1 flex items-center justify-center text-sm text-on-surface-variant text-center px-4">
      No traffic in this range yet.
    </div>
    <div v-else class="flex-1 min-h-[240px] relative">
      <div class="absolute left-0 top-0 h-full flex flex-col justify-between text-[10px] text-slate-600 font-mono pr-4 border-r border-white/5">
        <span v-for="(tick, i) in yTicks" :key="i">{{ tick }}</span>
      </div>

      <div class="absolute inset-0 pl-12 flex items-end justify-between gap-px px-1">
        <div
          v-for="(p, i) in points"
          :key="i"
          class="flex-1 min-w-0 bg-gradient-to-t from-primary/20 to-transparent border-t-2 border-primary/50 rounded-t-sm transition-all duration-300"
          :style="{ height: barHeight(p.value) }"
          :title="pointTitle(p.t, p.value)"
        />
      </div>
    </div>
  </div>
</template>
