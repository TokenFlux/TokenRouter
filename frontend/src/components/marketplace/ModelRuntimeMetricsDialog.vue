<template>
  <BaseDialog
    :show="show"
    :title="model?.display_name || model?.id || ''"
    width="wide"
    :panel-data="{ 'data-testid': 'model-runtime-metrics-dialog' }"
    @close="emit('close')"
  >
    <template v-if="model" #header-icon>
      <span
        class="flex h-10 w-10 shrink-0 items-center justify-center rounded-surface border border-gray-200 bg-surface-subtle dark:border-dark-600"
      >
        <ModelIcon :model="model.id" size="22px" />
      </span>
    </template>

    <template v-if="model" #subtitle>
      <div class="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-1">
        <ModelIdLabel :model-id="model.id" />
        <span
          v-if="group && siblingGroups.length <= 1"
          class="inline-flex items-center gap-1 rounded-compact bg-surface-subtle px-1.5 py-0.5 text-xs font-medium text-gray-600 dark:text-dark-300"
        >
          <ProviderIcon :brand="groupBrandSource(group)" size="12px" hide-fallback />
          {{ group.name }}
        </span>
      </div>
    </template>

    <div class="space-y-4">
      <!-- Time controls combine quick presets, custom calendar selection, and manual refresh. -->
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div v-segmented class="segmented h-9 items-stretch" data-testid="runtime-metrics-presets">
          <button
            v-for="item in presetButtons"
            :key="item.key"
            type="button"
            class="segmented-item px-3 text-xs font-medium"
            :class="{ 'segmented-item-active': preset === item.key }"
            :data-testid="`runtime-metrics-preset-${item.key}`"
            @click="selectPreset(item.key)"
          >
            {{ item.label }}
          </button>
        </div>

        <div class="flex min-w-0 flex-wrap items-center gap-2">
          <DateRangePicker
            :start-date="activeRange.pickerStart"
            :end-date="activeRange.pickerEnd"
            @change="handleCustomRange"
          />
          <button
            type="button"
            class="btn btn-secondary btn-icon shrink-0"
            :disabled="loading"
            :title="t('common.refresh')"
            :aria-label="t('common.refresh')"
            data-testid="runtime-metrics-refresh"
            @click="loadMetrics(true)"
          >
            <Icon name="refresh" size="sm" :class="loading ? 'animate-spin' : ''" />
          </button>
        </div>
      </div>

      <p
        v-if="rangeWarning"
        class="text-xs font-medium text-amber-600 dark:text-amber-400"
        data-testid="runtime-metrics-range-warning"
      >
        {{ rangeWarning }}
      </p>

      <!-- Compact group pills sit above the metric cards so switching groups updates the data directly beneath. -->
      <div
        v-if="siblingGroups.length > 1"
        class="flex flex-wrap items-center gap-1.5"
        role="group"
        :aria-label="t('marketplace.runtimeMetrics.groupSwitchLabel')"
        data-testid="runtime-metrics-group-switch"
      >
        <button
          v-for="item in siblingGroups"
          :key="item.group.id"
          type="button"
          class="inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-xs font-medium transition-colors duration-fast"
          :class="
            item.group.id === activeGroupId
              ? 'border-black/30 bg-surface text-gray-900 dark:border-dark-400 dark:text-white'
              : 'control-surface text-gray-600 hover:text-gray-900 dark:text-dark-300 dark:hover:text-dark-100'
          "
          :aria-pressed="item.group.id === activeGroupId"
          :data-testid="`runtime-metrics-group-${item.group.id}`"
          @click="handleGroupChange(item.group.id)"
        >
          <ProviderIcon :brand="groupBrandSource(item.group)" size="14px" hide-fallback />
          <span class="truncate">{{ item.group.name }}</span>
        </button>
      </div>

      <!-- Metric selector cards display weighted averages and sparklines for group-enabled metrics only. -->
      <div
        v-if="enabledMetrics.length > 0"
        class="grid gap-3"
        :class="summaryGridClass"
        role="tablist"
        :aria-label="t('marketplace.runtimeMetrics.title')"
      >
        <button
          v-for="metricKey in enabledMetrics"
          :key="metricKey"
          type="button"
          role="tab"
          :aria-selected="selectedMetric === metricKey"
          :data-testid="`runtime-metric-card-${metricKey}`"
          class="flex min-w-0 flex-col gap-2 rounded-surface border bg-surface p-3.5 text-left transition-colors duration-fast"
          :class="
            selectedMetric === metricKey
              ? 'border-black/30 dark:border-dark-400'
              : 'control-surface'
          "
          @click="selectedMetric = metricKey"
        >
          <span class="truncate text-xs font-medium text-gray-500 dark:text-dark-400">
            {{ t(`marketplace.runtimeMetrics.metrics.${metricKey}`) }}
          </span>
          <div class="flex min-w-0 items-end justify-between gap-2">
            <Skeleton v-if="loading && !metricsData" :width="84" :height="28" />
            <span
              v-else
              class="max-w-full shrink-0 truncate text-base font-semibold tracking-tight tabular-nums text-gray-950 sm:text-xl dark:text-dark-50"
            >
              {{ formatRuntimeMetricValue(metricKey, summaryValue(metricKey)) }}
            </span>
            <UsageSparkline
              v-if="metricsData"
              class="h-6 w-10 min-w-0 sm:h-7 sm:w-16"
              :class="
                selectedMetric === metricKey
                  ? 'text-gray-900 dark:text-dark-100'
                  : 'text-gray-400 dark:text-dark-500'
              "
              :values="metricSeries(metricKey)"
              :low-samples="alignedPoints.map((point) => isLowSample(point, metricKey))"
              :span-gaps="false"
            />
          </div>
        </button>
      </div>

      <!-- Main chart surface with legend, loading skeleton, empty state, and error recovery. -->
      <div class="rounded-surface border border-gray-200 bg-surface p-4 dark:border-dark-600">
        <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div class="flex items-baseline gap-2">
            <h4 class="text-sm font-semibold text-gray-900 dark:text-dark-50">
              {{ t(`marketplace.runtimeMetrics.metrics.${selectedMetric}`) }}
            </h4>
            <span class="text-xs text-gray-500 dark:text-dark-400">
              {{
                activeRange.granularity === 'hour'
                  ? t('marketplace.runtimeMetrics.byHour')
                  : t('marketplace.runtimeMetrics.byDay')
              }}
            </span>
          </div>

          <div
            v-if="hasSelectedMetricData"
            class="flex flex-wrap items-center gap-3 text-xs text-gray-500 dark:text-dark-400"
          >
            <span class="inline-flex items-center gap-1.5">
              <span class="h-0.5 w-3 rounded-full bg-primary-500"></span>
              {{ t('marketplace.runtimeMetrics.trendLegend') }}
            </span>
            <span
              v-if="hasLowSamples"
              class="inline-flex items-center gap-1.5"
              data-testid="runtime-metrics-low-sample-legend"
            >
              <svg
                width="20"
                height="10"
                viewBox="0 0 20 10"
                fill="none"
                stroke="currentColor"
                stroke-width="1.5"
                class="text-primary-600 dark:text-primary-500"
                aria-hidden="true"
              >
                <path d="M0 5h7M13 5h7" stroke-dasharray="3 2" opacity="0.55" />
                <circle cx="10" cy="5" r="3" />
              </svg>
              {{ t('marketplace.runtimeMetrics.lowSampleLegend') }}
            </span>
            <span class="inline-flex items-center gap-1.5">
              <span
                class="w-3 border-t-2 border-dashed border-gray-400 dark:border-dark-400"
              ></span>
              {{ t('marketplace.runtimeMetrics.averageLegend') }}
              <span
                v-if="selectedAverage !== null"
                class="font-medium tabular-nums text-gray-700 dark:text-dark-200"
              >
                {{ formatRuntimeMetricValue(selectedMetric, selectedAverage) }}
              </span>
            </span>
          </div>
        </div>

        <ChartSkeleton v-if="loading && !metricsData" variant="plot" height="16rem" />

        <div
          v-else-if="errorMessage"
          data-testid="runtime-metrics-error"
          class="flex h-64 flex-col items-center justify-center gap-3 text-center"
        >
          <p class="text-sm text-red-600 dark:text-red-400">{{ errorMessage }}</p>
          <button type="button" class="btn btn-secondary btn-sm" @click="loadMetrics(true)">
            {{ t('common.refresh') }}
          </button>
        </div>

        <div
          v-else-if="!hasSelectedMetricData"
          data-testid="runtime-metrics-empty"
          class="flex h-64 flex-col items-center justify-center gap-2 text-center text-sm text-gray-500 dark:text-dark-400"
        >
          <Icon name="chart" size="lg" class="text-gray-300 dark:text-dark-600" />
          <span>{{ t('marketplace.runtimeMetrics.noData') }}</span>
          <div v-if="preset !== '30d'" class="mt-2 flex items-center gap-2">
            <button
              v-if="preset === '24h'"
              type="button"
              class="btn btn-secondary btn-sm"
              @click="selectPreset('7d')"
            >
              {{ t('marketplace.runtimeMetrics.expandTo7d') }}
            </button>
            <button type="button" class="btn btn-secondary btn-sm" @click="selectPreset('30d')">
              {{ t('marketplace.runtimeMetrics.expandTo30d') }}
            </button>
          </div>
        </div>

        <ModelRuntimeMetricsChart
          v-else
          :metric="selectedMetric"
          :enabled-metrics="enabledMetrics"
          :points="alignedPoints"
          :average="selectedAverage"
          :granularity="activeRange.granularity"
        />
      </div>

      <!-- Subtle low-sample caveat alerts users when few observations exist without exposing volume. -->
      <p
        v-if="
          selectedAverage !== null &&
          (isLowSample(metricsData?.summary, selectedMetric) || metricsData?.low_sample)
        "
        data-testid="runtime-metrics-low-sample"
        class="text-xs text-amber-600 dark:text-amber-400"
      >
        {{ t('marketplace.runtimeMetrics.lowSampleHint') }}
      </p>
    </div>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ChartSkeleton from '@/components/common/ChartSkeleton.vue'
import DateRangePicker from '@/components/common/DateRangePicker.vue'
import ModelIcon from '@/components/common/ModelIcon.vue'
import ModelIdLabel from '@/components/common/ModelIdLabel.vue'
import ProviderIcon from '@/components/common/ProviderIcon.vue'
import Skeleton from '@/components/common/Skeleton.vue'
import Icon from '@/components/icons/Icon.vue'
import UsageSparkline from '@/components/user/dashboard/UsageSparkline.vue'
import { groupBrandSource } from '@/utils/marketplaceCatalog'
import { vSegmented } from '@/directives/segmented'
import { getAvailableMarketplaceModelMetrics, getMarketplaceModelMetrics } from '@/api/marketplace'
import { useAuthStore } from '@/stores/auth'
import type {
  MarketplaceGroup,
  MarketplaceModel,
  MarketplaceModelRuntimeMetrics,
  MarketplaceModelRuntimeMetricsPoint,
  MarketplaceRuntimeMetricKey,
} from '@/api/marketplace.types'
import { enumerateMetricBucketKeys } from '@/utils/dateRange'
import { getBrowserTimezone } from '@/utils/timezone'
import ModelRuntimeMetricsChart from './ModelRuntimeMetricsChart.vue'
import {
  alignMetricBuckets,
  clearRuntimeMetricsCache,
  formatLocalQueryTime,
  formatRuntimeMetricValue,
  getCachedRuntimeMetrics,
  isLowSample,
  metricValue,
  resolveCustomMetricsRange,
  resolvePresetMetricsRange,
  setCachedRuntimeMetrics,
  type RuntimeMetricsPreset,
  type RuntimeMetricsRange,
} from './modelRuntimeMetrics'

// ModelRuntimeMetricsDialog.vue loads and displays on-demand performance curves
// for one marketplace model inside a visible group. Opening the dialog triggers
// a single request (reusing a 60-second client cache when unchanged), and
// switching groups, changing ranges, or closing cancels any in-flight request
// through AbortController so late responses never overwrite newer selections.

// RuntimeMetricsGroupChoice represents one visible group option when the same
// model appears in multiple groups with enabled runtime metrics.
export interface RuntimeMetricsGroupChoice {
  group: MarketplaceGroup // Visible group offering this model.
  model: MarketplaceModel // Group's model entry.
}

const props = defineProps<{
  show: boolean // Dialog visibility flag.
  isAuthenticated: boolean // Selects personal vs public metrics endpoint.
  group: MarketplaceGroup | null // Initially selected group.
  model: MarketplaceModel | null // Selected model card.
  siblingGroups: readonly RuntimeMetricsGroupChoice[] // Visible groups sharing this model ID.
}>()

const emit = defineEmits<{
  close: [] // Request closing the dialog.
  selectGroup: [groupId: number] // Switch active group for the same model.
}>()

const { t } = useI18n()
const authStore = useAuthStore()

// Preset, range, selection, and request state remain local to this mounted
// dialog; activeController aborts superseded requests across switches and close.
const preset = ref<RuntimeMetricsPreset>('24h')
const activeRange = ref<RuntimeMetricsRange>(resolvePresetMetricsRange('24h'))
const selectedMetric = ref<MarketplaceRuntimeMetricKey>('ttft')
const loading = ref(false)
const errorMessage = ref('')
const rangeWarning = ref('')
const metricsData = ref<MarketplaceModelRuntimeMetrics | null>(null)

let activeController: AbortController | null = null
let requestToken = 0

const activeGroupId = computed(() => props.group?.id ?? 0)

const presetButtons = computed<
  Array<{ key: Exclude<RuntimeMetricsPreset, 'custom'>; label: string }>
>(() => [
  { key: '24h', label: t('marketplace.runtimeMetrics.preset24h') },
  { key: '7d', label: t('marketplace.runtimeMetrics.preset7d') },
  { key: '30d', label: t('marketplace.runtimeMetrics.preset30d') },
])

// enabledMetrics prefers the authoritative list returned by the metrics endpoint
// and falls back to the group's catalog declaration before the first load completes.
const enabledMetrics = computed<readonly MarketplaceRuntimeMetricKey[]>(() => {
  if (metricsData.value?.enabled_metrics?.length) {
    return metricsData.value.enabled_metrics
  }
  return props.group?.runtime_metrics ?? []
})

// summaryGridClass adapts column count to 1-4 enabled metrics so cards fill the
// dialog width evenly without empty trailing grid tracks.
const summaryGridClass = computed(() => {
  const count = enabledMetrics.value.length
  if (count <= 1) return 'grid-cols-1'
  if (count === 2) return 'grid-cols-1 sm:grid-cols-2'
  if (count === 3) return 'grid-cols-1 sm:grid-cols-3'
  return 'grid-cols-2 lg:grid-cols-4'
})

// alignedPoints pads idle intervals with null observations so the horizontal
// time axis stays continuous across the selected window.
const alignedPoints = computed<MarketplaceModelRuntimeMetricsPoint[]>(() => {
  const keys = enumerateMetricBucketKeys(activeRange.value)
  return alignMetricBuckets(metricsData.value?.points ?? [], keys)
})

const selectedAverage = computed(() =>
  metricValue(metricsData.value?.summary, selectedMetric.value),
)

const hasSelectedMetricData = computed(() =>
  alignedPoints.value.some((point) => metricValue(point, selectedMetric.value) !== null),
)

// Only explain the dashed line when the active metric has a flagged observation.
const hasLowSamples = computed(() =>
  alignedPoints.value.some((point) => isLowSample(point, selectedMetric.value)),
)

// summaryValue returns one metric's weighted period average or null.
function summaryValue(metricKey: MarketplaceRuntimeMetricKey): number | null {
  return metricValue(metricsData.value?.summary, metricKey)
}

// metricSeries returns bucket values for one summary card sparkline.
function metricSeries(metricKey: MarketplaceRuntimeMetricKey): Array<number | null> {
  return alignedPoints.value.map((point) => metricValue(point, metricKey))
}

// reconcileSelectedMetric keeps selectedMetric inside enabledMetrics and picks
// the first enabled metric that has observed data when the current choice is absent.
function reconcileSelectedMetric(data: MarketplaceModelRuntimeMetrics | null): void {
  const allowed = enabledMetrics.value
  if (allowed.length === 0) return
  const currentAllowed = allowed.includes(selectedMetric.value)
  if (currentAllowed && (!data || metricValue(data.summary, selectedMetric.value) !== null)) {
    return
  }
  if (data) {
    const firstWithData = allowed.find((key) => metricValue(data.summary, key) !== null)
    if (firstWithData) {
      selectedMetric.value = firstWithData
      return
    }
  }
  if (!currentAllowed) {
    selectedMetric.value = allowed[0]
  }
}

// abortActiveRequest cancels any in-flight HTTP fetch when superseded or closed.
function abortActiveRequest(): void {
  if (activeController) {
    activeController.abort()
    activeController = null
  }
}

// loadMetrics fetches runtime metrics for the active group, model, and range,
// reusing the 60-second client cache unless forceRefresh is true.
async function loadMetrics(forceRefresh = false): Promise<void> {
  if (!props.show || !props.group || !props.model) return
  if ((props.group.runtime_metrics?.length ?? 0) === 0) return

  abortActiveRequest()
  const token = ++requestToken
  const tz = getBrowserTimezone()
  const range = activeRange.value
  const params = {
    model: props.model.id,
    start_time: formatLocalQueryTime(range.startAt),
    end_time: formatLocalQueryTime(range.endAt),
    granularity: range.granularity,
    timezone: tz,
  }
  const userId = authStore.user?.id
  const canUseCache = !props.isAuthenticated || userId != null
  const cacheScope = props.isAuthenticated ? `auth:${userId}` : 'pub'
  const cacheKey = `${cacheScope}:${props.group.id}:${params.model}:${params.start_time}:${params.end_time}:${params.granularity}:${tz}`

  errorMessage.value = ''
  if (!forceRefresh && canUseCache) {
    const cached = getCachedRuntimeMetrics(cacheKey)
    if (cached) {
      metricsData.value = cached
      reconcileSelectedMetric(cached)
      loading.value = false
      return
    }
  }

  const controller = new AbortController()
  activeController = controller
  loading.value = true
  try {
    const data = props.isAuthenticated
      ? await getAvailableMarketplaceModelMetrics(props.group.id, params, controller.signal)
      : await getMarketplaceModelMetrics(props.group.id, params, controller.signal)
    if (token !== requestToken) return
    if (canUseCache) {
      setCachedRuntimeMetrics(cacheKey, data)
    }
    metricsData.value = data
    reconcileSelectedMetric(data)
  } catch (err: unknown) {
    if (token !== requestToken || controller.signal.aborted) return
    // A failed refresh invalidates only this view. Never restore its previous
    // hints or measurements when retrying or reopening the dialog.
    metricsData.value = null
    clearRuntimeMetricsCache(cacheKey)
    const message = err instanceof Error ? err.message : ''
    errorMessage.value = message || t('marketplace.runtimeMetrics.loadFailed')
  } finally {
    if (token === requestToken) {
      loading.value = false
      if (activeController === controller) {
        activeController = null
      }
    }
  }
}

// selectPreset switches to a shortcut window and reloads metrics.
function selectPreset(next: Exclude<RuntimeMetricsPreset, 'custom'>): void {
  rangeWarning.value = ''
  preset.value = next
  activeRange.value = resolvePresetMetricsRange(next)
  metricsData.value = null
  void loadMetrics()
}

// handleCustomRange validates DateRangePicker selection against the 90-day cap
// and reloads metrics on valid changes.
function handleCustomRange(payload: { startDate: string; endDate: string }): void {
  const resolved = resolveCustomMetricsRange(payload.startDate, payload.endDate)
  if (resolved === 'too_long') {
    rangeWarning.value = t('marketplace.runtimeMetrics.rangeTooLong')
    return
  }
  if (!resolved) return
  rangeWarning.value = ''
  preset.value = 'custom'
  activeRange.value = resolved
  metricsData.value = null
  void loadMetrics()
}

// handleGroupChange asks the parent page to switch the dialog to another
// visible group offering the same model ID.
function handleGroupChange(nextId: number): void {
  if (Number.isFinite(nextId) && nextId > 0 && nextId !== activeGroupId.value) {
    emit('selectGroup', nextId)
  }
}

// Reload whenever the dialog opens or its target group/model changes, and abort
// pending work immediately on dismissal.
watch(
  () => [props.show, props.group?.id ?? 0, props.model?.id ?? '', props.isAuthenticated] as const,
  ([open, groupId, modelId], prev) => {
    if (!open) {
      abortActiveRequest()
      loading.value = false
      return
    }
    const targetChanged = !prev || !prev[0] || prev[1] !== groupId || prev[2] !== modelId
    if (targetChanged) {
      rangeWarning.value = ''
      metricsData.value = null
      if (!prev || !prev[0]) {
        preset.value = '24h'
        activeRange.value = resolvePresetMetricsRange('24h')
      }
      reconcileSelectedMetric(null)
    }
    void loadMetrics()
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  abortActiveRequest()
})
</script>
