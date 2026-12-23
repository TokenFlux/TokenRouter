<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import RequestIdSearch from '@/components/common/RequestIdSearch.vue'
import SearchInput from '@/components/common/SearchInput.vue'
import Select from '@/components/common/Select.vue'
import IpGeoBatchToolbar from '@/components/common/IpGeoBatchToolbar.vue'
import UpstreamEventStatusFilter from '@/components/ops/UpstreamEventStatusFilter.vue'
import OpsErrorLogTable from '@/components/ops/OpsErrorLogTable.vue'
import { opsAPI } from '@/api/admin/ops'
import type { OpsErrorListQueryParams, OpsErrorListView, OpsErrorLog } from '@/api/admin/ops.types'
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

// Resetting also discards partially typed IDs and event codes owned by the inputs.
const filterRevision = ref(0)
const searchText = ref('')
const requestId = ref('')
const clientStatusCode = ref<number | 'other' | null>(null)
const upstreamStatusCode = ref<number | 'other' | null>(null)
const eventStatusCodes = ref('')
const phase = ref<string>('')
const errorOwner = ref<string>('')
const viewMode = ref<OpsErrorListView>('errors')

// The Ops "other" predicates exclude these HTTP statuses. Only the upstream
// predicate also excludes the pre-dispatch credential failure marker (zero).
const commonStatusCodes = [200, 400, 401, 403, 404, 409, 413, 422, 429, 500, 502, 503, 504, 529]

const modalTitle = computed(() => {
  return props.errorType === 'upstream'
    ? t('admin.ops.errorDetails.upstreamErrors')
    : t('admin.ops.errorDetails.requestErrors')
})

const statusOptions = computed(() => [
  ...commonStatusCodes.map((code) => ({ value: code, label: String(code) })),
  { value: 'other', label: t('admin.ops.errorDetails.statusCodeOther') },
])

const clientStatusSelectOptions = computed(() => [
  { value: null, label: t('admin.ops.errorDetails.allClientStatuses') },
  ...statusOptions.value,
])

const upstreamStatusSelectOptions = computed(() => [
  { value: null, label: t('admin.ops.errorDetails.allUpstreamStatuses') },
  { value: 0, label: t('admin.ops.errorDetails.upstreamCredentialFailure') },
  ...statusOptions.value,
])

const ownerSelectOptions = computed(() => [
  { value: '', label: t('admin.ops.errorDetails.allOwners') },
  { value: 'provider', label: t('admin.ops.errorDetails.owner.provider') },
  { value: 'client', label: t('admin.ops.errorDetails.owner.client') },
  { value: 'platform', label: t('admin.ops.errorDetails.owner.platform') },
])

const viewModeSelectOptions = computed(() => [
  { value: 'errors', label: t('admin.ops.errorDetails.viewErrors') },
  { value: 'excluded', label: t('admin.ops.errorDetails.viewExcluded') },
  { value: 'all', label: t('admin.ops.errorDetails.viewAll') },
])

const phaseSelectOptions = computed(() => [
  { value: '', label: t('admin.ops.errorDetails.allPhases') },
  { value: 'request', label: t('admin.ops.errorDetails.phase.request') },
  { value: 'auth', label: t('admin.ops.errorDetails.phase.auth') },
  { value: 'provider_auth', label: t('admin.ops.errorDetails.phase.provider_auth') },
  { value: 'routing', label: t('admin.ops.errorDetails.phase.routing') },
  { value: 'upstream', label: t('admin.ops.errorDetails.phase.upstream') },
  { value: 'network', label: t('admin.ops.errorDetails.phase.network') },
  { value: 'internal', label: t('admin.ops.errorDetails.phase.internal') },
])

// close asks the dashboard to hide the error list dialog.
function close() {
  emit('update:show', false)
}

// Sort state uses backend field names and resets pagination when a table sort
// event selects a new order.
const sortBy = ref('created_at')
const sortOrder = ref<'asc' | 'desc'>('desc')

// onSort updates the backend sort field and direction before loading page one.
function onSort(nextSortBy: string, nextSortOrder: 'asc' | 'desc') {
  sortBy.value = nextSortBy
  sortOrder.value = nextSortOrder
  searchRequests()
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
    const params: OpsErrorListQueryParams = {
      page: page.value,
      page_size: pageSize.value,
      view: viewMode.value,
      sort_by: sortBy.value,
      sort_order: sortOrder.value,
    }
    if (requestId.value) {
      params.request_id = requestId.value
    } else {
      Object.assign(
        params,
        buildOpsErrorTimeParams(props.timeRange, props.customStartTime, props.customEndTime),
      )
    }

    const platform = String(props.platform || '').trim()
    if (platform) params.platform = platform
    if (typeof props.groupId === 'number' && props.groupId > 0) params.group_id = props.groupId

    if (searchText.value.trim()) params.q = searchText.value.trim()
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

// A page change already loads the first page through the pagination watcher.
function searchRequests() {
  if (!props.show) return
  if (page.value === 1) void fetchErrorLogs()
  else page.value = 1
}

// resetFilters discards draft and applied filters, including the SLA selection.
function resetFilters() {
  filterRevision.value++
  searchText.value = ''
  requestId.value = ''
  clientStatusCode.value = null
  upstreamStatusCode.value = null
  eventStatusCodes.value = ''
  phase.value = ''
  errorOwner.value = ''
  viewMode.value = 'errors'
}

// Opening from ordinary navigation resets filters and pagination; returning from a
// single error skips that reset through resumeState.
watch(
  () => [props.show, props.errorType] as const,
  ([open, category], [, previousCategory]) => {
    if (!open) {
      loadGeneration++
      loading.value = false
      return
    }
    if (props.resumeState && category === previousCategory) return
    pageSize.value = 10
    resetFilters()
  },
)

watch(
  [
    () => props.timeRange,
    () => props.customStartTime,
    () => props.customEndTime,
    () => props.platform,
    () => props.groupId,
    filterRevision,
    clientStatusCode,
    upstreamStatusCode,
    eventStatusCodes,
    phase,
    errorOwner,
    viewMode,
  ],
  searchRequests,
)

watch([page, pageSize], fetchErrorLogs)

onBeforeUnmount(() => {
  loadGeneration++
})
</script>

<template>
  <BaseDialog :show="show" :title="modalTitle" width="full" @close="close">
    <template #header-actions>
      <div class="flex shrink-0 items-center gap-2">
        <button type="button" class="btn btn-secondary" @click="resetFilters">
          {{ t('common.resetFilters') }}
        </button>
        <IpGeoBatchToolbar :ips="rows.map((row) => row.client_ip)" inline />
      </div>
    </template>

    <div class="flex h-full min-h-0 flex-col">
      <div
        :key="filterRevision"
        class="mb-4 grid shrink-0 grid-cols-1 items-start gap-2 border-b border-black/6 pb-4 dark:border-dark-700 sm:grid-cols-2 lg:grid-cols-3"
      >
        <SearchInput
          v-model="searchText"
          class="min-w-0"
          :aria-label="t('admin.ops.errorDetails.searchPlaceholder')"
          :placeholder="t('admin.ops.errorDetails.searchPlaceholder')"
          @search="searchRequests"
        />
        <RequestIdSearch
          v-model="requestId"
          :placeholder="t('admin.ops.errorDetails.requestIdPlaceholder')"
          @search="searchRequests"
        />
        <UpstreamEventStatusFilter v-model="eventStatusCodes" />
        <div
          class="contents"
          :class="errorType === 'request' && 'xl:col-span-full xl:grid xl:grid-cols-5 xl:gap-2'"
        >
          <Select
            v-model="clientStatusCode"
            :options="clientStatusSelectOptions"
            :aria-label="t('admin.ops.errorLog.status')"
          >
            <template #selected="{ option }">
              {{
                clientStatusCode === null
                  ? option?.label
                  : t('admin.ops.errorDetails.selectedClientStatus', { status: option?.label })
              }}
            </template>
          </Select>
          <Select
            v-model="upstreamStatusCode"
            :options="upstreamStatusSelectOptions"
            :aria-label="t('admin.ops.errorLog.upstreamStatus')"
          >
            <template #selected="{ option }">
              {{
                upstreamStatusCode === null || upstreamStatusCode === 0
                  ? option?.label
                  : t('admin.ops.errorDetails.selectedUpstreamStatus', { status: option?.label })
              }}
            </template>
          </Select>
          <Select
            v-if="errorType === 'request'"
            v-model="phase"
            :options="phaseSelectOptions"
            :aria-label="t('admin.ops.errorLog.phase')"
          >
            <template #selected="{ option }">
              {{
                phase
                  ? t('admin.ops.errorDetails.selectedPhase', { phase: option?.label })
                  : option?.label
              }}
            </template>
          </Select>
          <Select
            v-if="errorType === 'request'"
            v-model="errorOwner"
            :options="ownerSelectOptions"
            :aria-label="t('admin.ops.errorDetail.classificationKeys.owner')"
          >
            <template #selected="{ option }">
              {{
                errorOwner
                  ? t('admin.ops.errorDetails.selectedOwner', { owner: option?.label })
                  : option?.label
              }}
            </template>
          </Select>
          <Select
            v-model="viewMode"
            :options="viewModeSelectOptions"
            :aria-label="t('admin.ops.errorDetails.slaScope')"
          />
        </div>
      </div>

      <!-- Body -->
      <div class="flex min-h-0 flex-1 flex-col">
        <div class="mb-2 flex-shrink-0 text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.ops.errorDetails.total') }} {{ total }}
          <span v-if="requestId" class="ml-2">{{ t('requests.allTimeRange') }}</span>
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
