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
  LinearScale,
  PointElement,
  LineElement,
  Tooltip,
  type Chart,
  type ChartData,
  type ChartOptions,
  type Plugin,
  type TooltipItem,
} from 'chart.js'
import { Line } from 'vue-chartjs'
import { useChartTheme, CHART_TICK_FONT_SIZE } from '@/composables/useChartTheme'
import { externalTooltipHandler, hideExternalTooltip } from '@/utils/chartExternalTooltip'
import type {
  MarketplaceModelRuntimeMetricsPoint,
  MarketplaceRuntimeMetricKey,
} from '@/api/marketplace.types'
import {
  formatRuntimeMetricAxisValue,
  formatRuntimeMetricValue,
  metricValueFromPoint,
  type RuntimeMetricsGranularity,
} from './modelRuntimeMetrics'

// ModelRuntimeMetricsChart.vue renders a single marketplace model metric trend
// line with a horizontal dashed weighted-average reference line and pill label.
// Idle buckets stay null with spanGaps disabled so missing traffic breaks the
// line rather than dropping to zero, while isolated single-bucket observations
// receive a visible dot so they remain readable.

ChartJS.register(CategoryScale, LinearScale, PointElement, LineElement, Tooltip)

// BRAND_LINE_COLOR and CARD_SURFACE match the shared dashboard trend line and
// modal card backgrounds in light and dark themes.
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
const { colors: themeColors, isDark } = useChartTheme()

const mainColor = computed(() => (isDark.value ? BRAND_LINE_COLOR.dark : BRAND_LINE_COLOR.light))
const surfaceColor = computed(() => (isDark.value ? CARD_SURFACE.dark : CARD_SURFACE.light))

// series extracts numeric values or nulls for the selected metric in bucket order.
const series = computed<Array<number | null>>(() =>
  props.points.map((point) => metricValueFromPoint(point, props.metric)),
)

// pointRadii renders a small dot only for isolated single-bucket points whose
// neighbors are null so single observations remain visible when spanGaps is false.
const pointRadii = computed<number[]>(() => {
  const vals = series.value
  return vals.map((val, idx) => {
    if (val === null) return 0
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
      borderColor: mainColor.value,
      backgroundColor: mainColor.value,
      borderWidth: 2,
      tension: 0.25,
      fill: false,
      spanGaps: false,
      pointRadius: pointRadii.value,
      pointHoverRadius: 4.5,
      pointBackgroundColor: surfaceColor.value,
      pointBorderColor: mainColor.value,
      pointBorderWidth: 2,
      pointHoverBackgroundColor: surfaceColor.value,
      pointHoverBorderColor: mainColor.value,
      pointHoverBorderWidth: 2,
    },
  ],
}))

// crosshairPlugin paints a subtle vertical guide under the hovered bucket.
const crosshairPlugin: Plugin<'line'> = {
  id: 'marketplaceMetricsCrosshair',
  beforeDatasetsDraw(chart) {
    const active = chart.getActiveElements()
    if (!active.length) return
    const { ctx, chartArea } = chart
    const x = active[0].element.x
    ctx.save()
    ctx.strokeStyle = themeColors.value.muted
    ctx.globalAlpha = 0.45
    ctx.lineWidth = 1
    ctx.setLineDash([3, 3])
    ctx.beginPath()
    ctx.moveTo(x, chartArea.top)
    ctx.lineTo(x, chartArea.bottom)
    ctx.stroke()
    ctx.restore()
  },
}

// drawAverageCapsule renders a compact rounded pill at the right edge of the
// dashed period-average line without overflowing the chart area.
function drawAverageCapsule(
  ctx: CanvasRenderingContext2D,
  text: string,
  chartArea: Chart['chartArea'],
  y: number,
  fill: string,
  textColor: string,
): void {
  const width = ctx.measureText(text).width + LABEL_PADDING_X * 2
  const x = Math.max(chartArea.left, chartArea.right - width)
  const clampedY = Math.min(
    Math.max(y - LABEL_HEIGHT / 2, chartArea.top),
    chartArea.bottom - LABEL_HEIGHT,
  )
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

    ctx.save()
    ctx.strokeStyle = themeColors.value.muted
    ctx.globalAlpha = 0.7
    ctx.lineWidth = 1.25
    ctx.setLineDash([4, 4])
    ctx.beginPath()
    ctx.moveTo(chartArea.left, y)
    ctx.lineTo(chartArea.right, y)
    ctx.stroke()
    ctx.restore()

    ctx.save()
    ctx.font = `500 ${CHART_TICK_FONT_SIZE + 1}px ${ChartJS.defaults.font.family}`
    ctx.textBaseline = 'middle'
    const label = `${t('marketplace.runtimeMetrics.average')} · ${formatRuntimeMetricValue(props.metric, avg)}`
    drawAverageCapsule(ctx, label, chartArea, y, surfaceColor.value, themeColors.value.muted)
    ctx.restore()
  },
}

const chartPlugins: Plugin<'line'>[] = [crosshairPlugin, averageLinePlugin]

const chartOptions = computed<ChartOptions<'line'>>(() => ({
  responsive: true,
  maintainAspectRatio: false,
  animation: false,
  interaction: { mode: 'index', intersect: false },
  layout: { padding: { top: 8, right: 4, bottom: 0, left: 0 } },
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
            const val = metricValueFromPoint(point, key)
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
    x: {
      grid: { display: false },
      border: { display: false },
      ticks: {
        color: themeColors.value.text,
        maxRotation: 0,
        autoSkip: true,
        maxTicksLimit: 7,
        font: { size: CHART_TICK_FONT_SIZE },
        callback(_value, index) {
          const label = props.points[index]?.bucket ?? ''
          return formatBucketAxis(label)
        },
      },
    },
    y: {
      beginAtZero: true,
      ...(props.metric === 'cache_hit_rate' ? { max: 100 } : { grace: '15%' }),
      grid: { color: themeColors.value.grid, drawTicks: false },
      border: { display: false },
      ticks: {
        color: themeColors.value.text,
        padding: 8,
        maxTicksLimit: 5,
        font: { size: CHART_TICK_FONT_SIZE },
        callback: (value) => formatRuntimeMetricAxisValue(props.metric, Number(value)),
      },
    },
  },
}))

// Dismiss any active shared external tooltip when the chart unmounts.
onBeforeUnmount(() => {
  hideExternalTooltip()
})
</script>
