<script setup lang="ts">
import EmptyState from '@/components/common/EmptyState.vue'
import Skeleton from '@/components/common/Skeleton.vue'
import TableSkeletonBody from '@/components/common/TableSkeletonBody.vue'

import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import FilterDropdown from '@/components/common/FilterDropdown.vue'
import FilterField from '@/components/common/FilterField.vue'
import FilterTextInput from '@/components/common/FilterTextInput.vue'
import SearchInput from '@/components/common/SearchInput.vue'
import RequestIdFilterField from '@/components/common/RequestIdFilterField.vue'
import Icon from '@/components/icons/Icon.vue'
import OpsTimeRangeDialog from './OpsTimeRangeDialog.vue'
import OpsRuntimeLogDialog from './OpsRuntimeLogDialog.vue'
import { historyOptions, logLevelOptions, type LogTimeRange } from '../utils/opsFilterOptions'
import { defaultLogFilters, logSelection, validLogId } from '../utils/opsSystemLogs'
import RequestIdLink from '@/components/common/RequestIdLink.vue'
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useMediaQuery } from '@vueuse/core'
import { TABLE_DESKTOP_MEDIA_QUERY } from '@/constants/layout'
import { useI18n } from 'vue-i18n'
import { opsAPI } from '@/api/admin/ops'
import type {
  OpsSystemLogCleanupRequest,
  OpsSystemLog,
  OpsSystemLogSinkHealth,
} from '@/api/admin/ops.types'
import Pagination from '@/components/common/Pagination.vue'
import FilterOptions from '@/components/common/FilterOptions.vue'
import { useAppStore } from '@/stores/app'
import { extractApiErrorMessage } from '@/utils/apiError'

// OpsSystemLogTable.vue lists indexed logs and ingestion health. Each successful
// list response owns its cleanup selection, including the exact time bounds.
// Edits and failed reads invalidate that selection until a new page succeeds.

// Application notifications and translation provide feedback for log reads,
// runtime configuration changes, and confirmed cleanup requests.
const appStore = useAppStore()
const { t } = useI18n()

// isDesktopViewport applies the common table breakpoint to choose desktop log
// rows or compact cards.
const isDesktopViewport = useMediaQuery(TABLE_DESKTOP_MEDIA_QUERY)

// props supplies an optional starting platform filter and the dashboard refresh
// token observed by the log table.
const props = withDefaults(
  defineProps<{
    // platformFilter supplies the execution-platform constraint; an empty or
    // omitted value leaves platform selection unrestricted.
    platformFilter?: string
    // refreshToken is a parent-owned change signal; observed changes request
    // another read rather than encoding a timestamp or interval.
    refreshToken?: number
  }>(),
  {
    platformFilter: '',
    refreshToken: 0,
  },
)

// Log page state records retrieval progress, visible records, total matches, and
// one-based pagination for the applied filters.
const loading = ref(false)
const logs = ref<OpsSystemLog[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = ref(20)

// health retains the last sink counters so periodic health failures do not erase
// the observed queue and write statistics.
const health = ref<OpsSystemLogSinkHealth>({
  queue_depth: 0,
  queue_capacity: 0,
  dropped_count: 0,
  write_failed_count: 0,
  written_count: 0,
  avg_write_delay_ms: 0,
})

const showRuntimeConfig = ref(false)
const showCustomRange = ref(false)
const filters = reactive(defaultLogFilters(props.platformFilter))
const filterMenu = ref<InstanceType<typeof FilterDropdown> | null>(null)
const requestField = ref<InstanceType<typeof RequestIdFilterField> | null>(null)
const levelOptions = computed(() => [
  { value: '', label: t('admin.ops.systemLogs.allLevels') },
  ...logLevelOptions(t),
])
const rangeOptions = computed(() => [
  ...historyOptions(t),
  { value: 'custom', label: t('admin.ops.timeRange.custom') },
])

// Keep the filter panel, active summary and confirmation in the same order.
const extraFields = computed(
  () =>
    [
      {
        key: 'component',
        label: t('admin.ops.systemLogs.component'),
        icon: 'layers',
        placeholder: t('admin.ops.systemLogs.componentHint'),
      },
      { key: 'host', label: t('admin.ops.systemLogs.host'), icon: 'server' },
      { key: 'platform', label: t('admin.ops.errorLog.platform'), icon: 'cloud' },
      { key: 'model', label: t('admin.ops.errorLog.model'), icon: 'cube' },
      { key: 'user_id', label: t('admin.ops.errorLog.userId'), icon: 'user', numeric: true },
      { key: 'api_key_id', label: t('admin.ops.systemLogs.keyId'), icon: 'key', numeric: true },
      {
        key: 'provider_id',
        label: t('admin.ops.errorLog.providerId'),
        icon: 'server',
        numeric: true,
      },
    ] as const,
)
const activeFields = computed(() => extraFields.value.filter((field) => filters[field.key].trim()))
const hasInvalidId = computed(() =>
  extraFields.value.some((field) => 'numeric' in field && !validLogId(filters[field.key])),
)

// A typed keyword stays visible outside the menu. Only panel fields contribute
// to the badge and the reset action.
const activeFilterCount = computed(
  () =>
    activeFields.value.length +
    [filters.request_id, filters.level, !filters.request_id && filters.range !== '1h'].filter(
      Boolean,
    ).length,
)
const rangeLabel = computed(() => {
  if (filters.request_id) return t('admin.ops.systemLogs.allTime')
  if (filters.range === 'custom')
    return selectionRange({ start_time: filters.start, end_time: filters.end })
  return rangeOptions.value.find((option) => option.value === filters.range)?.label
})
const hasCleanupFilter = computed(() =>
  Boolean(
    filters.q.trim() ||
    filters.request_id ||
    filters.level ||
    filters.range === 'custom' ||
    activeFields.value.length,
  ),
)

// A completed selection stays independent of drafts edited during a reload.
let generation = 0
const listedSelection = ref<OpsSystemLogCleanupRequest | null>(null)
const cleanup = ref<{ selection: OpsSystemLogCleanupRequest; count: number } | null>(null)
const cleaning = ref(false)

// Invalidating synchronously also covers the interval before a debounced search.
watch(
  filters,
  () => {
    generation++
    loading.value = false
    listedSelection.value = null
  },
  { flush: 'sync' },
)

// levelBadgeClass maps log severity names to display palettes after lowercasing.
// Error and fatal share red, warning aliases share amber, and unrecognized
// levels use the informational blue palette.
const levelBadgeClass = (level: string) => {
  const v = String(level || '').toLowerCase()
  if (v === 'error' || v === 'fatal')
    return 'bg-red-100 text-red-700 dark:bg-red-900/30 dark:text-red-300'
  if (v === 'warn' || v === 'warning')
    return 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-300'
  if (v === 'debug') return 'bg-surface-subtle text-gray-700 dark:text-dark-300'
  return 'bg-blue-100 text-blue-700 dark:bg-blue-900/30 dark:text-blue-300'
}

// formatTime renders valid log timestamps in the browser locale. Empty values
// return a dash, while invalid dates retain their source text so malformed
// recorded values remain inspectable.
const formatTime = (value: string) => {
  if (!value) return '-'
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return value
  return d.toLocaleString()
}

// getExtraString reads a scalar field from structured log extras. Strings are
// trimmed, numbers and booleans become text, and missing or structured values
// are omitted from compact detail output.
const getExtraString = (extra: Record<string, any> | undefined, key: string) => {
  if (!extra) return ''
  const v = extra[key]
  if (v == null) return ''
  if (typeof v === 'string') return v.trim()
  if (typeof v === 'number' || typeof v === 'boolean') return String(v)
  return ''
}

// formatSystemLogDetail combines the message, access fields, correlation IDs,
// and error extras for a compact log row. Missing values are omitted, and the
// client request ID is repeated here only when the primary request link uses
// request_id.
//
// The assembled text keeps labeled identifiers so users can distinguish caller,
// key, and provider records during inspection. Space-separated groups let the
// wrapping row use available width, and the errors field remains separate from
// the err or error fallback.
const formatSystemLogDetail = (row: OpsSystemLog) => {
  const parts: string[] = []
  const msg = String(row.message || '').trim()
  if (row.component) parts.push(`[${row.component}]`)
  if (msg) parts.push(msg)

  const extra = row.extra || {}
  const statusCode = getExtraString(extra, 'status_code')
  const latencyMs = getExtraString(extra, 'latency_ms')
  const method = getExtraString(extra, 'method')
  const path = getExtraString(extra, 'path')
  const clientIP = getExtraString(extra, 'client_ip')
  const protocol = getExtraString(extra, 'protocol')

  const accessParts: string[] = []
  if (statusCode) accessParts.push(`status=${statusCode}`)
  if (latencyMs) accessParts.push(`latency_ms=${latencyMs}`)
  if (method) accessParts.push(`method=${method}`)
  if (path) accessParts.push(`path=${path}`)
  if (clientIP) accessParts.push(`ip=${clientIP}`)
  if (protocol) accessParts.push(`proto=${protocol}`)
  if (accessParts.length > 0) parts.push(accessParts.join(' '))

  // The link uses request_id before client_request_id; include the client alias
  // here when both exist so neither correlation identity disappears.
  const corrParts: string[] = []
  if (row.request_id && row.client_request_id) corrParts.push(`client_req=${row.client_request_id}`)
  if (row.user_id != null) corrParts.push(`user=${row.user_id}`)
  if (row.api_key_id != null) corrParts.push(`key=${row.api_key_id}`)
  if (row.provider_id != null) corrParts.push(`provider=${row.provider_id}`)
  if (row.platform) corrParts.push(`platform=${row.platform}`)
  if (row.model) corrParts.push(`model=${row.model}`)
  if (corrParts.length > 0) parts.push(corrParts.join(' '))

  const errors = getExtraString(extra, 'errors')
  if (errors) parts.push(`errors=${errors}`)
  const err = getExtraString(extra, 'err') || getExtraString(extra, 'error')
  if (err) parts.push(`error=${err}`)

  // Space-separated detail groups let the row wrap naturally.
  return parts.join('  ')
}

// A late response must never re-enable cleanup or restore a previous filter's rows.
async function fetchLogs() {
  const selection = logSelection(filters)
  if (!selection) return
  const current = ++generation
  loading.value = true
  listedSelection.value = null
  try {
    const result = await opsAPI.listSystemLogs({
      ...selection,
      page: page.value,
      page_size: pageSize.value,
    })
    if (current !== generation) return
    logs.value = result.items
    total.value = result.total
    listedSelection.value = selection
  } catch (err: any) {
    if (current !== generation) return
    console.error('[OpsSystemLogTable] Failed to fetch logs', err)
    appStore.showError(err?.response?.data?.detail || t('admin.ops.systemLogs.loadFailed'))
  } finally {
    if (current === generation) loading.value = false
  }
}

// fetchHealth refreshes the sink queue and persistence counters when available.
// Errors are suppressed so log querying remains usable and the previous health
// snapshot stays visible during a failed refresh.
const fetchHealth = async () => {
  try {
    health.value = await opsAPI.getSystemLogSinkHealth()
  } catch {
    // Retain the last health counters when this optional read fails so the log
    // list can continue its independent query flow.
  }
}

// Descriptions use the captured payload, independently of live filter edits.
const cleanupDetails = computed(() => {
  const selection = cleanup.value?.selection
  if (!selection) return []
  return [
    { label: t('admin.ops.systemLogs.keyword'), value: selection.q },
    { label: t('requests.id'), value: selection.request_id },
    { label: t('admin.ops.systemLogs.level'), value: selection.level },
    ...extraFields.value.map((field) => ({ label: field.label, value: selection[field.key] })),
  ].filter((item) => item.value)
})

// Blur commits panel edits unless Enter already started a read.
function applyPending() {
  if (!listedSelection.value && !loading.value) applyFilters()
}

// The confirmation describes the last completed query across all pages. As
// before, a preset alone is insufficient to request deletion.
function confirmCleanup() {
  if (!listedSelection.value || cleaning.value || requestField.value?.hasPendingEdit) return
  if (!hasCleanupFilter.value) return
  // An ID broadens listing only. A custom deletion bound remains in force.
  const selection = { ...listedSelection.value }
  if (selection.request_id && filters.range === 'custom') {
    selection.start_time = filters.start
    selection.end_time = filters.end
  }
  cleanup.value = { selection, count: total.value }
}

// Bind confirmation to the captured selection even if the dashboard refreshes.
async function cleanupCurrentFilter() {
  if (!cleanup.value || cleaning.value) return
  cleaning.value = true
  try {
    const result = await opsAPI.cleanupSystemLogs(cleanup.value.selection)
    appStore.showSuccess(t('admin.ops.systemLogs.cleanupDone', { count: result.deleted }))
    page.value = 1
    await Promise.all([fetchLogs(), fetchHealth()])
  } catch (err: any) {
    console.error('[OpsSystemLogTable] Failed to cleanup logs', err)
    appStore.showError(
      extractApiErrorMessage(err, t('admin.ops.systemLogs.cleanupFailed'), {
        OPS_SYSTEM_LOG_CLEANUP_FILTER_REQUIRED: t('admin.ops.systemLogs.cleanupFilterRequired'),
      }),
    )
  } finally {
    cleaning.value = false
    cleanup.value = null
  }
}

// The same interval description is shown above the list and at confirmation.
function selectionRange(selection: OpsSystemLogCleanupRequest) {
  if (!selection.start_time && selection.request_id) return t('requests.allTimeRange')
  return [selection.start_time, selection.end_time]
    .map((value) => formatTime(value || ''))
    .join(' – ')
}

// Clear all panel fields, including a platform initially set by the dashboard.
function resetFilters() {
  Object.assign(filters, { ...defaultLogFilters(''), q: filters.q })
  applyFilters()
}

// Close the panel before showing the shared time editor above the table.
function editRange() {
  filterMenu.value?.close()
  showCustomRange.value = true
}

// Editing the interval has no effect on applied filters until confirmation.
function selectRange(range: LogTimeRange | 'custom') {
  if (range === 'custom') {
    editRange()
    return
  }
  filters.range = range
  applyFilters()
}

function applyRange(start: string, end: string) {
  filters.start = start
  filters.end = end
  filters.range = 'custom'
  showCustomRange.value = false
  applyFilters()
}

// Follow the dashboard platform unless the administrator selected a different one.
watch(
  () => props.platformFilter,
  (value, previous) => {
    if (!filters.platform || filters.platform === previous) {
      filters.platform = value
      applyFilters()
    }
  },
)

// A single refresh updates the log rows and the ingestion counters.
function refreshLogs() {
  void fetchLogs()
  void fetchHealth()
}
watch(() => props.refreshToken, refreshLogs)

// onPageChange stores the requested page before loading system logs with the
// current filters. The loader reads that updated page directly and starts a
// request whenever this handler is invoked.
const onPageChange = (next: number) => {
  page.value = next
  fetchLogs()
}

// onPageSizeChange stores a new page length and resets to page one before
// loading. This prevents an old page offset from carrying into the next
// differently sized result page.
const onPageSizeChange = (next: number) => {
  pageSize.value = next
  page.value = 1
  fetchLogs()
}

// applyFilters resets the selected log page before loading records under the
// current predicates. The loader reads the new page value, so filtering begins
// at the first result page.
const applyFilters = () => {
  page.value = 1
  fetchLogs()
}

// hasData chooses populated log presentation from the currently retained rows,
// including rows kept after a failed reload.
const hasData = computed(() => logs.value.length > 0)

// Log settings are loaded separately only when the editor is opened.
onMounted(refreshLogs)
</script>

<template>
  <section
    class="rounded-surface bg-surface p-6 shadow-sm ring-1 ring-gray-900/5 dark:ring-dark-700"
  >
    <div
      class="mb-4 grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-2 md:grid-cols-[minmax(0,1fr)_auto_auto]"
    >
      <div class="flex min-w-0 flex-wrap items-center gap-2">
        <h3 class="text-sm font-bold text-ink">{{ t('admin.ops.systemLogs.title') }}</h3>
        <button
          v-if="filters.range === 'custom' && !filters.request_id"
          type="button"
          class="text-link text-xs"
          @click="editRange"
          >{{ rangeLabel }}</button
        >
        <span v-else class="text-xs text-ink-secondary">{{ rangeLabel }}</span>
      </div>
      <div
        class="col-span-full mt-1 flex flex-wrap gap-x-3 gap-y-1 text-xs tabular-nums text-ink-secondary md:col-span-1 md:col-start-1"
      >
        <span>{{ t('admin.ops.queue') }} {{ health.queue_depth }}/{{ health.queue_capacity }}</span>
        <span>{{ t('admin.ops.systemLogs.written') }} {{ health.written_count }}</span>
        <span :class="health.dropped_count > 0 && 'text-amber-700 dark:text-amber-400'"
          >{{ t('admin.ops.systemLogs.dropped') }} {{ health.dropped_count }}</span
        >
        <span :class="health.write_failed_count > 0 && 'text-red-600 dark:text-red-400'"
          >{{ t('admin.ops.systemLogs.failed') }} {{ health.write_failed_count }}</span
        >
      </div>
      <SearchInput
        v-model="filters.q"
        class="col-span-full mt-2 min-w-0 md:col-span-1 md:col-start-2 md:row-span-2 md:row-start-1 md:mt-0 md:w-60"
        :aria-label="t('admin.ops.systemLogs.keyword')"
        :placeholder="t('admin.ops.systemLogs.search')"
        @search="applyFilters"
      />
      <div
        class="col-start-2 row-start-1 flex items-center gap-2 md:col-start-3 md:row-span-2 md:row-start-1"
      >
        <FilterDropdown ref="filterMenu" :active-count="activeFilterCount" @reset="resetFilters">
          <FilterField
            v-if="!filters.request_id"
            :label="t('admin.dashboard.timeRange')"
            icon="clock"
            empty-value="1h"
          >
            <FilterOptions
              :model-value="filters.range"
              :options="rangeOptions"
              @update:model-value="selectRange($event as LogTimeRange | 'custom')"
            />
          </FilterField>
          <FilterField :label="t('admin.ops.systemLogs.level')" icon="layers">
            <FilterOptions v-model="filters.level" :options="levelOptions" @change="applyFilters" />
          </FilterField>
          <RequestIdFilterField
            ref="requestField"
            v-model="filters.request_id"
            @search="applyFilters"
          />
          <FilterField
            v-for="field in extraFields"
            :key="field.key"
            :icon="field.icon"
            :label="field.label"
            :value-text="filters[field.key]"
          >
            <FilterTextInput
              v-model="filters[field.key]"
              :placeholder="'placeholder' in field ? field.placeholder : field.label"
              :inputmode="'numeric' in field ? 'numeric' : 'text'"
              :aria-invalid="'numeric' in field && !validLogId(filters[field.key])"
              @submit="applyFilters"
              @blur="applyPending"
              @clear="applyFilters"
            />
          </FilterField>
        </FilterDropdown>
        <button
          type="button"
          class="btn btn-secondary btn-icon shrink-0"
          :title="t('common.refresh')"
          :aria-label="t('common.refresh')"
          :disabled="loading || hasInvalidId"
          @click="refreshLogs"
        >
          <Icon
            name="refresh"
            size="sm"
            :animate-on-hover="false"
            :class="{ 'animate-spin': loading }"
          />
        </button>
        <button
          type="button"
          class="btn btn-secondary btn-icon shrink-0"
          :title="t('admin.ops.systemLogs.config')"
          :aria-label="t('admin.ops.systemLogs.config')"
          @click="showRuntimeConfig = true"
        >
          <Icon name="cog" size="sm" />
        </button>
      </div>
    </div>
    <p v-if="health.last_error" class="mb-2 break-all text-xs text-red-600 dark:text-red-400">{{
      t('admin.ops.systemLogs.lastError', { error: health.last_error })
    }}</p>
    <div
      v-if="hasCleanupFilter"
      class="mb-2 flex flex-wrap items-center gap-2 text-xs text-ink-secondary"
    >
      <span v-if="hasInvalidId" role="alert" class="text-red-600 dark:text-red-400">{{
        t('admin.ops.systemLogs.invalidId')
      }}</span>
      <span
        v-if="filters.request_id"
        class="badge badge-gray max-w-full"
        :title="filters.request_id"
        ><span class="truncate">{{ t('requests.id') }} · {{ filters.request_id }}</span></span
      >
      <span v-if="filters.level" class="badge badge-gray"
        >{{ t('admin.ops.systemLogs.level') }} ·
        {{ levelOptions.find((option) => option.value === filters.level)?.label }}</span
      >
      <span
        v-for="field in activeFields"
        :key="field.key"
        class="badge badge-gray max-w-full"
        :title="filters[field.key]"
        ><span class="truncate">{{ field.label }} · {{ filters[field.key] }}</span></span
      >
      <button
        type="button"
        class="btn btn-ghost btn-sm ml-auto text-red-600 dark:text-red-400"
        :disabled="!listedSelection || !total || cleaning || requestField?.hasPendingEdit"
        @click="confirmCleanup"
      >
        <Icon name="trash" size="sm" />{{ t('admin.ops.systemLogs.cleanup') }}
      </button>
    </div>

    <OpsRuntimeLogDialog
      v-if="showRuntimeConfig"
      @close="showRuntimeConfig = false"
      @saved="fetchHealth"
    />
    <OpsTimeRangeDialog
      v-if="showCustomRange"
      :start="filters.start"
      :end="filters.end"
      @apply="applyRange"
      @close="showCustomRange = false"
    />
    <ConfirmDialog
      v-if="cleanup"
      show
      :loading="cleaning"
      :title="t('admin.ops.systemLogs.cleanup')"
      :message="
        cleanup.selection.request_id && cleanup.selection.start_time
          ? t('admin.ops.systemLogs.cleanupWithinRange')
          : t('admin.ops.systemLogs.cleanupConfirm', { count: cleanup.count })
      "
      :confirm-text="t('common.delete')"
      danger
      @cancel="!cleaning && (cleanup = null)"
      @confirm="cleanupCurrentFilter"
    >
      <div class="space-y-2 break-all text-sm text-ink">
        <p>{{ selectionRange(cleanup.selection) }}</p>
        <p v-for="item in cleanupDetails" :key="item.label">{{ item.label }} · {{ item.value }}</p>
      </div>
    </ConfirmDialog>

    <div
      class="overflow-hidden rounded-surface border border-black/8 bg-surface dark:border-dark-700"
    >
      <EmptyState v-if="!loading && !hasData" compact :title="t('admin.ops.systemLogs.empty')" />
      <div v-else-if="!isDesktopViewport" class="divide-y divide-gray-100 dark:divide-dark-800">
        <div
          v-if="loading && !logs.length"
          role="status"
          :aria-label="t('common.loading')"
          aria-busy="true"
          data-loading-skeleton
        >
          <div
            v-for="row in 4"
            :key="row"
            class="space-y-1.5 p-3 border-b border-gray-100 last:border-0 dark:border-dark-800"
            aria-hidden="true"
          >
            <div class="flex items-center justify-between gap-2">
              <Skeleton :width="52" :height="20" class="rounded-full" />
              <Skeleton :width="88" :height="12" />
            </div>
            <Skeleton :width="86" :height="12" />
            <Skeleton width="82%" :height="12" />
          </div>
        </div>
        <div v-else v-for="row in logs" :key="row.id" class="space-y-1.5 p-3">
          <div class="flex items-center justify-between gap-2">
            <span
              class="inline-flex rounded-full px-2 py-0.5 text-xs font-semibold"
              :class="levelBadgeClass(row.level)"
            >
              {{ row.level }}
            </span>
            <span class="text-xs text-gray-500 dark:text-gray-400">{{
              formatTime(row.created_at)
            }}</span>
          </div>
          <div
            v-if="row.host"
            class="truncate text-xs text-gray-500 dark:text-gray-400"
            :title="row.host"
          >
            {{ row.host }}
          </div>
          <div class="whitespace-normal break-all text-xs text-gray-700 dark:text-gray-300">
            <div v-if="row.request_id || row.client_request_id" class="mb-1">
              <RequestIdLink :value="row.request_id || row.client_request_id" />
            </div>
            {{ formatSystemLogDetail(row) }}
          </div>
        </div>
      </div>
      <div v-else class="overflow-auto">
        <table class="min-w-full table-fixed divide-y divide-black/6 dark:divide-dark-700">
          <thead class="bg-surface">
            <tr>
              <th
                class="w-[170px] px-3 py-2 text-left text-xs font-semibold text-gray-500 dark:text-dark-300"
                >{{ t('admin.ops.errorLog.time') }}</th
              >
              <th
                class="w-[160px] px-3 py-2 text-left text-xs font-semibold text-gray-500 dark:text-dark-300"
                >{{ t('admin.ops.systemLogs.host') }}</th
              >
              <th
                class="w-[80px] px-3 py-2 text-left text-xs font-semibold text-gray-500 dark:text-dark-300"
                >{{ t('admin.ops.systemLogs.level') }}</th
              >
              <th
                class="px-3 py-2 text-left text-xs font-semibold text-gray-500 dark:text-dark-300"
                >{{ t('admin.ops.systemLogs.detail') }}</th
              >
            </tr>
          </thead>
          <TableSkeletonBody v-if="loading && !logs.length" :columns="4" cell-class="px-3 py-2" />
          <tbody v-else class="divide-y divide-black/6 bg-surface dark:divide-dark-700">
            <tr v-for="row in logs" :key="row.id" class="align-top">
              <td class="px-3 py-2 text-xs text-gray-700 dark:text-gray-300">{{
                formatTime(row.created_at)
              }}</td>
              <td class="px-3 py-2 text-xs text-gray-700 dark:text-gray-300">
                <span class="block truncate" :title="row.host || '-'">{{ row.host || '-' }}</span>
              </td>
              <td class="px-3 py-2 text-xs">
                <span
                  class="inline-flex rounded-full px-2 py-0.5 font-semibold"
                  :class="levelBadgeClass(row.level)"
                >
                  {{ row.level }}
                </span>
              </td>
              <td
                class="px-3 py-2 text-xs text-gray-700 dark:text-gray-300 whitespace-normal break-all"
              >
                <div v-if="row.request_id || row.client_request_id" class="mb-1">
                  <RequestIdLink :value="row.request_id || row.client_request_id" />
                </div>
                {{ formatSystemLogDetail(row) }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <Pagination
        :total="total"
        :page="page"
        :page-size="pageSize"
        @update:page="onPageChange"
        @update:page-size="onPageSizeChange"
      />
    </div>
  </section>
</template>
