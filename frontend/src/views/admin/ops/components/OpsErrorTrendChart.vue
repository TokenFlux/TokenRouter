<script setup lang="ts">
import { computed, onBeforeUnmount } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Chart as ChartJS,
  CategoryScale,
  Legend,
  LineElement,
  LinearScale,
  PointElement,
  Title,
  Tooltip,
} from 'chart.js'
import { Line } from 'vue-chartjs'
import type { OpsErrorTrendPoint } from '@/api/admin/ops.types'
import type { ChartState } from '../types'
import { trendLegend, trendSeries } from '../utils/opsTrend'
import { formatHistoryLabel, sumNumbers } from '../utils/opsFormatters'
import HelpTooltip from '@/components/common/HelpTooltip.vue'
import ChartSkeleton from '@/components/common/ChartSkeleton.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import { externalTooltipHandler, hideExternalTooltip } from '@/utils/chartExternalTooltip'
import { useChartTheme, CHART_TICK_FONT_SIZE } from '@/composables/useChartTheme'

// OpsErrorTrendChart.vue plots SLA errors, upstream failures excluding 429 and
// 529, and business-limit events as separate time series. Each plotted count
// follows a different recorded classification, so combining them into one
// request-failure total would lose the distinction between final outcomes and
// upstream attempts.
//
// Chart visibility follows the three plotted series. The request drilldown
// button follows SLA-counted failures, while the upstream drilldown button
// includes 429 and 529 attempt counts even though that plotted upstream line
// excludes them. Existing datasets remain visible during refresh, and the
// external tooltip is hidden when the component unmounts.

ChartJS.register(Title, Tooltip, Legend, LineElement, LinearScale, PointElement, CategoryScale)

// Hide the shared external tooltip when this chart leaves the page so its
// detached overlay does not outlive the displayed dataset.
onBeforeUnmount(hideExternalTooltip)

// Props supplies measured history and display controls for this Ops chart.
interface Props {
  fullscreen?: boolean // The wallboard omits dashboard drilldown dialogs.
  points: OpsErrorTrendPoint[] // ordered API history buckets
  loading: boolean // parent request in progress
  timeRange: string // selected history range token
}

// Component bindings read dashboard-owned measurements and translate labels for
// the rendered chart and its controls.
const props = defineProps<Props>()
const emit = defineEmits<{
  // openRequestErrors requests the SLA-counted request-error drilldown from the
  // dashboard.
  (e: 'openRequestErrors'): void
  // openUpstreamErrors requests upstream attempts, including rate-limit and
  // overload failures.
  (e: 'openUpstreamErrors'): void
}>()
const { t } = useI18n()

// Theme colors provide reactive axis and label contrast while dataset colors
// identify the metric series.
const { colors: themeColors, isDark } = useChartTheme()
const colors = computed(() => ({
  sla: isDark.value ? '#fb7185' : '#dc2626',
  upstream: isDark.value ? '#a78bfa' : '#7c3aed',
  limited: isDark.value ? '#fbbf24' : '#b45309',
  grid: themeColors.value.grid,
  text: themeColors.value.muted,
}))

// Request detail availability follows SLA errors, while upstream detail
// availability also includes throttling and overload attempts.
const totalRequestErrors = computed(() =>
  sumNumbers(props.points.map((p) => p.error_count_sla ?? 0)),
)

const totalUpstreamErrors = computed(() =>
  sumNumbers(
    props.points.map(
      (p) =>
        (p.upstream_error_count_excl_429_529 ?? 0) +
        (p.upstream_429_count ?? 0) +
        (p.upstream_529_count ?? 0),
    ),
  ),
)

// totalDisplayed sums the three plotted series so unplotted upstream 429 and 529
// counts do not create a chart.
const totalDisplayed = computed(() =>
  sumNumbers(
    props.points.map(
      (p) =>
        (p.error_count_sla ?? 0) +
        (p.upstream_error_count_excl_429_529 ?? 0) +
        (p.business_limited_count ?? 0),
    ),
  ),
)

// These flags enable detail navigation independently for SLA request failures
// and all recorded upstream failures.
const hasRequestErrors = computed(() => totalRequestErrors.value > 0)
const hasUpstreamErrors = computed(() => totalUpstreamErrors.value > 0)

// chartData combines the supplied bucket labels and values into datasets
// consumed by the chart renderer.
const chartData = computed(() => {
  if (!props.points.length || totalDisplayed.value <= 0) return null
  return {
    labels: props.points.map((p) => formatHistoryLabel(p.bucket_start, props.timeRange)),
    datasets: [
      trendSeries(
        t('admin.ops.errorsSla'),
        props.points.map((point) => point.error_count_sla ?? 0),
        colors.value.sla,
      ),
      trendSeries(
        t('admin.ops.upstreamExcl429529'),
        props.points.map((point) => point.upstream_error_count_excl_429_529 ?? 0),
        colors.value.upstream,
      ),
      trendSeries(
        t('admin.ops.businessLimited'),
        props.points.map((point) => point.business_limited_count ?? 0),
        colors.value.limited,
      ),
    ],
  }
})

// state prefers a populated chart during background refresh, then selects
// loading or empty presentation.
const state = computed<ChartState>(() => {
  if (chartData.value) return 'ready'
  if (props.loading) return 'loading'
  return 'empty'
})

// options configures responsive chart axes and the shared external tooltip used
// for point inspection.
const options = computed(() => {
  const c = colors.value
  return {
    responsive: true,
    maintainAspectRatio: false,
    interaction: { intersect: false, mode: 'index' as const },
    plugins: {
      legend: trendLegend(c.text),
      tooltip: {
        enabled: false,
        external: externalTooltipHandler,
      },
    },
    scales: {
      x: {
        type: 'category' as const,
        grid: { display: false },
        ticks: {
          color: c.text,
          font: { size: CHART_TICK_FONT_SIZE },
          maxTicksLimit: 8,
          maxRotation: 0,
          autoSkip: true,
          autoSkipPadding: 10,
        },
      },
      y: {
        type: 'linear' as const,
        display: true,
        position: 'left' as const,
        grid: { color: c.grid },
        ticks: {
          maxTicksLimit: 6,
          color: c.text,
          font: { size: CHART_TICK_FONT_SIZE },
          precision: 0,
        },
      },
    },
  }
})
</script>

<template>
  <div
    class="flex h-full flex-col rounded-surface bg-surface p-6 shadow-sm ring-1 ring-gray-900/5 dark:ring-dark-700"
  >
    <div class="mb-4 flex shrink-0 flex-wrap items-center justify-between gap-2">
      <h3 class="flex items-center gap-2 text-sm font-bold text-gray-900 dark:text-white">
        {{ t('admin.ops.errorTrend') }}
        <HelpTooltip :content="t('admin.ops.tooltips.errorTrend')" />
      </h3>
      <div v-if="!fullscreen" class="flex flex-wrap items-center gap-2">
        <button
          type="button"
          class="btn btn-secondary btn-sm"
          :disabled="!hasRequestErrors"
          @click="emit('openRequestErrors')"
        >
          {{ t('admin.ops.errorDetails.requestErrors') }}
        </button>
        <button
          type="button"
          class="btn btn-secondary btn-sm"
          :disabled="!hasUpstreamErrors"
          @click="emit('openUpstreamErrors')"
        >
          {{ t('admin.ops.errorDetails.upstreamErrors') }}
        </button>
      </div>
    </div>

    <div class="min-h-0 flex-1">
      <Line v-if="state === 'ready' && chartData" :data="chartData" :options="options" />
      <ChartSkeleton v-else-if="state === 'loading'" height="100%" />
      <div v-else class="flex h-full items-center justify-center">
        <EmptyState
          compact
          icon-name="chart"
          :title="t('common.noData')"
          :description="t('admin.ops.charts.emptyError')"
        />
      </div>
    </div>
  </div>
</template>
