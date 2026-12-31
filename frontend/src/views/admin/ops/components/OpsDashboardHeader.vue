<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import OpsMetricCard from './OpsMetricCard.vue'
import OpsOverviewGrid from './OpsOverviewGrid.vue'
import OpsTimeRangeDialog from './OpsTimeRangeDialog.vue'
import { vSegmented } from '@/directives/segmented'
import FilterDropdown from '@/components/common/FilterDropdown.vue'
import FilterField from '@/components/common/FilterField.vue'
import FilterOptions from '@/components/common/FilterOptions.vue'
import { platformIconClass } from '@/utils/platformColors'
import type { ProviderPlatform } from '@/api/admin/providers.types'
import PlatformIcon from '@/components/common/PlatformIcon.vue'
import ProviderIcon from '@/components/common/ProviderIcon.vue'
import HelpTooltip from '@/components/common/HelpTooltip.vue'
import OpsHealthSummary from './OpsHealthSummary.vue'
import OpsResources from './OpsResources.vue'
import Icon from '@/components/icons/Icon.vue'
import type { OpsDashboardOverview, OpsMetricThresholds } from '@/api/admin/ops.types'
import type { OpsRequestDetailsPreset } from './OpsRequestDetailsModal.vue'
import { useAdminSettingsStore } from '@/stores/adminSettings'
import { formatCompactNumber, formatNumber } from '@/utils/format'
import { buildOpsPlatformOptions } from '../platformOptions'
import { useOpsRealtimeTraffic } from '../composables/useOpsRealtimeTraffic'
import { opsMetricLevels } from '../utils/opsDiagnosis'

// OpsDashboardHeader.vue presents dashboard filters, traffic summaries, health
// diagnostics, and system resource measurements. Historical values come from the
// parent overview, while short-window traffic is queried separately using the
// selected platform and group. Custom-range timestamps are emitted before the
// custom mode so the parent can construct a complete request.

// RealtimeWindow names the short traffic windows supported by the summary
// endpoint.
type RealtimeWindow = '1min' | '5min' | '30min' | '1h'

// Props combines parent-owned dashboard filters, measurements, thresholds, and
// refresh presentation state.
interface Props {
  can?: (operation: string) => boolean // parent authorization for optional controls
  overview?: OpsDashboardOverview | null // nullable historical dashboard snapshot
  // platform filters by the recorded execution platform; an empty value leaves
  // all platforms eligible for display.
  platform: string
  // groupId selects a positive persisted group identifier; null leaves the
  // historical and realtime queries unfiltered by group.
  groupId: number | null
  timeRange: string // selected history range token
  loading: boolean // parent request in progress
  lastUpdated: Date | null // last core-refresh completion time
  // The readings and diagnosis share fallback levels for missing thresholds.
  thresholds?: OpsMetricThresholds | null // metric badge thresholds
  autoRefreshEnabled?: boolean // automatic dashboard refresh flag
  autoRefreshCountdown?: number // seconds until scheduled refresh
  fullscreen?: boolean // expanded dashboard layout flag
  // customStartTime supplies the explicit interval start when custom mode has
  // both bounds; otherwise consumers use the one-hour range.
  customStartTime?: string | null
  // customEndTime supplies the explicit interval end when custom mode has both
  // bounds; otherwise consumers use the one-hour range.
  customEndTime?: string | null
  // groups supplies selectable group identities and labels; the view reads these
  // records and emits selections to their owner.
  groups?: Array<{
    id: number // persisted group identifier
    name: string // group selector display name
    display_brand?: string // group badge brand, drawn as the filter icon
  }>
}

// Emits requests filter updates, dashboard actions, and metric drilldowns from
// the parent.
interface Emits {
  // update:platform publishes the execution-platform filter; an empty value
  // clears filtering.
  (e: 'update:platform', value: string): void
  // update:group publishes a positive group identifier or null to clear
  // filtering.
  (e: 'update:group', value: number | null): void
  // update:timeRange publishes the selected historical window to its dashboard
  // owner.
  (e: 'update:timeRange', value: string): void
  // update:customTimeRange publishes both ISO timestamp bounds before custom
  // mode is selected.
  (e: 'update:customTimeRange', startTime: string, endTime: string): void
  // refresh requests another dashboard load using the current parent-owned
  // filters.
  (e: 'refresh'): void
  // openRequestDetails requests a request-list drilldown with optional selection
  // and ordering defaults.
  (e: 'openRequestDetails', preset?: OpsRequestDetailsPreset): void
  // openErrorDetails selects the request or upstream error list for inspection.
  (e: 'openErrorDetails', kind: 'request' | 'upstream'): void
  // openSettings requests the dashboard settings editor from the owning page.
  (e: 'openSettings'): void
  // openAlertRules requests the persisted alert-rule editor from the owning
  // page.
  (e: 'openAlertRules'): void
  // enterFullscreen requests the expanded dashboard presentation through its
  // route owner.
  (e: 'enterFullscreen'): void
  // exitFullscreen requests the standard dashboard presentation through its
  // route owner.
  (e: 'exitFullscreen'): void
}

// Component bindings expose parent filter ownership and application monitoring
// flags alongside translated dashboard labels.
const props = defineProps<Props>()
const emit = defineEmits<Emits>()

const { t } = useI18n()
const adminSettingsStore = useAdminSettingsStore()
const fullscreenLabel = computed(() =>
  props.fullscreen ? t('admin.ops.fullscreen.exit') : t('admin.ops.fullscreen.enter'),
)

// Five one-minute buckets allow a meaningful current, peak and average
// comparison independent of the historical overview interval.
const realtimeWindow = ref<RealtimeWindow>('5min')

// Overview selectors keep absent parent data as null before deriving
// measurements and system-resource presentation for the header.
const overview = computed(() => props.overview ?? null)

// REALTIME_WINDOW_MINUTES assigns each traffic window its duration for
// comparison with the selected toolbar range.
const REALTIME_WINDOW_MINUTES: Record<RealtimeWindow, number> = {
  '1min': 1,
  '5min': 5,
  '30min': 30,
  '1h': 60,
}

// TOOLBAR_RANGE_MINUTES bounds available realtime choices; unknown toolbar modes
// use sixty minutes in availableRealtimeWindows.
const TOOLBAR_RANGE_MINUTES: Record<string, number> = {
  '5m': 5,
  '30m': 30,
  '1h': 60,
  '6h': 6 * 60,
  '24h': 24 * 60,
}

// availableRealtimeWindows removes traffic windows longer than the toolbar
// range, using one hour when that range has no duration mapping.
const availableRealtimeWindows = computed(() => {
  const toolbarMinutes = TOOLBAR_RANGE_MINUTES[props.timeRange] ?? 60
  return (['1min', '5min', '30min', '1h'] as const)
    .filter((value) => REALTIME_WINDOW_MINUTES[value] <= toolbarMinutes)
    .map((value) => {
      const label = value.replace('min', 'm')
      return { value, label, title: t('admin.ops.timeRange.' + label) }
    })
})

// Preserve the live window on historical range changes when it still fits.
watch(availableRealtimeWindows, (windows) => {
  if (!windows.some(({ value }) => value === realtimeWindow.value)) realtimeWindow.value = '5min'
})

// Dismiss the filter menu before opening the date picker dialog.
const filterMenu = ref<InstanceType<typeof FilterDropdown> | null>(null)
const showCustomTimeRangeDialog = ref(false)

// formatCustomTimeRangeLabel renders both supplied timestamps in local month-day
// and hour-minute form. Callers provide parseable timestamps; the helper has no
// invalid-date guard before assembling the display label.
function formatCustomTimeRangeLabel(startTime: string, endTime: string): string {
  const start = new Date(startTime)
  const end = new Date(endTime)
  // formatDate renders one custom-range endpoint using the browser local
  // calendar.
  const formatDate = (d: Date) => {
    const month = String(d.getMonth() + 1).padStart(2, '0')
    const day = String(d.getDate()).padStart(2, '0')
    const hour = String(d.getHours()).padStart(2, '0')
    const minute = String(d.getMinutes()).padStart(2, '0')
    return `${month}-${day} ${hour}:${minute}`
  }
  return `${formatDate(start)} ~ ${formatDate(end)}`
}

// Keep the menu compact. The toolbar displays the actual custom bounds.
const platformOptions = computed(() => buildOpsPlatformOptions(t('common.all')))

const timeRangeOptions = computed(() => [
  { value: '5m', label: t('admin.ops.timeRange.5m') },
  { value: '30m', label: t('admin.ops.timeRange.30m') },
  { value: '1h', label: t('admin.ops.timeRange.1h') },
  { value: '6h', label: t('admin.ops.timeRange.6h') },
  { value: '24h', label: t('admin.ops.timeRange.24h') },
  { value: 'custom', label: t('admin.ops.timeRange.custom') },
])

// Show the active dashboard scope even while the filter menu is closed.
const rangeLabel = computed(() => {
  if (props.timeRange === 'custom' && props.customStartTime && props.customEndTime) {
    return formatCustomTimeRangeLabel(props.customStartTime, props.customEndTime)
  }
  return (
    timeRangeOptions.value.find((option) => option.value === props.timeRange)?.label ??
    t('admin.ops.timeRange.1h')
  )
})
const scopeLabel = computed(() =>
  [
    props.platform &&
      (platformOptions.value.find((option) => option.value === props.platform)?.label ??
        props.platform),
    props.groupId &&
      (props.groups?.find((group) => group.id === props.groupId)?.name ?? '#' + props.groupId),
  ]
    .filter(Boolean)
    .join(' · '),
)

// groupOptions prepends the unfiltered choice to the supplied groups and keeps each
// group's display brand for its filter-row icon.
const groupOptions = computed(() => [
  { value: null, label: t('common.all') },
  ...(props.groups ?? []).map((g) => ({ value: g.id, label: g.name, brand: g.display_brand })),
])

// activeFilterCount counts platform, group, and nondefault range selections for
// the filter dropdown indicator in the toolbar.
const activeFilterCount = computed(
  () =>
    [props.platform, props.groupId, props.timeRange !== '1h' ? props.timeRange : ''].filter(Boolean)
      .length,
)

// resetOpsFilters clears platform and group filters and selects the one-hour
// range.
function resetOpsFilters() {
  emit('update:platform', '')
  emit('update:group', null)
  emit('update:timeRange', '1h')
}

// handlePlatformChange converts the selector value into the parent platform
// filter. Falsy values emit an empty string to clear selection, while other
// values are stringified before the parent receives them.
function handlePlatformChange(val: string | number | boolean | null) {
  emit('update:platform', String(val || ''))
}

// handleGroupChange emits a positive group identifier or null to clear
// filtering. Boolean, empty, nonfinite, and nonpositive values clear the filter,
// while string input is parsed as an integer.
function handleGroupChange(val: string | number | boolean | null) {
  if (val === null || val === '' || typeof val === 'boolean') {
    emit('update:group', null)
    return
  }
  const id = typeof val === 'number' ? val : Number.parseInt(String(val), 10)
  emit('update:group', Number.isFinite(id) && id > 0 ? id : null)
}

// A custom selection stays local until both timestamps are confirmed.
function handleTimeRangeChange(value: string | number | boolean | null) {
  if (value === 'custom') {
    filterMenu.value?.close()
    showCustomTimeRangeDialog.value = true
    return
  }
  emit('update:timeRange', String(value || '1h'))
}

// Publish the pair before enabling custom mode so all panels see the same bounds.
function applyCustomRange(start: string, end: string) {
  emit('update:customTimeRange', start, end)
  emit('update:timeRange', 'custom')
  showCustomTimeRangeDialog.value = false
}

// openDetails forwards an optional request drilldown preset to the dashboard.
function openDetails(preset?: OpsRequestDetailsPreset) {
  emit('openRequestDetails', preset)
}

// openErrorDetails forwards the chosen request or upstream error-list category.
function openErrorDetails(kind: 'request' | 'upstream') {
  emit('openErrorDetails', kind)
}

// Keep normal results neutral so that a threshold breach stands out.
const metricTones = computed(() => {
  if (!overview.value) return null
  const levels = opsMetricLevels(overview.value, props.thresholds)
  const colors = {
    normal: 'text-ink',
    warning: 'text-amber-600 dark:text-amber-400',
    critical: 'text-red-600 dark:text-red-400',
  }
  return {
    sla: colors[levels.sla],
    request: colors[levels.request],
    upstream: colors[levels.upstream],
    ttft: colors[levels.ttft],
  }
})

// Historical totals format missing counts as zero, independently of the
// separately queried short-window realtime traffic statistics.
const totalRequestsLabel = computed(() => formatNumber(overview.value?.request_count_total ?? 0))
const totalTokensLabel = computed(() => formatNumber(overview.value?.token_consumed ?? 0))

const { realtimeTrafficSummary, loadRealtimeTrafficSummary, applyDisabledMonitoringState } =
  useOpsRealtimeTraffic({
    window: realtimeWindow,
    getPlatform: () => props.platform,
    getGroupId: () => props.groupId,
    isMonitoringEnabled: () =>
      props.can?.('ops.realtime_traffic.list') !== false &&
      adminSettingsStore.opsRealtimeMonitoringEnabled,
    onServerDisabled: () => adminSettingsStore.setOpsRealtimeMonitoringEnabledLocal(false),
  })

watch(
  () => [realtimeWindow.value, props.platform, props.groupId, props.timeRange] as const,
  () => {
    loadRealtimeTrafficSummary()
  },
  { immediate: true },
)

watch(
  () => adminSettingsStore.opsRealtimeMonitoringEnabled,
  (enabled) => {
    if (!enabled) {
      applyDisabledMonitoringState()
    } else {
      loadRealtimeTrafficSummary()
    }
  },
)

// Realtime traffic refresh follows the parent (OpsDashboard) refresh cadence.
watch(
  () => [props.autoRefreshEnabled, props.autoRefreshCountdown, props.loading] as const,
  ([enabled, countdown, loading]) => {
    if (!enabled) return
    if (loading) return
    // Treat countdown reset (or reaching 0) as a refresh boundary.
    if (countdown === 0) {
      loadRealtimeTrafficSummary()
    }
  },
)

// A missing sample remains distinct from a measured zero in every column.
function rateLabel(value: number | null | undefined) {
  if (typeof value !== 'number' || !Number.isFinite(value)) return '-'
  return value >= 10000 ? formatCompactNumber(value) : value.toFixed(1)
}

const qpsAvgLabel = computed(() => rateLabel(overview.value?.qps?.avg))
const tpsAvgLabel = computed(() => rateLabel(overview.value?.tps?.avg))

// SLA and error ratios are converted to percentages for display; SLA also
// requires a positive count of eligible requests.
const slaPercent = computed(() => {
  const v = overview.value?.sla
  if (typeof v !== 'number') return null
  if ((overview.value?.request_count_sla ?? 0) <= 0) return null
  return v * 100
})

const errorRatePercent = computed(() => {
  const v = overview.value?.error_rate
  if (typeof v !== 'number') return null
  return v * 100
})

const upstreamErrorRatePercent = computed(() => {
  const v = overview.value?.upstream_error_rate
  if (typeof v !== 'number') return null
  return v * 100
})

// The two latency rows share their scale and reading order, but only TTFT
// uses the first-token alert threshold.
const latencyRows = computed(() => [
  {
    key: 'duration',
    title: t('admin.ops.latencyDuration'),
    detailTitle: t('admin.ops.latencyDuration'),
    hint: t('admin.ops.tooltips.latency'),
    values: overview.value?.duration,
  },
  {
    key: 'ttft',
    title: 'TTFT',
    detailTitle: t('admin.ops.ttftLabel'),
    hint: t('admin.ops.tooltips.ttft'),
    values: overview.value?.ttft,
  },
])
const latencyStats = computed(
  () =>
    [
      { key: 'p99_ms', label: 'P99' },
      { key: 'p95_ms', label: 'P95' },
      { key: 'p90_ms', label: 'P90' },
      { key: 'p50_ms', label: 'P50' },
      { key: 'avg_ms', label: t('admin.ops.avg') },
      { key: 'max_ms', label: t('admin.ops.max') },
    ] as const,
)

// Refresh the independent live window alongside the historical snapshot.
function handleToolbarRefresh() {
  loadRealtimeTrafficSummary()
  emit('refresh')
}
</script>

<template>
  <div
    :class="[
      'flex flex-col gap-4 rounded-surface bg-surface shadow-sm ring-1 ring-gray-900/5 dark:ring-dark-700',
      props.fullscreen ? 'p-4 md:p-8' : 'p-4 sm:p-6',
    ]"
  >
    <div
      class="flex flex-wrap items-center gap-2 border-b border-black/6 pb-4 dark:border-dark-700"
    >
      <h1 v-if="props.fullscreen" class="page-title">{{ t('admin.ops.title') }}</h1>
      <template v-else>
        <FilterDropdown ref="filterMenu" :active-count="activeFilterCount" @reset="resetOpsFilters">
          <FilterField :label="t('admin.ops.errorLog.platform')" icon="cloud">
            <FilterOptions
              :model-value="platform"
              :options="platformOptions"
              @update:model-value="handlePlatformChange"
            >
              <template #icon="{ value }">
                <PlatformIcon
                  :platform="value as ProviderPlatform"
                  size="md"
                  :class="platformIconClass(String(value))"
                />
              </template>
            </FilterOptions>
          </FilterField>
          <FilterField :label="t('admin.ops.errorLog.group')" icon="folder">
            <FilterOptions
              :model-value="groupId"
              :options="groupOptions"
              searchable
              @update:model-value="handleGroupChange"
            >
              <template #icon="{ option }">
                <ProviderIcon
                  v-if="option?.brand"
                  :brand="String(option.brand)"
                  size="16px"
                  hide-fallback
                />
              </template>
            </FilterOptions>
          </FilterField>
          <FilterField :label="t('admin.dashboard.timeRange')" icon="clock" empty-value="1h">
            <FilterOptions
              :model-value="timeRange"
              :options="timeRangeOptions"
              @update:model-value="handleTimeRangeChange"
            />
          </FilterField>
        </FilterDropdown>
        <button
          type="button"
          class="btn btn-secondary btn-icon"
          :class="{ 'btn-auto-refresh-active': props.autoRefreshEnabled }"
          :disabled="loading"
          :aria-label="t('common.refresh')"
          :title="t('common.refresh')"
          @click="handleToolbarRefresh"
        >
          <Icon
            name="refresh"
            size="sm"
            :animate-on-hover="false"
            :class="{ 'animate-spin': loading }"
          />
        </button>
      </template>
      <div
        class="order-last flex w-full min-w-0 flex-wrap items-center gap-2 text-sm text-ink-ui md:order-none md:w-auto"
      >
        <Icon name="clock" size="sm" />
        <button
          v-if="!props.fullscreen && timeRange === 'custom'"
          type="button"
          class="text-link"
          @click="handleTimeRangeChange('custom')"
          >{{ rangeLabel }}</button
        >
        <span v-else>{{ rangeLabel }}</span>
        <span v-if="lastUpdated" class="text-xs tabular-nums text-ink-secondary">{{
          t('admin.ops.updated', { time: lastUpdated.toLocaleTimeString() })
        }}</span>
        <span v-if="scopeLabel" class="min-w-0 break-all">· {{ scopeLabel }}</span>
        <span
          v-if="props.autoRefreshEnabled && props.autoRefreshCountdown !== undefined"
          class="text-xs tabular-nums text-ink-secondary"
        >
          {{
            t('admin.ops.settings.autoRefreshCountdown', { seconds: props.autoRefreshCountdown })
          }}
        </span>
      </div>
      <div class="ml-auto flex flex-wrap items-center gap-2">
        <template v-if="!props.fullscreen">
          <button
            type="button"
            class="btn btn-secondary max-sm:w-9 max-sm:p-0"
            :aria-label="t('admin.ops.alertRules.manage')"
            :title="t('admin.ops.alertRules.manage')"
            v-if="props.can?.('ops.alert_rules.list') !== false"
            @click="emit('openAlertRules')"
          >
            <Icon name="bell" size="sm" /><span class="hidden sm:inline">{{
              t('admin.ops.alertRules.manage')
            }}</span>
          </button>
          <button
            type="button"
            class="btn btn-secondary max-sm:w-9 max-sm:p-0"
            :aria-label="t('common.settings')"
            :title="t('common.settings')"
            v-if="props.can?.('ops.advanced_settings.update') !== false"
            @click="emit('openSettings')"
          >
            <Icon name="cog" size="sm" /><span class="hidden sm:inline">{{
              t('common.settings')
            }}</span>
          </button>
        </template>
        <button
          type="button"
          class="btn btn-secondary btn-icon"
          :aria-label="fullscreenLabel"
          :title="fullscreenLabel"
          @click="props.fullscreen ? emit('exitFullscreen') : emit('enterFullscreen')"
        >
          <Icon name="minimize" size="sm" />
        </button>
      </div>
    </div>

    <OpsOverviewGrid v-if="overview">
      <template #health>
        <OpsHealthSummary :overview="overview" :thresholds="thresholds" :fullscreen="fullscreen" />
      </template>
      <template #metrics>
        <OpsMetricCard
          :title="t('admin.ops.requests')"
          :hint="t('admin.ops.tooltips.totalRequests', { qps: qpsAvgLabel, tps: tpsAvgLabel })"
          :value="totalRequestsLabel"
          :fullscreen="fullscreen"
          @details="openDetails({ title: t('admin.ops.requestDetails.title') })"
        >
          <span
            >{{ t('admin.ops.tokens') }} <strong>{{ totalTokensLabel }}</strong></span
          >
        </OpsMetricCard>
        <OpsMetricCard
          :title="t('admin.ops.sla')"
          :hint="t('admin.ops.tooltips.sla')"
          :value="slaPercent == null ? '–' : slaPercent.toFixed(3) + '%'"
          :tone="metricTones?.sla"
          :fullscreen="fullscreen"
          @details="
            openDetails({
              title: t('admin.ops.requestDetails.title'),
              kind: 'error',
              sla_only: true,
            })
          "
        >
          <span v-if="thresholds?.sla_percent_min != null"
            >{{ t('admin.ops.target') }} <strong>{{ thresholds.sla_percent_min }}%</strong></span
          >
          <span
            >{{ t('admin.ops.slaSample') }}
            <strong>{{ formatNumber(overview.request_count_sla ?? 0) }}</strong></span
          >
        </OpsMetricCard>
        <OpsMetricCard
          :title="t('admin.ops.requestErrorRate')"
          :hint="t('admin.ops.tooltips.errors')"
          :value="errorRatePercent == null ? '–' : errorRatePercent.toFixed(2) + '%'"
          :tone="metricTones?.request"
          :fullscreen="fullscreen"
          @details="openErrorDetails('request')"
        >
          <span
            >{{ t('admin.ops.errorCount') }}
            <strong>{{ formatNumber(overview.error_count_sla ?? 0) }}</strong></span
          >
          <span
            >{{ t('admin.ops.businessLimited') }}
            <strong>{{ formatNumber(overview.business_limited_count ?? 0) }}</strong></span
          >
        </OpsMetricCard>
        <OpsMetricCard
          :title="t('admin.ops.upstreamErrorRate')"
          :hint="t('admin.ops.tooltips.upstreamErrors')"
          :value="
            upstreamErrorRatePercent == null ? '–' : upstreamErrorRatePercent.toFixed(2) + '%'
          "
          :tone="metricTones?.upstream"
          :fullscreen="fullscreen"
          @details="openErrorDetails('upstream')"
        >
          <span
            >{{ t('admin.ops.errorCount') }}
            <strong>{{
              formatNumber(overview.upstream_error_count_excl_429_529 ?? 0)
            }}</strong></span
          >
          <span
            >429/529
            <strong>{{
              formatNumber((overview.upstream_429_count ?? 0) + (overview.upstream_529_count ?? 0))
            }}</strong></span
          >
        </OpsMetricCard>
      </template>
      <template v-if="props.can?.('ops.realtime_traffic.list') !== false" #traffic>
        <div class="comparison-heading">
          <div class="flex items-center">
            <h3>{{ t('admin.ops.realtime.title') }}</h3>
            <HelpTooltip
              v-if="!fullscreen"
              trigger="both"
              :closable="false"
              :content="t('admin.ops.tooltips.qps')"
            />
          </div>
          <div
            v-if="adminSettingsStore.opsRealtimeMonitoringEnabled"
            v-segmented
            class="segmented"
            role="group"
            :aria-label="t('admin.ops.realtime.title')"
          >
            <button
              v-for="option in availableRealtimeWindows"
              :key="option.value"
              type="button"
              class="segmented-item flex-1 px-2 py-1 text-xs"
              :title="option.title"
              :aria-label="option.title"
              :class="{ 'segmented-item-active': realtimeWindow === option.value }"
              :aria-pressed="realtimeWindow === option.value"
              @click="realtimeWindow = option.value"
              >{{ option.label }}</button
            >
          </div>
        </div>
        <p
          v-if="!adminSettingsStore.opsRealtimeMonitoringEnabled"
          class="mt-2 text-sm text-ink-secondary"
        >
          {{ t('admin.ops.concurrency.disabledHint') }}
        </p>
        <table v-else class="comparison" :aria-label="t('admin.ops.realtime.title')">
          <thead>
            <tr>
              <th scope="col"
                ><span class="sr-only">{{ t('admin.ops.realtime.title') }}</span></th
              >
              <th scope="col">{{ t('admin.ops.current') }}</th>
              <th scope="col">{{ t('admin.ops.peak') }}</th>
              <th scope="col">{{ t('admin.ops.average') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="rate in ['qps', 'tps'] as const" :key="rate">
              <th scope="row">{{ rate.toUpperCase() }}</th>
              <td
                v-for="key in ['current', 'peak', 'avg'] as const"
                :key="key"
                :title="String(realtimeTrafficSummary?.[rate]?.[key] ?? '-')"
                :class="{ primary: key === 'current' }"
              >
                {{ rateLabel(realtimeTrafficSummary?.[rate]?.[key]) }}
              </td>
            </tr>
          </tbody>
        </table>
      </template>
      <template #latency>
        <div class="comparison-heading">
          <h3
            >{{ t('admin.ops.timing') }}
            <span class="text-xs font-normal text-ink-secondary">(ms)</span></h3
          >
        </div>
        <table class="comparison timing" :aria-label="t('admin.ops.timing') + ' (ms)'">
          <thead>
            <tr>
              <th scope="col"
                ><span class="sr-only">{{ t('admin.ops.timing') }}</span></th
              >
              <th v-for="stat in latencyStats" :key="stat.key" scope="col">{{ stat.label }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="row in latencyRows" :key="row.key">
              <th scope="row">
                <div class="inline-flex items-center">
                  <span v-if="fullscreen">{{ row.title }}</span>
                  <button
                    v-else
                    type="button"
                    class="inline-flex items-center gap-1 hover:text-ink"
                    :aria-label="t('admin.ops.metricDetails', { metric: row.title })"
                    @click="openDetails({ title: row.detailTitle, sort: 'duration_desc' })"
                    >{{ row.title }}<Icon name="chevronRight" size="xs" class="text-ink-secondary"
                  /></button>
                  <HelpTooltip
                    v-if="!fullscreen"
                    trigger="both"
                    :closable="false"
                    :content="row.hint"
                  />
                </div>
              </th>
              <td
                v-for="stat in latencyStats"
                :key="stat.key"
                :class="[
                  stat.key === 'p99_ms' && 'primary',
                  row.key === 'ttft' && stat.key === 'p99_ms' && metricTones?.ttft,
                ]"
              >
                {{ row.values?.[stat.key] ?? '–' }}
              </td>
            </tr>
          </tbody>
        </table>
      </template>
      <template #resources>
        <OpsResources
          :metrics="overview.system_metrics"
          :heartbeats="overview.job_heartbeats"
          :fullscreen="fullscreen"
        />
      </template>
    </OpsOverviewGrid>

    <OpsTimeRangeDialog
      v-if="showCustomTimeRangeDialog"
      :start="customStartTime"
      :end="customEndTime"
      @apply="applyCustomRange"
      @close="showCustomTimeRangeDialog = false"
    />
  </div>
</template>

<style scoped>
.comparison-heading {
  @apply mb-2 flex min-h-7 flex-wrap items-center justify-between gap-1 text-sm font-semibold text-ink;
}
.comparison {
  @apply w-full text-right text-sm text-ink-ui;
}
.comparison th {
  @apply font-medium;
}
.comparison thead th {
  @apply pb-1 text-xs text-ink-secondary;
}
.comparison tbody th {
  @apply text-left;
}
.comparison tbody tr {
  @apply h-7;
}
.comparison td {
  @apply whitespace-nowrap pl-1 font-medium;
}
.comparison .primary {
  @apply text-base font-bold;
}
.comparison:not(.timing) td {
  width: 27%;
}
@container (width < 16rem) {
  .comparison-heading .segmented {
    @apply flex-1;
  }
  .comparison td {
    @apply text-xs;
  }
}

@container (min-width: 29rem) {
  .timing td {
    width: 12.5%;
  }
}

/* Swap axes for narrow panels so a phone still compares both timings without
   scrolling sideways. The markup retains one set of row and column headers. */
@container (width < 29rem) {
  .timing {
    @apply grid grid-flow-col grid-rows-[repeat(7,auto)] items-center gap-y-1;
    grid-template-columns: auto 1fr 1fr;
  }
  .timing :is(thead, tbody, tr) {
    @apply contents;
  }
  .timing thead th {
    @apply pb-0 text-left;
  }
  .timing tbody th {
    @apply text-right;
  }
}
</style>
