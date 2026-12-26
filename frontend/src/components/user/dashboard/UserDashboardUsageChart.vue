<template>
  <div class="space-y-4" :aria-busy="loading">
    <!-- Metric cards select the trend while showing totals and comparison changes for the selected interval. -->
    <div
      class="dash-rise-item grid grid-cols-2 gap-4 lg:grid-cols-4"
      :style="{ '--rise-i': 0 }"
      role="tablist"
      :aria-label="t('dashboard.usageChart.metricsLabel')"
    >
      <button
        v-for="item in staticMetricCards"
        :key="item.key"
        type="button"
        role="tab"
        :data-testid="`usage-metric-${item.key}`"
        :aria-selected="metric === item.key"
        class="metric-card card flex min-w-0 flex-col gap-1 overflow-hidden p-4 text-left transition-colors duration-fast sm:gap-3"
        :class="metric === item.key ? 'choice-card-selected' : 'hover:bg-surface-hover'"
        @click="selectMetric(item.key)"
      >
        <div class="flex min-w-0 items-center gap-2">
          <span
            class="flex h-5 w-5 shrink-0 items-center justify-center rounded-compact sm:h-7 sm:w-7"
            :class="[METRIC_TONES[item.key].tile, METRIC_TONES[item.key].icon]"
          >
            <Icon :name="item.icon" size="sm" />
          </span>
          <span class="truncate text-xs font-medium text-gray-500 dark:text-dark-400">{{
            item.label
          }}</span>
        </div>
        <div class="flex min-w-0 items-end justify-between gap-3">
          <Skeleton v-if="!loaded" :width="96" :height="32" />
          <span
            v-else
            class="min-w-0 truncate text-2xl font-semibold tracking-tight tabular-nums text-gray-900 dark:text-dark-50"
          >
            <!-- Keep animated digits visual and expose the settled value to screen readers. -->
            <span aria-hidden="true">{{ animatedMetricValues[item.key] }}</span>
            <span class="sr-only">{{ item.value }}</span>
          </span>
          <UsageSparkline
            v-if="loaded"
            class="metric-sparkline choice-sparkline h-8 w-20 shrink-0"
            :values="item.series"
            :style="item.key === 'cacheHitRate' && isRate ? { color: rateColor } : undefined"
            :data-testid="`usage-sparkline-${item.key}`"
          />
        </div>
        <Skeleton v-if="!loaded" :width="120" :height="20" />
        <span
          v-else
          class="flex min-w-0 flex-wrap items-center gap-1 text-xs text-gray-500 dark:text-dark-400 sm:gap-2"
          :data-testid="`usage-delta-${item.key}`"
        >
          <template v-if="item.delta">
            <span
              class="inline-flex shrink-0 items-center gap-1 rounded-full px-2 py-0.5 font-medium tabular-nums"
              :class="deltaToneClasses[item.key === 'cacheHitRate' ? item.delta.tone : 'flat']"
            >
              <Icon :name="deltaIcons[item.delta.tone]" size="xs" :animate-on-hover="false" />
              {{ item.delta.text }}
            </span>
            <span class="sm:hidden">{{ t('dashboard.usageChart.vsPreviousShort') }}</span>
            <span class="hidden sm:inline">{{ t('dashboard.usageChart.vsPrevious') }}</span>
          </template>
          <span v-else class="truncate">{{ t('dashboard.usageChart.noPrevious') }}</span>
        </span>
      </button>
    </div>

    <!-- Place the ranking below the chart until the xl layout has room for both. -->
    <div class="dash-rise-item grid grid-cols-1 gap-4 xl:grid-cols-3" :style="{ '--rise-i': 1 }">
      <div
        ref="chartCardRef"
        class="card flex min-w-0 flex-col p-4 xl:col-span-2"
        data-testid="usage-chart-card"
      >
        <div class="mb-4 flex min-h-7 flex-wrap items-center justify-between gap-2">
          <div class="flex items-baseline gap-2">
            <h3
              class="text-sm font-semibold text-gray-900 dark:text-dark-50"
              data-testid="usage-chart-title"
            >
              {{ chartTitle }}
            </h3>
            <span class="text-xs text-gray-500 dark:text-dark-400">{{ granularityHint }}</span>
          </div>
          <div
            class="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-1 text-xs text-ink-secondary"
          >
            <span
              v-if="isRate"
              class="inline-flex items-center gap-2"
              data-testid="usage-legend-current"
            >
              <span class="h-0.5 w-4 rounded-full" :style="{ backgroundColor: rateColor }"></span>
              {{ t('dashboard.usageChart.currentPeriod') }}
            </span>
            <template v-else>
              <component
                :is="barSeries.length > 1 ? 'button' : 'span'"
                v-for="series in barSeries"
                :key="series.key"
                :type="barSeries.length > 1 ? 'button' : undefined"
                class="inline-flex min-h-7 min-w-0 max-w-full items-center gap-2 transition-colors duration-fast"
                :class="[
                  hiddenSeries.has(series.key) && 'text-ink-muted line-through',
                  barSeries.length > 1 && 'hover:text-ink',
                ]"
                :aria-pressed="barSeries.length > 1 ? !hiddenSeries.has(series.key) : undefined"
                :data-testid="`usage-series-${series.key}`"
                :title="series.label"
                @click="toggleSeries(series.key)"
              >
                <span
                  class="h-2 w-2 shrink-0 rounded-full"
                  :class="{ 'opacity-30': hiddenSeries.has(series.key) }"
                  :style="{
                    backgroundColor: series.color,
                    backgroundImage: series.key === 'others' ? otherLegendFill : undefined,
                  }"
                ></span>
                <span class="max-w-40 truncate">{{ series.label }}</span>
              </component>
            </template>
          </div>
        </div>

        <div class="relative h-64 sm:h-80">
          <ChartSkeleton v-if="!loaded" variant="plot" height="100%" />
          <div
            v-else-if="!hasUsage"
            data-testid="usage-chart-empty"
            class="flex h-full flex-col items-center justify-center gap-2 text-sm text-gray-500 dark:text-dark-400"
          >
            <Icon name="chart" size="lg" class="text-gray-300 dark:text-dark-600" />
            {{ t('dashboard.usageChart.empty') }}
          </div>
          <template v-else-if="!isRate">
            <Bar
              :key="chartKey"
              :data="barData"
              :options="barOptions"
              :plugins="usageBarPlugins"
              :aria-label="chartTitle"
              dataset-id-key="key"
            />
            <div
              v-if="barTooltip"
              role="tooltip"
              class="bar-tooltip pointer-events-none absolute z-chart-tooltip rounded-control border border-black/8 bg-surface p-1.5 text-xs tabular-nums text-ink shadow-lg dark:border-dark-600"
              :style="barTooltip.style"
            >
              <div class="px-1.5 py-1 font-semibold">{{ barTooltip.date }}</div>
              <div
                v-for="row in barTooltip.rows"
                :key="row.key"
                class="bar-tooltip-row flex gap-2 rounded-compact p-1.5 data-[active=true]:bg-surface-hover dark:data-[active=true]:bg-surface-strong"
                :data-active="row.active"
              >
                <span
                  class="w-1 shrink-0 rounded-full"
                  :style="{
                    backgroundColor: row.color,
                    backgroundImage: row.key === 'others' ? otherLegendFill : undefined,
                  }"
                ></span>
                <div class="bar-tooltip-values flex min-w-0 flex-1 flex-wrap items-center gap-x-2">
                  <span
                    class="bar-tooltip-name min-w-0 flex-1 truncate"
                    :class="{ 'font-semibold': row.active }"
                    >{{ row.label }}</span
                  >
                  <span>{{ row.amount }}</span>
                  <span
                    v-if="row.share"
                    class="bar-tooltip-share ml-auto w-12 text-right text-ink-secondary"
                    >{{ row.share }}</span
                  >
                </div>
              </div>
              <div
                v-if="barTooltip.total"
                class="bar-tooltip-total mt-1 flex flex-wrap justify-between gap-x-2 border-t border-black/6 px-1.5 pb-1 pt-2 font-semibold dark:border-dark-600"
              >
                <span>{{ t('dashboard.usageChart.series.total') }}</span>
                <span>{{ barTooltip.total }}</span>
              </div>
            </div>
          </template>
          <template v-else>
            <Line
              ref="lineRef"
              :key="chartKey"
              :data="lineData"
              :aria-label="chartTitle"
              :options="lineOptions"
              :plugins="chartPlugins"
            />
            <!-- The drawing plugin publishes the incomplete bucket position for this decorative endpoint after each redraw. -->
            <span
              v-if="livePoint"
              data-testid="usage-live-point"
              class="pointer-events-none absolute"
              :style="{ left: `${livePoint.x}px`, top: `${livePoint.y}px`, color: rateColor }"
              aria-hidden="true"
            >
              <span
                class="live-point-ping absolute -left-1.5 -top-1.5 h-3 w-3 animate-ping rounded-full bg-current opacity-60 motion-reduce:animate-none"
              ></span>
              <span
                class="absolute -left-1 -top-1 h-2 w-2 rounded-full bg-current ring-2 ring-white dark:ring-dark-900"
              ></span>
            </span>
          </template>
        </div>
      </div>

      <UserDashboardTopModels class="xl:col-span-1" :model-colors="modelColors" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { usePreferredReducedMotion } from '@vueuse/core'
import {
  Chart as ChartJS,
  CategoryScale,
  LinearScale,
  BarElement,
  PointElement,
  LineElement,
  Tooltip,
  type Chart,
  type ChartDataset,
  type Plugin,
  type ScriptableLineSegmentContext,
  type TooltipItem,
} from 'chart.js'
import { Bar, Line } from 'vue-chartjs'
import ChartSkeleton from '@/components/common/ChartSkeleton.vue'
import Skeleton from '@/components/common/Skeleton.vue'
import Icon from '@/components/icons/Icon.vue'
import type { IconName } from '@/components/icons/registry'
import UsageSparkline from './UsageSparkline.vue'
import UserDashboardTopModels from './UserDashboardTopModels.vue'
import { useBalanceDisplay } from '@/composables/useBalanceDisplay'
import { useTrendChart } from '@/components/charts/useTrendChart'
import {
  CHART_OTHER_COLOR,
  CHART_SERIES_COLORS,
  CHART_TICK_FONT_SIZE,
} from '@/composables/useChartTheme'
import { useCountUp } from '@/composables/useCountUp'
import { externalTooltipHandler, hideExternalTooltip } from '@/utils/chartExternalTooltip'
import { formatNumberLocaleString as formatNumber, formatTokensK } from '@/utils/format'
import { splitModelTrend } from './topModels'
import { useUsageBarHover } from './useUsageBarHover'
import { cacheHitRateOf } from './usageChartData'
import { CHART_REVEAL_MS, COUNT_UP_MS } from './dashboardMotion'
import { OTHER_MODEL_STRIPE, METRIC_TONES, MODEL_STACK_COLORS, otherModelFill } from './metricTones'
import { injectUsageChartState, type UsageMetric } from './usageChartState'

// UserDashboardUsageChart.vue pairs selectable metric totals with the current interval's
// trend. Additive metrics stack absolute quantities; cache hit rate uses a 0–100% line.
// The comparison interval contributes to the card deltas only.

ChartJS.register(CategoryScale, LinearScale, BarElement, PointElement, LineElement, Tooltip)

type BarSeries = {
  key: string
  model?: string
  label: string
  color: string
  values: number[]
}

const CARD_SURFACE = { light: '#FFFFFF', dark: '#0F0F10' }
const OPEN_SEGMENT_DASH = [4, 4]
const LABEL_HEIGHT = 18
const LABEL_PADDING_X = 6
const REVEAL_MARGIN = 10

// Translations, balance formatting, chart theme, and injected usage state supply the metric
// cards and their shared trend selection.
const { t } = useI18n()
const { formatBalanceAmount } = useBalanceDisplay()
const {
  colors: themeColors,
  isDark,
  timeAxis,
  valueAxis,
  linePlugins,
  barPlugins,
  drawAverageLine,
} = useTrendChart()
const rateColor = CHART_SERIES_COLORS.cacheHitRate
const stripe = computed(() => (isDark.value ? OTHER_MODEL_STRIPE.dark : OTHER_MODEL_STRIPE.light))
const otherBarFill = computed(() => otherModelFill(stripe.value))
const otherLegendFill = computed(
  () => `repeating-linear-gradient(135deg, ${stripe.value} 0 2px, transparent 2px 4px)`,
)
const reducedMotion = usePreferredReducedMotion()
const {
  metric,
  activeRange,
  loading,
  loaded,
  current,
  ranking,
  previousTotals,
  totals,
  selectMetric,
} = injectUsageChartState()

const isRate = computed(() => metric.value === 'cacheHitRate')
const hiddenSeries = ref(new Set<string>())
const lineRef = ref<{ chart?: Chart /* Mounted Chart.js drawing instance. */ } | null>(null)
const chartCardRef = ref<HTMLElement | null>(null)
const livePoint = ref<{
  x: number // Canvas endpoint horizontal pixels.
  y: number // Canvas endpoint vertical pixels.
} | null>(null)

// chartTitle and granularityHint label the selected metric and bucket precision using the
// current dashboard query state.
const chartTitle = computed(() =>
  t('dashboard.usageChart.trendTitle', {
    metric: t(`dashboard.usageChart.metrics.${metric.value}`),
  }),
)

const granularityHint = computed(() =>
  activeRange.value.granularity === 'hour'
    ? t('dashboard.usageChart.byHour')
    : t('dashboard.usageChart.byDay'),
)

// deltaToneClasses and deltaIcons describe increase, decrease, and unchanged comparisons;
// non-cache metrics use neutral badge colors regardless of direction.
const deltaToneClasses = {
  up: 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400',
  down: 'bg-red-500/10 text-red-600 dark:text-red-400',
  flat: 'bg-surface-subtle text-gray-500 dark:text-dark-300',
}

const deltaIcons: Record<keyof typeof deltaToneClasses, IconName> = {
  up: 'trendingUp',
  down: 'trendingDown',
  flat: 'minus',
}

// Delta pairs formatted comparison text with its directional icon and tone category.
type Delta = {
  text: string // Formatted change amount.
  tone: keyof typeof deltaToneClasses // Rounded comparison direction.
}

// percentDelta computes the rounded percentage change from a positive comparison value.
// Missing or nonpositive prior values return null because a relative percentage cannot
// describe their comparison baseline.
const percentDelta = (currentValue: number, previousValue: number | undefined): Delta | null => {
  if (previousValue === undefined || previousValue <= 0) return null
  const change = ((currentValue - previousValue) / previousValue) * 100
  const percent = Math.round(change)
  if (percent === 0) return { text: '0%', tone: 'flat' }
  return { text: `${percent > 0 ? '+' : ''}${percent}%`, tone: percent > 0 ? 'up' : 'down' }
}

// pointDelta computes the cache-hit change in percentage points to one decimal place.
// Missing rates return null, while a rounded zero produces the neutral badge and unchanged-
// direction icon.
const pointDelta = (
  currentValue: number | null,
  previousValue: number | null | undefined,
): Delta | null => {
  if (currentValue === null || previousValue === null || previousValue === undefined) return null
  const change = Math.round((currentValue - previousValue) * 10) / 10
  if (change === 0) return { text: '0 pt', tone: 'flat' }
  return {
    text: `${change > 0 ? '+' : ''}${change.toFixed(1)} pt`,
    tone: change > 0 ? 'up' : 'down',
  }
}

// formatPercent renders one decimal percentage or a dash for an undefined rate. Null
// represents missing input-side usage, which the card distinguishes from a measured zero
// cache-hit percentage.
const formatPercent = (value: number | null): string =>
  value === null ? '—' : `${value.toFixed(1)}%`

// formatCostTotal retains four decimal places for spending below one balance unit.
const formatCostTotal = (value: number): string =>
  formatBalanceAmount(value, { fractionDigits: value >= 1 ? 2 : 4 })

// Animated card values follow totals while static card series, deltas, and settled
// screen-reader strings live in separate computeds so count-up animation frames only
// format the four tweened numbers without remapping bucket series.
const animatedRequests = useCountUp(() => totals.value.requests, COUNT_UP_MS)
const animatedTokens = useCountUp(() => totals.value.tokens, COUNT_UP_MS)
const animatedCost = useCountUp(() => totals.value.cost, COUNT_UP_MS)
const animatedHitRate = useCountUp(() => totals.value.cacheHitRate ?? 0, COUNT_UP_MS)

// Only cache-hit percentages can be missing: no input differs from zero hits.
const currentMetricSeries = computed(() => ({
  requests: current.value.map((point) => point.requests),
  tokens: current.value.map((point) => point.total_tokens),
  cost: current.value.map((point) => point.actual_cost),
  cacheHitRate: current.value.map((point) =>
    cacheHitRateOf(point.input_tokens, point.cache_creation_tokens, point.cache_read_tokens),
  ),
}))

// staticMetricCards pairs each settled total with its period-over-period delta and
// sparkline series independently of per-frame count-up values.
const staticMetricCards = computed(() => {
  const now = totals.value
  const prev = previousTotals.value
  const series = currentMetricSeries.value
  return [
    {
      key: 'requests' as const,
      icon: 'swap' as IconName,
      label: t('dashboard.usageChart.metrics.requests'),
      value: formatNumber(now.requests),
      delta: percentDelta(now.requests, prev?.requests),
      series: series.requests,
    },
    {
      key: 'tokens' as const,
      icon: 'layers' as IconName,
      label: t('dashboard.usageChart.metrics.tokens'),
      value: formatTokensK(now.tokens),
      delta: percentDelta(now.tokens, prev?.tokens),
      series: series.tokens,
    },
    {
      key: 'cost' as const,
      icon: 'dollar' as IconName,
      label: t('dashboard.usageChart.metrics.cost'),
      value: formatCostTotal(now.cost),
      delta: percentDelta(now.cost, prev?.cost),
      series: series.cost,
    },
    {
      key: 'cacheHitRate' as const,
      icon: 'database' as IconName,
      label: t('dashboard.usageChart.metrics.cacheHitRate'),
      value: formatPercent(now.cacheHitRate),
      delta: pointDelta(now.cacheHitRate, prev?.cacheHitRate),
      series: series.cacheHitRate,
    },
  ]
})

// animatedMetricValues formats only the tweened display strings updated on animation frames.
const animatedMetricValues = computed<Record<UsageMetric, string>>(() => ({
  requests: formatNumber(Math.round(animatedRequests.value)),
  tokens: formatTokensK(animatedTokens.value),
  cost: formatCostTotal(animatedCost.value),
  cacheHitRate: totals.value.cacheHitRate === null ? '—' : formatPercent(animatedHitRate.value),
}))

// Keep colors and order tied to the full selection, not the visible subset or
// the local leaders in an individual hour. Missing detail falls back to totals.
const barSeries = computed<BarSeries[]>(() => {
  const key = metric.value
  if (key === 'cacheHitRate') return []
  const split = splitModelTrend(current.value, ranking.value, key)
  if (!split.length) {
    return [
      {
        key,
        label:
          key === 'cost'
            ? t('dashboard.usageChart.series.actualCost')
            : t(`dashboard.usageChart.metrics.${key}`),
        color: MODEL_STACK_COLORS[0],
        values: currentMetricSeries.value[key],
      },
    ]
  }
  return split.map(({ model, values }, index) => ({
    key: model === null ? 'others' : `model:${model}`,
    model: model ?? undefined,
    label: model === null ? t('dashboard.usageChart.series.others') : model || t('common.unknown'),
    color: model === null ? CHART_OTHER_COLOR : MODEL_STACK_COLORS[index],
    values,
  }))
})

// The ranking stays sorted by amount even when the stack follows first use.
const modelColors = computed(() => {
  const colors = new Map<string, string>()
  for (const { model, color } of barSeries.value) {
    if (model !== undefined) colors.set(model, color)
  }
  return colors
})

const hasUsage = computed(() =>
  metric.value === 'cacheHitRate'
    ? totals.value.cacheHitRate !== null
    : totals.value[metric.value] > 0,
)

// shortLabel abbreviates a bucket timestamp to hours or month-day according to query
// precision. The tooltip title retains the full timestamp so abbreviated axis labels remain
// distinguishable.
const shortLabel = (date: string): string =>
  activeRange.value.granularity === 'hour' ? date.slice(11, 16) : date.slice(5, 10)
// axisLabels follows current bucket order, while theme colors below supply the plot line and
// annotation surface colors.
const axisLabels = computed(() => current.value.map((point) => shortLabel(point.date)))

const surfaceColor = computed(() => (isDark.value ? CARD_SURFACE.dark : CARD_SURFACE.light))

const { hover: barHover, plugin: barHoverPlugin } = useUsageBarHover()
const usageBarPlugins = [...barPlugins, barHoverPlugin]
const visibleSeries = computed(() =>
  barSeries.value.filter((series) => !hiddenSeries.value.has(series.key)),
)
const barData = computed(() => ({
  labels: axisLabels.value,
  datasets: visibleSeries.value.map(({ key, label, color, values }) => {
    const fill = key === 'others' ? otherBarFill.value : color
    return {
      key,
      label,
      data: values,
      backgroundColor: fill,
      hoverBackgroundColor: fill,
      borderRadius: 0,
      maxBarThickness: 44,
    }
  }),
}))

// Keep at least one series visible so the chart can always be restored via its legend.
function toggleSeries(key: string) {
  if (hiddenSeries.value.delete(key)) return
  if (visibleSeries.value.length > 1) hiddenSeries.value.add(key)
}

// openBucketIndex identifies the final still-accumulating bucket when the interval includes
// the current instant and contains multiple points.
const openBucketIndex = computed(() =>
  activeRange.value.endAt.getTime() > Date.now() && current.value.length > 1
    ? current.value.length - 1
    : null,
)

// segmentStyle marks the line segment entering the incomplete final bucket, distinguishing
// its provisional value from completed bucket observations.
const segmentStyle = {
  borderDash: (context: ScriptableLineSegmentContext) =>
    context.p1DataIndex === openBucketIndex.value ? OPEN_SEGMENT_DASH : undefined,
}

const lineData = computed(() => {
  const data = currentMetricSeries.value.cacheHitRate
  const rate: ChartDataset<'line', Array<number | null>> = {
    label: t('dashboard.usageChart.metrics.cacheHitRate'),
    data,
    borderColor: rateColor,
    backgroundColor: rateColor,
    borderWidth: 2,
    fill: false,
    cubicInterpolationMode: 'monotone',
    segment: segmentStyle,
    pointRadius: data.filter((value) => value !== null).length === 1 ? 3 : 0,
    pointHoverRadius: 5,
    pointHoverBorderWidth: 2,
    pointHoverBorderColor: surfaceColor.value,
    pointHoverBackgroundColor: rateColor,
    spanGaps: true,
  }
  return { labels: axisLabels.value, datasets: [rate] }
})

// formatAxisValue formats vertical ticks according to the selected metric. Cost ticks omit
// the currency symbol to save axis space, while token and request ticks use their shared
// display formatters.
const formatAxisValue = (value: number): string => {
  if (metric.value === 'tokens') return formatTokensK(value)
  if (metric.value === 'cacheHitRate') return `${value}%`
  if (metric.value === 'cost') return String(Math.round(value * 10000) / 10000)
  return formatNumber(value)
}

const formatAmount = (value: number) =>
  metric.value === 'cost' ? formatBalanceAmount(value, { fractionDigits: 4 }) : formatNumber(value)

// Sort the breakdown independently of stack order. Hidden models still count
// toward the complete bucket total and each visible model's share.
const barTooltip = computed(() => {
  if (!barHover.value || isRate.value) return null
  const { index, datasetIndex, style } = barHover.value
  const total = currentMetricSeries.value[metric.value][index]
  if (!total) return null
  const split = barSeries.value.length > 1
  const selected = datasetIndex === undefined ? undefined : visibleSeries.value[datasetIndex]
  const rows = visibleSeries.value
    .filter(({ values }) => values[index] > 0)
    .sort((a, b) => b.values[index] - a.values[index])
    .map(({ key, label, color, values }) => ({
      key,
      label,
      color,
      active: key === selected?.key,
      amount: formatAmount(values[index]),
      share: split ? formatPercent((values[index] / total) * 100) : '',
    }))
  if (!rows.length) return null
  return { style, date: current.value[index].date, rows, total: split ? formatAmount(total) : '' }
})

// Exclude the open bucket and absent samples, but keep measured zeroes.
const closedAverage = computed(() => {
  const closed = currentMetricSeries.value.cacheHitRate.filter(
    (value, index): value is number => value !== null && index !== openBucketIndex.value,
  )
  return closed.length ? closed.reduce((sum, value) => sum + value, 0) / closed.length : null
})

const chartOptions = computed(() => ({
  responsive: true,
  maintainAspectRatio: false,
  animation: false as const,
  interaction: { intersect: false, mode: 'index' as const },
  layout: { padding: { right: isRate.value ? 8 : 0 } },
  scales: {
    x: { ...timeAxis(), stacked: !isRate.value },
    y: {
      ...valueAxis({
        integer: metric.value === 'requests' || metric.value === 'tokens',
        format: formatAxisValue,
      }),
      beginAtZero: true,
      stacked: !isRate.value,
      ...(isRate.value && { max: 100 }),
    },
  },
}))

const lineOptions = computed(() => ({
  ...chartOptions.value,
  plugins: {
    legend: { display: false },
    tooltip: {
      enabled: false,
      external: externalTooltipHandler,
      callbacks: {
        title: (items: TooltipItem<'line'>[]) => current.value[items[0]?.dataIndex]?.date ?? '',
        label: (item: TooltipItem<'line'>) =>
          `${item.dataset.label}: ${formatPercent(item.raw as number)}`,
      },
    },
  },
}))

// Bars rise together; only the line needs the clipped reveal and canvas annotations.
const barOptions = computed(() => ({
  ...chartOptions.value,
  plugins: { legend: { display: false }, tooltip: { enabled: false } },
  animation: reducedMotion.value === 'reduce' ? (false as const) : { duration: CHART_REVEAL_MS },
}))

// Keep the average label inside the frame even at 0% and 100%.
function drawAverage(chart: Chart) {
  const average = closedAverage.value
  if (average === null || !chart.isDatasetVisible(0)) return
  const { ctx, chartArea, scales } = chart
  const y = scales.y.getPixelForValue(average)
  drawAverageLine(chart, y)
  ctx.font = `500 ${CHART_TICK_FONT_SIZE + 1}px ${ChartJS.defaults.font.family}`
  ctx.textBaseline = 'middle'
  const text = `${t('dashboard.usageChart.average')} · ${formatPercent(average)}`
  const width = ctx.measureText(text).width + LABEL_PADDING_X * 2
  const x = chartArea.right - width - 4
  const top = Math.min(
    Math.max(y - LABEL_HEIGHT / 2, chartArea.top + 4),
    chartArea.bottom - LABEL_HEIGHT - 4,
  )
  ctx.fillStyle = surfaceColor.value
  ctx.fillRect(x, top, width, LABEL_HEIGHT)
  ctx.fillStyle = themeColors.value.muted
  ctx.fillText(text, x + LABEL_PADDING_X, top + LABEL_HEIGHT / 2)
}

// revealProgress and revealFrame track the active left-to-right reveal; a completed or
// reduced-motion reveal uses progress one and no scheduled frame.
let revealProgress = 1
let revealFrame = 0

// revealPlugin brackets dataset drawing with a saved canvas clip, then restores it after
// annotations and updates the positioned live endpoint.
const revealPlugin: Plugin<'line'> = {
  id: 'usageReveal',
  // beforeDatasetsDraw saves canvas state and clips the active reveal region.
  // afterDatasetsDraw owns the matching restore so current lines and annotations share
  // the same reveal progress while subsequent chart drawing regains the full canvas.
  beforeDatasetsDraw(chart) {
    const { ctx, chartArea } = chart
    ctx.save()
    if (revealProgress < 1) {
      ctx.beginPath()
      ctx.rect(
        chartArea.left - REVEAL_MARGIN,
        0,
        (chartArea.width + REVEAL_MARGIN * 2) * revealProgress,
        chart.height,
      )
      ctx.clip()
    }
  },
  // afterDatasetsDraw paints annotations inside the saved reveal region and restores canvas
  // state. It pairs with this plugin's beforeDatasetsDraw so later chart drawing is not left
  // clipped.
  afterDatasetsDraw(chart) {
    drawAverage(chart)
    chart.ctx.restore()
  },
  // afterDraw refreshes the HTML endpoint position after the canvas layout and datasets
  // settle.
  afterDraw(chart) {
    updateLivePoint(chart)
  },
}

// Missing input has no rate, even if Chart.js places the skipped point on the baseline.
const updateLivePoint = (chart: Chart) => {
  const index = openBucketIndex.value
  const meta = chart.getDatasetMeta(0)
  const point =
    index === null || currentMetricSeries.value.cacheHitRate[index] === null || revealProgress < 1
      ? null
      : meta?.data[index]
  if (!point || meta.hidden || !Number.isFinite(point.x) || !Number.isFinite(point.y)) {
    if (livePoint.value) livePoint.value = null
    return
  }
  if (livePoint.value?.x === point.x && livePoint.value?.y === point.y) return
  livePoint.value = { x: point.x, y: point.y }
}

// chartPlugins preserves crosshair drawing before reveal clipping so the guide and datasets
// use their intended canvas layering.
const chartPlugins = [...linePlugins, revealPlugin]

// cancelReveal cancels the scheduled reveal frame and clears its handle. Repeated calls are
// safe during replacement animation setup and component disposal, when a frame may already
// have completed.
const cancelReveal = () => {
  if (revealFrame) cancelAnimationFrame(revealFrame)
  revealFrame = 0
}

// playReveal restarts the left-to-right chart reveal using the current layout for every
// frame. It first cancels the previous frame chain so metric and data changes cannot animate
// the same chart concurrently. Reduced-motion preference or missing animation-frame support
// immediately selects full progress. Otherwise a cubic easing curve advances a clipped
// redraw until completion, with the component owning cancellation of the latest frame handle
// during disposal.
const playReveal = () => {
  cancelReveal()
  if (reducedMotion.value === 'reduce' || typeof requestAnimationFrame !== 'function') {
    revealProgress = 1
    return
  }
  revealProgress = 0
  const startedAt = performance.now()
  // tick advances reveal progress and redraws the current chart at this animation timestamp.
  // It schedules another frame while incomplete and clears the frame handle when the reveal
  // finishes.
  const tick = (now: number) => {
    const progress = Math.min((now - startedAt) / CHART_REVEAL_MS, 1)
    // Cubic easing advances quickly and slows toward completion.
    revealProgress = 1 - Math.pow(1 - progress, 3)
    lineRef.value?.chart?.draw()
    revealFrame = progress < 1 ? requestAnimationFrame(tick) : 0
  }
  revealFrame = requestAnimationFrame(tick)
}

// Recreate the canvas for a fresh entrance when its metric or interval changes.
const chartKey = ref(0)

watch([current, metric], () => {
  chartKey.value += 1
  hiddenSeries.value.clear()
  livePoint.value = null
  hideExternalTooltip()
  if (isRate.value) playReveal()
  else cancelReveal()
})

// Cancel the owned animation frame and hide the shared external tooltip before navigation
// removes this chart from the document.
onBeforeUnmount(() => {
  cancelReveal()
  hideExternalTooltip()
})

// DashboardView uses chartCardRef to scroll this card into view after a heatmap date selects
// hourly details.
defineExpose({ chartCardRef })
</script>

<style scoped>
/* Show the sparkline when its card has enough inline space for both numbers and the trend, preserving numeric readability in narrower cards. */
.metric-card {
  container-type: inline-size;
}

.metric-sparkline {
  display: none;
}

@container (min-width: 200px) {
  .metric-sparkline {
    display: block;
  }
}

.bar-tooltip {
  container-type: inline-size;
  overflow-wrap: anywhere;
}

/* Stack amounts below the name when only a narrow strip beside the bar is available. */
@container (max-width: 240px) {
  .bar-tooltip-row {
    @apply gap-1 p-1;
  }

  .bar-tooltip-values {
    @apply gap-x-1;
  }

  .bar-tooltip-name {
    flex-basis: 100%;
  }

  .bar-tooltip-share {
    width: auto;
  }
}
</style>
