<template>
  <div class="grid grid-cols-1 gap-4 lg:grid-cols-2" data-testid="usage-performance-charts">
    <section v-for="chart in charts" :key="chart.key" class="card min-w-0 p-4">
      <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ chart.title }}</h3>
      <ChartSkeleton v-if="loading" variant="plot" class="mt-4" />
      <div v-else-if="chart.hasData && !failed" class="h-52">
        <Line :aria-label="chart.title" :data="chart.data" :options="chart.options" />
      </div>
      <EmptyState
        v-else
        compact
        icon-name="chart"
        :title="failed ? t('usage.performanceTrendFailed') : t('admin.dashboard.noDataAvailable')"
        class="h-52 py-0"
      />
    </section>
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
  Filler,
  Legend,
  Tooltip,
  type ChartOptions,
} from 'chart.js'
import { Line } from 'vue-chartjs'
import type { PerformanceTrendPoint } from '@/api/admin/usage'
import ChartSkeleton from '@/components/common/ChartSkeleton.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import { CHART_PALETTE, CHART_TICK_FONT_SIZE, useChartTheme } from '@/composables/useChartTheme'
import {
  usageTrendLabel,
  usageTrendLegend,
  usageTrendLine,
  usageTrendTimeAxis,
} from '@/components/charts/usageTrendStyle'
import { externalTooltipHandler, hideExternalTooltip } from '@/utils/chartExternalTooltip'
import { enumerateMetricBucketKeys, parseRangeEndpoint } from '@/utils/dateRange'

// UsagePerformanceCharts.vue plots request latency and output speed against one
// local calendar. Each series preserves measured zero and has an independent
// sample count because a request can have duration without streaming metrics.
ChartJS.register(CategoryScale, LinearScale, PointElement, LineElement, Legend, Tooltip, Filler)
onBeforeUnmount(hideExternalTooltip)

const props = defineProps<{
  points: PerformanceTrendPoint[] // Ascending populated buckets.
  loading: boolean // Shared request in progress.
  failed: boolean // Last request failed.
  startDate: string // Inclusive calendar or timestamp bound.
  endDate: string // Inclusive date or exclusive timestamp bound.
  granularity: 'hour' | 'day' // Selected calendar grouping.
}>()
const { t } = useI18n()
const { colors } = useChartTheme()

// Series pairs every measurement with its own denominator for the hover label.
interface Series {
  label: string // Localized legend label.
  color: string // Stable series color.
  value: 'avg_ttft_ms' | 'avg_duration_ms' | 'avg_tps' // Nullable mean.
  count: 'ttft_sample_count' | 'duration_sample_count' | 'tps_sample_count' // Sample count.
}

// buckets inserts missing calendar keys before rendering so adjacent rows in
// a sparse response cannot bridge hours or days with no traffic.
const buckets = computed(() => {
  if (props.loading || !props.points.length) return []
  const startAt = parseRangeEndpoint(props.startDate)
  const endAt = parseRangeEndpoint(props.endDate, { endOfDay: true })
  if (!startAt || !endAt) return []
  const byKey = new Map(props.points.map((point) => [point.bucket, point]))
  return enumerateMetricBucketKeys({ startAt, endAt, granularity: props.granularity }).map(
    (key) => ({ key, point: byKey.get(key) }),
  )
})

// buildChart uses one linear axis per card. Chart.js recalculates its bounds
// from visible datasets when the user toggles the duration legend.
function buildChart(key: 'latency' | 'tps', title: string, series: Series[]) {
  const formatValue = (value: number) => {
    if (key === 'tps') return `${value.toFixed(1)} tok/s`
    return value >= 1000 ? `${(value / 1000).toFixed(2)} s` : `${value} ms`
  }
  const datasets = series.map(({ label, color, value }) => {
    const data = buckets.value.map(({ point }) => point?.[value] ?? null)
    return {
      label,
      data,
      ...usageTrendLine(color),
    }
  })
  const ticks = { color: colors.value.text, font: { size: CHART_TICK_FONT_SIZE } }
  const grid = { color: colors.value.grid }
  const options: ChartOptions<'line'> = {
    responsive: true,
    maintainAspectRatio: false,
    interaction: { mode: 'index', intersect: false },
    plugins: {
      legend: usageTrendLegend(colors.value.text),
      tooltip: {
        enabled: false,
        external: externalTooltipHandler,
        callbacks: {
          title: (items) => buckets.value[items[0]?.dataIndex]?.key ?? '',
          label: ({ datasetIndex, dataIndex, raw }) => {
            const metric = series[datasetIndex]
            const count = buckets.value[dataIndex]?.point?.[metric.count]
            return `${metric.label}  ${formatValue(Number(raw))} · ${t('usage.performanceSamples', { count })}`
          },
        },
      },
    },
    scales: {
      x: usageTrendTimeAxis(props.granularity, colors.value),
      y: {
        grid,
        beginAtZero: true,
        ticks: { ...ticks, precision: 1, callback: (v) => formatValue(Number(v)) },
      },
    },
  }
  const labels = buckets.value.map(({ key: bucket }) => usageTrendLabel(bucket, props.granularity))
  return {
    key,
    title,
    hasData: datasets.some(({ data }) => data.some((value) => value != null)),
    data: { labels, datasets },
    options,
  }
}

// charts keeps first-response and total time on a common scale and gives
// output speed its own independent scale and unit.
const charts = computed(() => [
  buildChart('latency', t('usage.averageLatencyTrend'), [
    {
      label: t('usage.averageFirstResponse'),
      value: 'avg_ttft_ms',
      count: 'ttft_sample_count',
      color: CHART_PALETTE[0],
    },
    {
      label: t('usage.averageDurationTrendLabel'),
      value: 'avg_duration_ms',
      count: 'duration_sample_count',
      color: CHART_PALETTE[2],
    },
  ]),
  buildChart('tps', t('usage.averageTpsTrend'), [
    {
      label: t('usage.averageOutputSpeed'),
      value: 'avg_tps',
      count: 'tps_sample_count',
      color: CHART_PALETTE[1],
    },
  ]),
])
</script>
