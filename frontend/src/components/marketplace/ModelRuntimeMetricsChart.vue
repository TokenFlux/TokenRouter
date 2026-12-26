<template>
  <div class="relative h-64 sm:h-72" data-testid="runtime-metrics-chart">
    <Line :key="chartKey" :data="chartData" :options="chartOptions" :plugins="chartPlugins" />
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Chart as ChartJS,
  CategoryScale,
  Filler,
  LinearScale,
  PointElement,
  LineElement,
  Tooltip,
  type Chart,
  type ChartData,
  type ChartOptions,
  type Plugin,
  type ScriptableLineSegmentContext,
  type TooltipItem,
} from 'chart.js'
import { Line } from 'vue-chartjs'
import { useTrendChart } from '@/components/charts/useTrendChart'
import { usageTrendArea } from '@/components/charts/usageTrendStyle'
import { CHART_SERIES_COLORS, CHART_TICK_FONT_SIZE } from '@/composables/useChartTheme'
import { externalTooltipHandler, hideExternalTooltip } from '@/utils/chartExternalTooltip'
import type {
  MarketplaceModelRuntimeMetricsPoint,
  MarketplaceRuntimeMetricKey,
} from '@/api/marketplace.types'
import {
  formatRuntimeMetricAxisValue,
  formatRuntimeMetricValue,
  isLowSample,
  metricValue,
  type RuntimeMetricsGranularity,
} from './modelRuntimeMetrics'

// ModelRuntimeMetricsChart.vue renders a single marketplace model metric trend
// line with a horizontal dashed weighted-average reference line and pill label.
// Idle buckets stay null with spanGaps disabled so missing traffic breaks the
// line rather than dropping to zero, while isolated single-bucket observations
// receive a visible dot so they remain readable.

ChartJS.register(CategoryScale, LinearScale, PointElement, LineElement, Tooltip, Filler)

// Non-cache metrics use the brand color. Cache hits share the usage charts' purple.
const BRAND_LINE_COLOR = { light: '#12A7E8', dark: '#00D2FF' }
const CARD_SURFACE = { light: '#FFFFFF', dark: '#0F0F10' }
const LABEL_HEIGHT = 18
const LABEL_PADDING_X = 6

const props = defineProps<{
  metric: MarketplaceRuntimeMetricKey // Active plotted metric key.
  enabledMetrics: readonly MarketplaceRuntimeMetricKey[] // Enabled metrics shown in tooltip.
  points: readonly MarketplaceModelRuntimeMetricsPoint[] // Aligned bucket points.
  average: number | null // Period-wide weighted average for dashed guide.
  granularity: RuntimeMetricsGranularity // Bucket axis label formatter selector.
}>()

const { t } = useI18n()
const {
  colors: themeColors,
  isDark,
  timeAxis,
  valueAxis,
  linePlugins,
  drawAverageLine,
} = useTrendChart()

const mainColor = computed(() => {
  if (props.metric === 'cache_hit_rate') return CHART_SERIES_COLORS.cacheHitRate
  return isDark.value ? BRAND_LINE_COLOR.dark : BRAND_LINE_COLOR.light
})
const surfaceColor = computed(() => (isDark.value ? CARD_SURFACE.dark : CARD_SURFACE.light))

// series extracts numeric values or nulls for the selected metric in bucket order.
const series = computed<Array<number | null>>(() =>
  props.points.map((point) => metricValue(point, props.metric)),
)

// A low-sample observation affects both adjacent segments, never the underlying
// values or the gaps left by idle buckets.
const lowSamples = computed(() => props.points.map((point) => isLowSample(point, props.metric)))

function isLowSampleSegment({ p0DataIndex, p1DataIndex }: ScriptableLineSegmentContext): boolean {
  return lowSamples.value[p0DataIndex] || lowSamples.value[p1DataIndex]
}

// Keep the fill distinct even on hover. Isolated points have no adjacent
// segments that could otherwise distinguish low samples from normal readings.
const pointFills = computed(() =>
  lowSamples.value.map((low) => (low ? surfaceColor.value : mainColor.value)),
)

// Show every low-sample marker and any isolated normal reading.
const pointRadii = computed<number[]>(() => {
  const vals = series.value
  return vals.map((val, idx) => {
    if (val === null) return 0
    if (lowSamples.value[idx]) return 3
    const prevNull = idx === 0 || vals[idx - 1] === null
    const nextNull = idx === vals.length - 1 || vals[idx + 1] === null
    return prevNull && nextNull ? 3 : 0
  })
})

// formatBucketAxis shortens bucket labels along the horizontal axis while full
// timestamps remain in the hover tooltip.
function formatBucketAxis(bucket: string): string {
  if (props.granularity === 'hour') {
    const parts = bucket.split(' ')
    if (parts.length === 2) {
      return `${parts[0].slice(5)} ${parts[1]}`
    }
  }
  return bucket.length >= 10 ? bucket.slice(5, 10) : bucket
}

const chartKey = computed(
  () => `${props.metric}-${props.granularity}-${isDark.value ? 'd' : 'l'}-${props.points.length}`,
)

const chartData = computed<ChartData<'line', Array<number | null>>>(() => ({
  labels: props.points.map((point) => point.bucket),
  datasets: [
    {
      label: t(`marketplace.runtimeMetrics.shortLabels.${props.metric}`),
      data: series.value,
      ...usageTrendArea(mainColor.value),
      borderWidth: 2,
      tension: 0.25,
      spanGaps: false,
      // Leave room for the entire hover ring at the zero and 100% boundaries.
      clip: 6,
      segment: {
        borderDash: (segment) => (isLowSampleSegment(segment) ? [4, 4] : undefined),
        borderColor: (segment) =>
          isLowSampleSegment(segment) ? mainColor.value + '80' : mainColor.value,
      },
      pointRadius: pointRadii.value,
      pointHoverRadius: 4.5,
      pointBackgroundColor: pointFills.value,
      pointBorderColor: mainColor.value,
      pointBorderWidth: 2,
      pointHoverBackgroundColor: pointFills.value,
      pointHoverBorderColor: mainColor.value,
      pointHoverBorderWidth: 2,
    },
  ],
}))

// drawAverageCapsule renders a compact rounded pill at the right edge of the
// dashed period-average line without overflowing the chart area.
function drawAverageCapsule(
  chart: Chart<'line'>,
  text: string,
  y: number,
  fill: string,
  textColor: string,
): void {
  const { ctx, chartArea } = chart
  const width = ctx.measureText(text).width + LABEL_PADDING_X * 2
  const x = chartArea.right - width - 4
  if (x < chartArea.left + 4) return
  const clampedY = Math.min(
    Math.max(y - LABEL_HEIGHT / 2, chartArea.top + 4),
    chartArea.bottom - LABEL_HEIGHT - 4,
  )
  // The legend already shows this value. Keep the latest measurements visible
  // when the average label would cover the line or a low-sample marker.
  const overlaps = chart
    .getDatasetMeta(0)
    .data.some(
      (point, index) =>
        series.value[index] !== null &&
        point.x >= x - 6 &&
        point.y >= clampedY - 6 &&
        point.y <= clampedY + LABEL_HEIGHT + 6,
    )
  if (overlaps) return
  ctx.fillStyle = fill
  ctx.beginPath()
  if (typeof ctx.roundRect === 'function') {
    ctx.roundRect(x, clampedY, width, LABEL_HEIGHT, LABEL_HEIGHT / 2)
  } else {
    ctx.rect(x, clampedY, width, LABEL_HEIGHT)
  }
  ctx.fill()
  ctx.fillStyle = textColor
  ctx.fillText(text, x + LABEL_PADDING_X, clampedY + LABEL_HEIGHT / 2)
}

// averageLinePlugin paints the horizontal dashed reference line and pill label
// for the period-wide weighted average supplied by the server.
const averageLinePlugin: Plugin<'line'> = {
  id: 'marketplaceMetricsAverage',
  afterDatasetsDraw(chart) {
    const avg = props.average
    if (avg === null || !Number.isFinite(avg)) return
    const { ctx, chartArea, scales } = chart
    const yScale = scales.y
    if (!yScale) return
    const y = yScale.getPixelForValue(avg)
    if (!Number.isFinite(y) || y < chartArea.top - 1 || y > chartArea.bottom + 1) return

    drawAverageLine(chart, y)

    ctx.save()
    ctx.font = `500 ${CHART_TICK_FONT_SIZE + 1}px ${ChartJS.defaults.font.family}`
    ctx.textBaseline = 'middle'
    const label = `${t('marketplace.runtimeMetrics.average')} · ${formatRuntimeMetricValue(props.metric, avg)}`
    drawAverageCapsule(chart, label, y, surfaceColor.value, themeColors.value.muted)
    ctx.restore()
  },
}

const chartPlugins = [...linePlugins, averageLinePlugin]

const chartOptions = computed<ChartOptions<'line'>>(() => ({
  responsive: true,
  maintainAspectRatio: false,
  animation: false,
  interaction: { mode: 'index', intersect: false },
  layout: { padding: { top: 8, right: 8, bottom: 0, left: 0 } },
  plugins: {
    legend: { display: false },
    tooltip: {
      enabled: false,
      external: externalTooltipHandler,
      callbacks: {
        title: (items: TooltipItem<'line'>[]) => items[0]?.label ?? '',
        label: (item: TooltipItem<'line'>) => {
          const val = typeof item.parsed.y === 'number' ? item.parsed.y : null
          return `${t(`marketplace.runtimeMetrics.shortLabels.${props.metric}`)}: ${formatRuntimeMetricValue(props.metric, val)}`
        },
        footer: (items: TooltipItem<'line'>[]) => {
          const idx = items[0]?.dataIndex
          return idx !== undefined && lowSamples.value[idx]
            ? t('marketplace.runtimeMetrics.lowSamplePoint')
            : ''
        },
        // afterBody surfaces the other group-enabled metrics observed in the
        // same bucket without ever displaying request counts.
        afterBody: (items: TooltipItem<'line'>[]) => {
          const idx = items[0]?.dataIndex
          if (idx === undefined) return []
          const point = props.points[idx]
          if (!point) return []
          const lines: string[] = []
          for (const key of props.enabledMetrics) {
            if (key === props.metric) continue
            const val = metricValue(point, key)
            if (val === null) continue
            lines.push(
              `${t(`marketplace.runtimeMetrics.shortLabels.${key}`)}: ${formatRuntimeMetricValue(key, val)}`,
            )
          }
          return lines
        },
      },
    },
  },
  scales: {
    x: timeAxis({ format: (index) => formatBucketAxis(props.points[index]?.bucket ?? '') }),
    y: {
      ...valueAxis({ format: (value) => formatRuntimeMetricAxisValue(props.metric, value) }),
      beginAtZero: true,
      ...(props.metric === 'cache_hit_rate' ? { max: 100 } : { grace: '15%' }),
    },
  },
}))

// Dismiss any active shared external tooltip when the chart unmounts.
onBeforeUnmount(() => {
  hideExternalTooltip()
})
</script>
