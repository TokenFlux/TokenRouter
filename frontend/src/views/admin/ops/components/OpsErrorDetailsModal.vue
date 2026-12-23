<script setup lang="ts">
import Icon from '@/components/icons/Icon.vue'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Select from '@/components/common/Select.vue'
import IpGeoBatchToolbar from '@/components/common/IpGeoBatchToolbar.vue'
import UpstreamEventStatusFilter from '@/components/ops/UpstreamEventStatusFilter.vue'
import OpsErrorLogTable from '@/components/ops/OpsErrorLogTable.vue'
import { opsAPI } from '@/api/admin/ops'
import type { OpsErrorLog } from '@/api/admin/ops.types'
import { buildOpsErrorTimeParams } from '../utils/opsErrorParams'

// OpsErrorDetailsModal.vue queries paginated request or upstream errors with
// shared dashboard filters and local search controls. Explicit request IDs
// remove time constraints so retained records remain searchable outside the
// currently selected window. Input text and applied request identity remain
// separate until search is submitted.
//
// A fresh opening resets local filters, while returning from a single error can
// retain the prior page and selection. Free-text search uses a delayed request;
// categorical and pagination changes load directly. Only the latest query
// can publish rows after a filter, selection or visibility change.

// Props defines the dashboard query context and whether reopening restores local
// list state.
interface Props {
  show: boolean // owner-controlled dialog visibility
  timeRange: string // selected history range token
  // customStartTime supplies the explicit interval start when custom mode has
  // both bounds; otherwise consumers use the one-hour range.
  customStartTime?: string | null
  // customEndTime supplies the explicit interval end when custom mode has both
  // bounds; otherwise consumers use the one-hour range.
  customEndTime?: string | null
  // platform filters by the recorded execution platform; an empty value leaves
  // all platforms eligible for display.
  platform?: string
  // groupId selects a positive persisted group identifier; null or omission
  // leaves the query unfiltered by group.
  groupId?: number | null
  errorType: 'request' | 'upstream' // request or upstream category
  // resumeState skips the fresh-opening reset when returning from a detail
  // dialog, retaining the current filters and pagination.
  resumeState?: boolean
}

// Bindings connect dialog visibility and error selection to the dashboard while
// retaining local query state inside this component.
const props = defineProps<Props>()
const emit = defineEmits<{
  // update:show asks the parent to change this dialog visibility state.
  (e: 'update:show', value: boolean): void
  // openErrorDetail forwards a persisted error identifier for single-record
  // inspection.
  (e: 'openErrorDetail', errorId: number): void
}>()

const { t } = useI18n()

// List state tracks the current page, total matching rows, and retrieval
// progress for the selected error category.
let loadGeneration = 0
const loading = ref(false)
const rows = ref<OpsErrorLog[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = ref(10)

// Local filters separate free text from request identity; requestId remains
// editable until searchRequests copies it into appliedRequestId.
const q = ref('')
// requestId holds draft text; searchRequests trims and copies it to
// appliedRequestId before an identity query becomes active.
const requestId = ref('')
const appliedRequestId = ref('')
const clientStatusCode = ref<number | 'other' | null>(null)
const upstreamStatusCode = ref<number | 'other' | null>(null)
const eventStatusCodes = ref('')
const phase = ref<string>('')
const errorOwner = ref<string>('')
const viewMode = ref<'errors' | 'excluded' | 'all'>('errors')

// commonStatusCodes lists standard HTTP error statuses shared by the client and
// upstream filter menus.
const commonStatusCodes = [400, 401, 403, 404, 409, 413, 422, 429, 500, 502, 503, 504, 529]

// Translated selector choices preserve API filter values for error ownership,
// phase, client and upstream status codes, and inclusion mode.
const modalTitle = computed(() => {
  return props.errorType === 'upstream'
    ? t('admin.ops.errorDetails.upstreamErrors')
    : t('admin.ops.errorDetails.requestErrors')
})

const clientStatusSelectOptions = computed(() => {
  const codes = [200, ...commonStatusCodes]
  return [
    { value: null, label: t('admin.ops.errorDetails.allClientStatuses') },
    ...codes.map((c) => ({ value: c, label: String(c) })),
    { value: 'other', label: t('admin.ops.errorDetails.statusCodeOther') || 'Other' },
  ]
})

const upstreamStatusSelectOptions = computed(() => {
  const codes = [0, 200, ...commonStatusCodes]
  return [
    { value: null, label: t('admin.ops.errorDetails.allUpstreamStatuses') },
    ...codes.map((c) => ({ value: c, label: String(c) })),
    { value: 'other', label: t('admin.ops.errorDetails.statusCodeOther') || 'Other' },
  ]
})

const ownerSelectOptions = computed(() => {
  return [
    { value: '', label: t('common.all') },
    { value: 'provider', label: t('admin.ops.errorDetails.owner.provider') || 'provider' },
    { value: 'client', label: t('admin.ops.errorDetails.owner.client') || 'client' },
    { value: 'platform', label: t('admin.ops.errorDetails.owner.platform') || 'platform' },
  ]
})

const viewModeSelectOptions = computed(() => {
  return [
    { value: 'errors', label: t('admin.ops.errorDetails.viewErrors') || 'errors' },
    { value: 'excluded', label: t('admin.ops.errorDetails.viewExcluded') || 'excluded' },
    { value: 'all', label: t('common.all') },
  ]
})

const phaseSelectOptions = computed(() => {
  const options = [
    { value: '', label: t('common.all') },
    { value: 'request', label: t('admin.ops.errorDetails.phase.request') || 'request' },
    { value: 'auth', label: t('admin.ops.errorDetails.phase.auth') || 'auth' },
    {
      value: 'provider_auth',
      label: t('admin.ops.errorDetails.phase.provider_auth') || 'provider_auth',
    },
    { value: 'routing', label: t('admin.ops.errorDetails.phase.routing') || 'routing' },
    { value: 'upstream', label: t('admin.ops.errorDetails.phase.upstream') || 'upstream' },
    { value: 'network', label: t('admin.ops.errorDetails.phase.network') || 'network' },
    { value: 'internal', label: t('admin.ops.errorDetails.phase.internal') || 'internal' },
  ]
  return options
})

// close asks the dashboard to hide the error list dialog.
function close() {
  emit('update:show', false)
}

// Sort state uses backend field names and resets pagination when a table sort
// event selects a new order.
const sortBy = ref('created_at')
const sortOrder = ref<'asc' | 'desc'>('desc')

// onSort updates the backend sort field and direction before loading page one.
// It requests a reload immediately, while fetchErrorLogs skips the network call
// when the dialog is hidden.
function onSort(nextSortBy: string, nextSortOrder: 'asc' | 'desc') {
  sortBy.value = nextSortBy
  sortOrder.value = nextSortOrder
  page.value = 1
  void fetchErrorLogs()
}

// fetchErrorLogs retrieves one page from the selected request or upstream error
// endpoint. Hidden dialogs skip loading, and retrieval failure clears the
// visible rows and count.
//
// Custom ranges require both timestamps; an incomplete range uses one hour. An
// applied request ID removes all time parameters so retained matching records
// can be found, while other filters continue to constrain the request. The
// newest request retains control of the page and its loading state.
async function fetchErrorLogs() {
  if (!props.show) return

  const generation = ++loadGeneration
  loading.value = true
  try {
    const params: Record<string, any> = {
      page: page.value,
      page_size: pageSize.value,
      view: viewMode.value,
      sort_by: sortBy.value,
      sort_order: sortOrder.value,
    }
    Object.assign(
      params,
      buildOpsErrorTimeParams(props.timeRange, props.customStartTime, props.customEndTime),
    )

    if (props.timeRange === 'custom') {
      if (props.customStartTime && props.customEndTime) {
        params.start_time = props.customStartTime
        params.end_time = props.customEndTime
        delete params.time_range
      } else {
        // Incomplete custom ranges use the supported one-hour preset because the
        // query endpoint expects a duration token or complete timestamps.
        params.time_range = '1h'
      }
    }

    const platform = String(props.platform || '').trim()
    if (platform) params.platform = platform
    if (typeof props.groupId === 'number' && props.groupId > 0) params.group_id = props.groupId

    if (q.value.trim()) params.q = q.value.trim()
    // A request-ID search removes the dashboard interval so retained matching
    // records remain discoverable outside the currently selected window.
    if (appliedRequestId.value) {
      params.request_id = appliedRequestId.value
      delete params.time_range
      delete params.start_time
      delete params.end_time
    }
    if (clientStatusCode.value === 'other') params.status_codes_other = '1'
    else if (typeof clientStatusCode.value === 'number')
      params.status_codes = String(clientStatusCode.value)

    if (upstreamStatusCode.value === 'other') params.upstream_status_codes_other = '1'
    else if (typeof upstreamStatusCode.value === 'number')
      params.upstream_status_codes = String(upstreamStatusCode.value)

    if (eventStatusCodes.value) params.upstream_event_status_codes = eventStatusCodes.value

    // The upstream endpoint determines its own provider phases and owner.
    if (props.errorType === 'request') {
      if (phase.value) params.phase = phase.value
      if (errorOwner.value) params.error_owner = errorOwner.value
    }

    const res =
      props.errorType === 'upstream'
        ? await opsAPI.listUpstreamErrors(params)
        : await opsAPI.listRequestErrors(params)
    if (generation !== loadGeneration) return
    rows.value = res.items || []
    total.value = res.total || 0
  } catch (err) {
    if (generation !== loadGeneration) return
    // Clear rows and total after a failed list query so records from the earlier
    // filter selection do not remain presented as matching results.
    console.error('[OpsErrorDetailsModal] Failed to fetch error logs', err)
    rows.value = []
    total.value = 0
  } finally {
    if (generation === loadGeneration) loading.value = false
  }
}

// searchRequests trims and applies the request-ID input before loading the first
// page. Clearing the input restores the dashboard time window because
// fetchErrorLogs then omits the request-ID override.
function searchRequests() {
  requestId.value = requestId.value.trim()
  appliedRequestId.value = requestId.value
  page.value = 1
  void fetchErrorLogs()
}

// resetFilters clears local search and status choices and returns to page one.
// The upstream endpoint supplies its own phase and owner constraints.
function resetFilters() {
  q.value = ''
  requestId.value = ''
  appliedRequestId.value = ''
  clientStatusCode.value = null
  upstreamStatusCode.value = null
  eventStatusCodes.value = ''
  phase.value = ''
  errorOwner.value = ''
  viewMode.value = 'errors'
  page.value = 1
  fetchErrorLogs()
}

// Opening from ordinary navigation resets filters and pagination; returning from a
// single error skips that reset through resumeState.
watch(
  () => [props.show, props.errorType] as const,
  ([open, category], [, previousCategory]) => {
    if (!open) {
      loadGeneration++
      loading.value = false
      if (searchTimeout) window.clearTimeout(searchTimeout)
      return
    }
    if (props.resumeState && category === previousCategory) return
    page.value = 1
    pageSize.value = 10
    resetFilters()
  },
)

watch(
  () =>
    [
      props.timeRange,
      props.customStartTime,
      props.customEndTime,
      props.platform,
      props.groupId,
    ] as const,
  () => {
    if (!props.show) return
    page.value = 1
    fetchErrorLogs()
  },
)

watch(
  () => [page.value, pageSize.value] as const,
  () => {
    if (!props.show) return
    fetchErrorLogs()
  },
)

// searchTimeout owns the pending free-text debounce; subsequent input cancels
// the prior timer before scheduling another search.
let searchTimeout: number | null = null
watch(
  () => q.value,
  () => {
    if (!props.show) return
    // Replace the pending free-text search timer before scheduling another read so
    // rapid input coalesces into the latest search text.
    if (searchTimeout) window.clearTimeout(searchTimeout)
    searchTimeout = window.setTimeout(() => {
      page.value = 1
      fetchErrorLogs()
    }, 350)
  },
)

watch(
  () =>
    [
      clientStatusCode.value,
      upstreamStatusCode.value,
      eventStatusCodes.value,
      phase.value,
      errorOwner.value,
      viewMode.value,
    ] as const,
  () => {
    if (!props.show) return
    page.value = 1
    fetchErrorLogs()
  },
)
onBeforeUnmount(() => {
  loadGeneration++
  if (searchTimeout) window.clearTimeout(searchTimeout)
})
</script>

<template>
  <BaseDialog :show="show" :title="modalTitle" width="full" @close="close">
    <div class="flex h-full min-h-0 flex-col">
      <!-- Filters -->
      <div class="mb-4 flex-shrink-0 border-b border-gray-200 pb-4 dark:border-dark-700">
        <div class="grid grid-cols-2 gap-2 md:grid-cols-6 xl:grid-cols-10">
          <div class="col-span-2 compact-select">
            <div class="relative">
              <div class="pointer-events-none absolute inset-y-0 left-0 flex items-center pl-3">
                <Icon name="search" size="xs" class="h-3.5 w-3.5 text-gray-400" />
              </div>
              <input
                v-model="q"
                type="text"
                class="input pl-9 pr-3 text-xs"
                :placeholder="t('admin.ops.errorDetails.searchPlaceholder')"
              />
            </div>
          </div>

          <div class="col-span-2">
            <input
              v-model="requestId"
              type="text"
              class="input px-3 font-mono text-xs"
              spellcheck="false"
              maxlength="255"
              :aria-label="t('requests.id')"
              :placeholder="t('requests.id')"
              @keydown.enter.prevent="searchRequests"
            />
          </div>

          <div class="col-span-1 xl:col-span-2 compact-select">
            <Select
              :model-value="clientStatusCode"
              :options="clientStatusSelectOptions"
              :aria-label="t('admin.ops.errorLog.status')"
              @update:model-value="clientStatusCode = $event as any"
            >
              <template #selected="{ option }">
                {{
                  clientStatusCode === null
                    ? option?.label || t('admin.ops.errorDetails.allClientStatuses')
                    : t('admin.ops.errorDetails.selectedClientStatus', {
                        status: option?.label ?? String(clientStatusCode),
                      })
                }}
              </template>
            </Select>
          </div>

          <div class="col-span-1 xl:col-span-2 compact-select">
            <Select
              :model-value="upstreamStatusCode"
              :options="upstreamStatusSelectOptions"
              :aria-label="t('admin.ops.errorLog.upstreamStatus')"
              @update:model-value="upstreamStatusCode = $event as any"
            >
              <template #selected="{ option }">
                {{
                  upstreamStatusCode === null
                    ? option?.label || t('admin.ops.errorDetails.allUpstreamStatuses')
                    : t('admin.ops.errorDetails.selectedUpstreamStatus', {
                        status: option?.label ?? String(upstreamStatusCode),
                      })
                }}
              </template>
            </Select>
          </div>

          <UpstreamEventStatusFilter
            :key="errorType"
            v-model="eventStatusCodes"
            class="col-span-2"
          />

          <div v-if="errorType === 'request'" class="compact-select xl:col-span-2">
            <Select
              :model-value="phase"
              :options="phaseSelectOptions"
              :aria-label="t('admin.ops.errorLog.phase')"
              @update:model-value="phase = String($event ?? '')"
            />
          </div>

          <div v-if="errorType === 'request'" class="compact-select xl:col-span-2">
            <Select
              :model-value="errorOwner"
              :options="ownerSelectOptions"
              :aria-label="t('admin.ops.errorDetail.classificationKeys.owner')"
              @update:model-value="errorOwner = String($event ?? '')"
            />
          </div>

          <div class="compact-select xl:col-span-2">
            <Select
              :model-value="viewMode"
              :options="viewModeSelectOptions"
              :aria-label="t('admin.ops.errorLog.type')"
              @update:model-value="viewMode = $event as any"
            />
          </div>

          <div
            class="flex items-center justify-start gap-1 md:justify-end"
            :class="errorType === 'request' ? 'xl:col-span-4' : 'md:col-span-3 xl:col-span-8'"
          >
            <button
              type="button"
              class="btn btn-secondary btn-sm h-9 whitespace-nowrap"
              @click="resetFilters"
            >
              {{ t('common.reset') }}
            </button>
            <IpGeoBatchToolbar :ips="rows.map((row) => row.client_ip)" inline compact />
          </div>
        </div>
      </div>

      <!-- Body -->
      <div class="flex min-h-0 flex-1 flex-col">
        <div class="mb-2 flex-shrink-0 text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.ops.errorDetails.total') }} {{ total }}
        </div>

        <OpsErrorLogTable
          class="min-h-0 flex-1"
          :rows="rows"
          :total="total"
          :loading="loading"
          :page="page"
          :page-size="pageSize"
          :show-ip-geo-toolbar="false"
          @openErrorDetail="emit('openErrorDetail', $event)"
          @sort="onSort"
          @update:page="page = $event"
          @update:pageSize="pageSize = $event"
        />
      </div>
    </div>
  </BaseDialog>
</template>

<style>
/*  The selector trigger uses compact padding and text sizing for the filter toolbar.  */
.compact-select .input-trigger {
  @apply py-1.5 px-3 text-xs rounded-control;
}
</style>
