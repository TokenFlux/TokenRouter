<template>
  <AppLayout>
    <div class="space-y-4">
      <UsageStatsCards
        :stats="usageStats"
        :loading="endpointStatsLoading"
        :show-provider-cost="false"
        :show-standard-cost="false"
      />

      <div class="space-y-4">
        <div class="card p-4">
          <div class="time-controls flex flex-wrap items-center justify-between gap-2">
            <div class="flex min-w-0 items-center gap-2">
              <span class="time-control-label text-sm font-medium text-gray-700 dark:text-gray-300"
                >{{ t('admin.dashboard.timeRange') }}:</span
              >
              <DateRangePicker
                v-model:start-date="startDate"
                v-model:end-date="endDate"
                @change="onDateRangeChange"
              />
            </div>
            <div class="flex shrink-0 items-center gap-2">
              <span class="time-control-label text-sm font-medium text-gray-700 dark:text-gray-300"
                >{{ t('admin.dashboard.granularity') }}:</span
              >
              <div class="w-28">
                <Select
                  v-model="granularity"
                  :options="granularityOptions"
                  @change="loadChartData"
                />
              </div>
            </div>
          </div>
        </div>

        <!-- Request-ID mode shows summary cards and records while hiding charts and skipping their retrieval. -->
        <div v-if="!filters.request_id" class="grid grid-cols-1 gap-4 lg:grid-cols-2">
          <ModelDistributionChart
            v-model:metric="modelDistributionMetric"
            :model-stats="requestedModelStats"
            :loading="modelStatsLoading"
            :show-source-toggle="false"
            :show-metric-toggle="true"
            :enable-breakdown="false"
            :show-provider-cost="false"
            :show-standard-cost="false"
            :start-date="startDate"
            :end-date="endDate"
          />
          <GroupDistributionChart
            v-model:metric="groupDistributionMetric"
            :group-stats="groupStats"
            :loading="chartsLoading"
            :show-metric-toggle="true"
            :enable-breakdown="false"
            :show-provider-cost="false"
            :show-standard-cost="false"
            :start-date="startDate"
            :end-date="endDate"
          />
        </div>

        <div v-if="!filters.request_id" class="grid grid-cols-1 gap-4 lg:grid-cols-2">
          <EndpointDistributionChart
            v-model:source="endpointDistributionSource"
            v-model:metric="endpointDistributionMetric"
            :endpoint-stats="inboundEndpointStats"
            :upstream-endpoint-stats="upstreamEndpointStats"
            :endpoint-path-stats="endpointPathStats"
            :loading="endpointStatsLoading"
            :show-source-toggle="false"
            :show-metric-toggle="true"
            :enable-breakdown="false"
            :show-standard-cost="false"
            :title="t('usage.endpointDistribution')"
            :start-date="startDate"
            :end-date="endDate"
          />
          <TokenUsageTrend
            :trend-data="trendData"
            :loading="chartsLoading"
            :granularity="granularity"
            :show-standard-cost="false"
          />
        </div>

        <div v-if="isTeamOwner && !filters.request_id" data-tour="team-member-usage-charts">
          <TeamMemberUsageCharts :series="teamMemberSeries" :loading="teamChartsLoading" />
        </div>
      </div>

      <div class="card p-4">
        <div class="flex items-center justify-between gap-2">
          <FilterDropdown
            :active-count="activeFilterCount"
            keep-mounted
            @reset="resetCurrentFilters"
          >
            <!-- The request identifier filters usage and errors together, and removes date bounds from both queries. -->
            <RequestIdFilterField v-model="filters.request_id" @search="applyFilters" />
            <template v-if="activeTab === 'errors'">
              <FilterField :label="t('usage.errors.keyName')" icon="key">
                <FilterOptions
                  v-model="errorFilter.api_key_id"
                  :options="errorKeyOptions"
                  @change="applyErrorFilters"
                />
              </FilterField>
              <FilterField :label="t('usage.errors.model')" icon="cube">
                <FilterOptions
                  v-model="errorFilter.model"
                  :options="errorModelOptions"
                  searchable
                  creatable
                  :search-placeholder="t('usage.errors.modelPlaceholder')"
                  @change="applyErrorFilters"
                >
                  <template #icon="{ value }">
                    <ModelIcon :model="String(value)" size="16px" hide-fallback />
                  </template>
                </FilterOptions>
              </FilterField>
              <FilterField :label="t('usage.errors.category')" icon="tag">
                <FilterOptions
                  v-model="errorFilter.category"
                  :options="errorCategoryOptions"
                  @change="applyErrorFilters"
                />
              </FilterField>
              <FilterField :label="t('usage.errors.status')" icon="exclamationCircle">
                <FilterOptions
                  v-model="errorFilter.status_code"
                  :options="errorStatusOptions"
                  @change="applyErrorFilters"
                />
              </FilterField>
            </template>
            <template v-else>
              <FilterField :label="t('usage.apiKeyFilter')" icon="key">
                <FilterOptions
                  v-model="filters.api_key_id"
                  :options="apiKeyOptions"
                  @change="applyFilters"
                />
              </FilterField>
              <FilterField :label="t('usage.model')" icon="cube">
                <FilterOptions
                  v-model="filters.model"
                  :options="modelOptions"
                  searchable
                  @change="applyFilters"
                >
                  <template #icon="{ value }">
                    <ModelIcon :model="String(value)" size="16px" hide-fallback />
                  </template>
                </FilterOptions>
              </FilterField>
              <FilterField :label="t('admin.usage.group')" icon="folder">
                <FilterOptions
                  v-model="filters.group_id"
                  :options="groupOptions"
                  searchable
                  @change="applyFilters"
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
              <FilterField :label="t('usage.type')" icon="bolt">
                <FilterOptions
                  v-model="filters.request_type"
                  :options="requestTypeOptions"
                  @change="applyFilters"
                />
              </FilterField>
              <FilterField :label="t('admin.usage.billingType')" icon="creditCard">
                <FilterOptions
                  v-model="filters.billing_type"
                  :options="billingTypeOptions"
                  @change="applyFilters"
                />
              </FilterField>
              <FilterField :label="t('admin.usage.billingMode')" icon="calculator">
                <FilterOptions
                  v-model="filters.billing_mode"
                  :options="billingModeOptions"
                  @change="applyFilters"
                />
              </FilterField>
              <FilterField :label="t('usage.compactionFilter')" icon="minimize">
                <FilterOptions
                  v-model="filters.native_compaction_v2"
                  :options="compactionOptions"
                  @change="applyFilters"
                />
              </FilterField>
            </template>
          </FilterDropdown>

          <div class="flex flex-wrap items-center justify-end gap-2">
            <button
              type="button"
              @click="refreshData"
              :disabled="activeTab === 'errors' ? errorLoading : loading"
              class="btn btn-secondary btn-icon"
              :title="t('common.refresh')"
            >
              <Icon
                name="refresh"
                size="sm"
                :class="(activeTab === 'errors' ? errorLoading : loading) ? 'animate-spin' : ''"
              />
            </button>
            <div class="relative" ref="columnDropdownRef">
              <button
                type="button"
                :aria-expanded="showColumnDropdown"
                @click="showColumnDropdown = !showColumnDropdown"
                class="btn btn-secondary shrink-0 btn-icon"
                :title="t('admin.users.columnSettings')"
              >
                <Icon name="grid" size="sm" />
                <span class="hidden">{{ t('admin.users.columnSettings') }}</span>
              </button>
              <MotionTransition name="dropdown-fade">
                <div
                  v-if="showColumnDropdown"
                  :inert="!showColumnDropdown || undefined"
                  class="dropdown top-full z-50 mt-1 max-h-menu overflow-y-auto"
                  :style="columnPanelStyle"
                >
                  <button
                    v-for="col in currentToggleableColumns"
                    :key="col.key"
                    type="button"
                    @click="toggleCurrentColumn(col.key)"
                    class="dropdown-item justify-between"
                  >
                    <span>{{ col.label }}</span>
                    <Icon
                      v-if="isCurrentColumnVisible(col.key)"
                      name="check"
                      size="sm"
                      class="text-primary-700 dark:text-primary-500"
                      :animate-on-hover="false"
                    />
                  </button>
                </div>
              </MotionTransition>
            </div>
            <IpGeoBatchToolbar
              v-if="activeTab === 'usage'"
              :ips="usageLogs.map((row) => row.ip_address)"
              inline
              @failed="handleIpGeoBatchFailed"
            />
            <button
              v-if="activeTab !== 'errors'"
              type="button"
              data-testid="user-usage-export-btn"
              @click="openExportDialog"
              class="btn btn-primary whitespace-nowrap px-3 sm:px-4"
            >
              <Icon
                v-if="activeExportCount > 0"
                name="loader"
                size="sm"
                class="animate-spin"
                :animate-on-hover="false"
              />
              <span>
                {{
                  activeExportCount > 0
                    ? t('usage.exportPanel.activeCountLabel', { count: activeExportCount })
                    : t('usage.exportCsv')
                }}
              </span>
            </button>
          </div>
        </div>
      </div>

      <div v-if="errorViewEnabled" class="flex gap-2 border-b border-gray-200 dark:border-dark-700">
        <button
          class="tab"
          :class="{ 'tab-active': activeTab === 'usage' }"
          @click="activeTab = 'usage'"
        >
          {{ t('usage.tabs.usage') }}
        </button>
        <button
          class="tab"
          :class="{ 'tab-active': activeTab === 'errors' }"
          @click="switchToErrors"
        >
          {{ t('usage.tabs.errors') }}
        </button>
      </div>

      <!-- The shared card owns table and pagination borders and corner clipping. -->
      <div
        v-if="activeTab === 'usage'"
        v-content-reveal
        class="card overflow-hidden"
        data-tour="team-usage-records"
      >
        <UsageTable
          flat
          column-order-storage-key="user-usage-column-order"
          :data="usageLogs"
          :loading="loading"
          :columns="visibleColumns"
          :server-side-sort="true"
          :show-provider-billing="false"
          :show-standard-cost="false"
          :show-upstream-endpoint="false"
          :show-protocol-conversion="false"
          :user-clickable="false"
          :compact-user-column="isTeamOwner"
          :show-ip-geo-toolbar="false"
          default-sort-key="created_at"
          default-sort-order="desc"
          @sort="handleSort"
        />

        <Pagination
          v-if="pagination.total > 0"
          :page="pagination.page"
          :total="pagination.total"
          :page-size="pagination.page_size"
          @update:page="handlePageChange"
          @update:pageSize="handlePageSizeChange"
        />
      </div>

      <UserErrorRequestsTable
        v-else-if="errorViewEnabled"
        :rows="errorRows"
        :total="errorTotal"
        :loading="errorLoading"
        :page="errorPage"
        :page-size="errorPageSize"
        :visible-column-keys="errVisibleColumnKeys"
        @sort="onErrorSort"
        @update:page="onErrorPage"
        @update:pageSize="onErrorPageSize"
        @ipGeoBatchFailed="handleIpGeoBatchFailed"
      />
    </div>
  </AppLayout>
  <UsageExportDialog
    :show="showExportDialog"
    mode="user"
    :start-date="startDate"
    :end-date="endDate"
    :filters="filters"
    :filter-labels="exportFilterLabels"
    @close="showExportDialog = false"
    @tasks-changed="handleDialogTasksChanged"
    @active-ids-changed="handleDialogActiveIdsChanged"
  />
</template>

<script setup lang="ts">
import RequestIdFilterField from '@/components/common/RequestIdFilterField.vue'
import { useAnchoredPanel } from '@/composables/useAnchoredPanel'
import { useLocaleRefresh } from '@/composables/useLocaleRefresh'
import MotionTransition from '@/components/common/MotionTransition.vue'
import { vContentReveal } from '@/directives/contentReveal'

import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { keysAPI, usageAPI, userGroupsAPI } from '@/api'
import {
  teamAPI,
  type TeamAPIKey,
  type TeamContext,
  type TeamMembership,
  type TeamUsageSummary,
} from '@/api/team'
import AppLayout from '@/components/layout/AppLayout.vue'
import Pagination from '@/components/common/Pagination.vue'
import Select, { type SelectOption } from '@/components/common/Select.vue'
import DateRangePicker from '@/components/common/DateRangePicker.vue'
import FilterDropdown from '@/components/common/FilterDropdown.vue'
import FilterField from '@/components/common/FilterField.vue'
import FilterOptions from '@/components/common/FilterOptions.vue'
import {
  BILLING_MODE_ICONS,
  BILLING_TYPE_ICONS,
  COMPACTION_ICONS,
  ERROR_CATEGORY_ICONS,
  REQUEST_TYPE_ICONS,
  withOptionIcons,
} from '@/components/common/filterOptionIcons'
import ModelIcon from '@/components/common/ModelIcon.vue'
import ProviderIcon from '@/components/common/ProviderIcon.vue'
import UsageStatsCards from '@/components/admin/usage/UsageStatsCards.vue'
import UsageTable from '@/components/admin/usage/UsageTable.vue'
import IpGeoBatchToolbar from '@/components/common/IpGeoBatchToolbar.vue'
import ModelDistributionChart from '@/components/charts/ModelDistributionChart.vue'
import GroupDistributionChart from '@/components/charts/GroupDistributionChart.vue'
import EndpointDistributionChart from '@/components/charts/EndpointDistributionChart.vue'
import TokenUsageTrend from '@/components/charts/TokenUsageTrend.vue'
import TeamMemberUsageCharts from '@/components/charts/TeamMemberUsageCharts.vue'
import Icon from '@/components/icons/Icon.vue'
import UsageExportDialog from '@/components/usage/UsageExportDialog.vue'
import UserErrorRequestsTable from '@/components/user/UserErrorRequestsTable.vue'
import { normalizeTablePageSize } from '@/utils/tablePreferences'
import { useUsageExportIndicator } from '@/composables/useUsageExportIndicator'
import { isTeamMissingError } from '@/utils/apiError'
import {
  formatLocalDate,
  getGranularityForRange,
  isDateOnlyRangeValue,
  isRollingRangePreset,
  rangeEndpointToRFC3339,
  resolveRollingRange,
  type RollingRangePreset,
} from '@/utils/dateRange'
import { requestTypeToLegacyStream } from '@/utils/usageRequestType'
import type {
  EndpointStat,
  GroupStat,
  ModelStat,
  TrendDataPoint,
  UsageLog,
  UsageQueryParams,
  UsageRequestType,
  UsageStatsResponse,
  UserErrorRequest,
} from '@/api/usage.types'
import type { Column } from '@/components/common/table/types'
import type { UsageExportFilterLabel } from '@/types/ui'
import { COMMON_ERROR_STATUS_CODES } from '@/utils/errorBadges'

// UsageView.vue loads personal and team usage with summaries, charts, error records, and
// background CSV exports. Nullable selector values are normalized before querying, and
// request-ID searches omit date limits while skipping distribution queries. Team owners
// receive the member column and aggregate member history.
//
// Usage lists cancel superseded requests, and statistics loaders compare request sequences
// before publishing results. Error retrieval checks the public visibility setting before
// sending, with separate pagination and preferences. Locale refresh reloads visible errors
// or clears inactive rows for the next visit. Export opens UsageExportDialog with inherited
// date bounds and filter chips, while browser column preferences remain separate from
// administrator settings.

// Translation and application notifications provide labels and request feedback for usage
// records, filters, and export actions.
const { t } = useI18n()
const appStore = useAppStore()

// DistributionMetric selects token count or actual charge for distribution charts.
type DistributionMetric = 'tokens' | 'actual_cost'
// EndpointSource selects normalized inbound, upstream, or raw-path endpoint statistics.
type EndpointSource = 'inbound' | 'upstream' | 'path'

// Usage display state stores the current summary and page separately from trend and
// distribution responses used by charts.
const usageStats = ref<UsageStatsResponse | null>(null)
// The summary scope identifies the filters that own the displayed numeric totals.
let usageStatsScope = ''
const usageLogs = ref<UsageLog[]>([])
const trendData = ref<TrendDataPoint[]>([])
const requestedModelStats = ref<ModelStat[]>([])
const groupStats = ref<GroupStat[]>([])
const inboundEndpointStats = ref<EndpointStat[]>([])
const upstreamEndpointStats = ref<EndpointStat[]>([])
const endpointPathStats = ref<EndpointStat[]>([])
// Team display state retains current membership, fetched members, and aggregate series used
// by the owner-only member usage charts.
const teamContext = ref<TeamContext | null>(null)
const teamMembers = ref<TeamMembership[]>([])
const teamMemberSeries = ref<
  Array<{
    userID: number // member actor user identifier
    label: string // member display name
    summary: TeamUsageSummary // aggregate member usage summary
  }>
>([])

// Loading flags distinguish the records table and chart requests so each section can render
// its own progress while showExportDialog coordinates background CSV export tasks.
const loading = ref(false)
const chartsLoading = ref(false)
const modelStatsLoading = ref(false)
const endpointStatsLoading = ref(true)
const teamChartsLoading = ref(false)
const showExportDialog = ref(false)
const { activeExportCount, handleDialogTasksChanged, handleDialogActiveIdsChanged } =
  useUsageExportIndicator('user', showExportDialog)
// Error request state owns separate paging, sort, filters, loading, and totals so switching
// tabs does not reuse usage pagination.
const errorRows = ref<UserErrorRequest[]>([])
const errorLoading = ref(false)
const errorPage = ref(1)
const errorPageSize = ref(20)
const errorSortBy = ref('created_at')
const errorSortOrder = ref<'asc' | 'desc'>('desc')
const errorTotal = ref(0)
const errorFilter = ref<{
  // model stores null or empty text for an unfiltered model; query builders omit that value
  // before requesting records.
  model: string | null
  category: string // selected backend error category
  // api_key_id stores null for the unfiltered selector; request builders turn null into an
  // omitted API predicate.
  api_key_id: number | null
  status_code: number | null // optional error HTTP status
}>({
  model: '',
  category: '',
  api_key_id: null,
  status_code: null,
})
// activeFilterCount counts nonempty filters for the selected tab and includes the shared
// request identifier when counting error predicates.
const activeFilterCount = computed(() => {
  const source = activeTab.value === 'errors' ? errorFilter.value : filters.value
  const count = Object.entries(source).filter(
    ([key, value]) =>
      !['start_date', 'end_date'].includes(key) &&
      value !== null &&
      value !== undefined &&
      String(value) !== '',
  ).length
  return activeTab.value === 'errors' && filters.value.request_id ? count + 1 : count
})

// errorKeyOptions uses the same loaded personal and team key identities while providing an
// unfiltered error-list choice.
const errorKeyOptions = computed<SelectOption[]>(() => [
  { value: null, label: t('usage.errors.allKeys') },
  ...apiKeys.value.map((k) => ({ value: k.id, label: k.name })),
])

// errorModelOptions deduplicates model names observed in current error rows; the selector
// also permits arbitrary text for server matching.
const errorModelOptions = computed<SelectOption[]>(() => {
  const seen = new Set<string>()
  const opts: SelectOption[] = []
  for (const r of errorRows.value) {
    if (r.model && !seen.has(r.model)) {
      seen.add(r.model)
      opts.push({ value: r.model, label: r.model })
    }
  }
  return opts
})

// errorCategoryCodes lists queryable server error categories used to build translated
// filter options for the error tab.
const errorCategoryCodes = [
  'auth',
  'rate_limit',
  'quota',
  'invalid_request',
  'service_unavailable',
  'upstream',
  'internal',
  'cyber',
]

// errorCategoryOptions translates queryable error categories and supplies the empty string
// that clears the selected category predicate.
const errorCategoryOptions = computed<SelectOption[]>(() =>
  withOptionIcons(
    [
      { value: '', label: t('usage.errors.allCategories') },
      ...errorCategoryCodes.map((c) => ({ value: c, label: t('usage.errors.categories.' + c) })),
    ],
    ERROR_CATEGORY_ICONS,
  ),
)

// errorStatusOptions includes HTTP 200 for in-band stream errors alongside common status
// codes shared with administrator filters, keeping codes selectable across pages.
const errorStatusOptions = computed<SelectOption[]>(() => [
  { value: null, label: t('usage.errors.allStatuses') },
  { value: 200, label: '200' },
  ...COMMON_ERROR_STATUS_CODES.map((c) => ({ value: c, label: String(c) })),
])

// applyErrorFilters resets error pagination before loading the selected predicates.
const applyErrorFilters = () => {
  errorPage.value = 1
  void loadErrors()
}

// abortController owns the latest usage-list request; sequence counters independently
// identify current statistics and chart requests.
let abortController: AbortController | null = null
let chartReqSeq = 0
let statsReqSeq = 0
let modelStatsReqSeq = 0
let teamStatsReqSeq = 0

// defaultDate initializes both endpoints to the same browser-local calendar day,
// so the initial records and charts cover today.
const defaultDate = formatLocalDate(new Date())
// Date state supplies the selected range to filters and tracks any active rolling window
// so manual refreshes resample from now while paging and sorting keep stable bounds.
const startDate = ref(defaultDate)
const endDate = ref(defaultDate)
const activeRollingPreset = ref<RollingRangePreset | null>(null)
// granularity selects hourly or daily trend buckets, while distribution selectors choose
// the displayed metric and endpoint source.
const granularity = ref<'day' | 'hour'>(getGranularityForRange(startDate.value, endDate.value))

// Distribution selectors keep model, group, and endpoint metrics independent while
// activeTab selects usage records or errors.
const modelDistributionMetric = ref<DistributionMetric>('tokens')
const groupDistributionMetric = ref<DistributionMetric>('tokens')
const endpointDistributionMetric = ref<DistributionMetric>('tokens')
const endpointDistributionSource = ref<EndpointSource>('inbound')
const activeTab = ref<'usage' | 'errors'>('usage')
// errorViewEnabled requires the public error-visibility setting to be true; a missing
// setting keeps error requests disabled.
const errorViewEnabled = computed(
  () => appStore.cachedPublicSettings?.allow_user_view_error_requests ?? false,
)

// UsageFilterState retains null for unselected dropdown values until normalizedFilters
// removes empty query predicates.
type UsageFilterState = Omit<
  UsageQueryParams,
  'api_key_id' | 'group_id' | 'model' | 'request_type'
> & {
  // api_key_id stores null for the unfiltered selector; request builders turn null into an
  // omitted API predicate.
  api_key_id: number | null
  // group_id stores null for the unfiltered selector and becomes undefined when
  // normalizedFilters prepares API query values.
  group_id: number | null
  // model stores null or empty text for an unfiltered model; query builders omit that value
  // before requesting records.
  model: string | null
  // request_type stores null for all modes; normalizedFilters removes null and derives
  // compatible legacy stream values for selected modes.
  request_type: UsageRequestType | null
}

// filters owns the mutable usage query selection; page changes combine these values with
// sorting and paging, while background exports inherit active predicates.
const filters = ref<UsageFilterState>({
  start_date: startDate.value,
  end_date: endDate.value,
  api_key_id: null,
  group_id: null,
  model: null,
  request_type: null,
  billing_type: null,
  billing_mode: null,
  native_compaction_v2: null,
})

// pagination holds the current one-based page, configured page size, and most recently
// returned matching-record total.
const pagination = reactive({
  page: 1,
  page_size: normalizeTablePageSize(),
  total: 0,
})
// sortState holds the server sort column and direction used by displayed usage pages.
const sortState = reactive({
  sort_by: 'created_at',
  sort_order: 'desc' as 'asc' | 'desc',
})

// granularityOptions supplies translated daily and hourly choices for the trend chart
// bucket-size selector in this page.
const granularityOptions = computed<SelectOption[]>(() => [
  { value: 'day', label: t('admin.dashboard.day') },
  { value: 'hour', label: t('admin.dashboard.hour') },
])
// requestTypeOptions lists canonical usage request modes plus the null selection that
// clears mode filtering in the query.
const requestTypeOptions = computed<SelectOption[]>(() =>
  withOptionIcons(
    [
      { value: null, label: t('admin.usage.allTypes') },
      { value: 'ws_v2', label: t('usage.ws') },
      { value: 'live', label: t('usage.live') },
      { value: 'stream', label: t('usage.stream') },
      { value: 'sync', label: t('usage.sync') },
    ],
    REQUEST_TYPE_ICONS,
  ),
)
// billingTypeOptions distinguishes balance and subscription usage while retaining null for
// the unfiltered dropdown selection.
const billingTypeOptions = computed<SelectOption[]>(() =>
  withOptionIcons(
    [
      { value: null, label: t('admin.usage.allBillingTypes') },
      { value: 0, label: t('admin.usage.billingTypeBalance') },
      { value: 1, label: t('admin.usage.billingTypeSubscription') },
    ],
    BILLING_TYPE_ICONS,
  ),
)
// billingModeOptions supplies translated token, per-request, image, and video choices for
// the shared usage filter controls.
const billingModeOptions = computed<SelectOption[]>(() =>
  withOptionIcons(
    [
      { value: null, label: t('admin.usage.allBillingModes') },
      { value: 'token', label: t('admin.usage.billingModeToken') },
      { value: 'per_request', label: t('admin.usage.billingModePerRequest') },
      { value: 'image', label: t('admin.usage.billingModeImage') },
      { value: 'video', label: t('admin.usage.billingModeVideo') },
    ],
    BILLING_MODE_ICONS,
  ),
)
// compactionOptions distinguishes native and legacy compaction and supplies a null choice
// for requests without that predicate.
const compactionOptions = computed<SelectOption[]>(() =>
  withOptionIcons(
    [
      { value: null, label: t('usage.allCompactions') },
      { value: true, label: t('usage.nativeCompactionV2') },
      { value: false, label: t('usage.legacyCompaction') },
    ],
    COMPACTION_ICONS,
  ),
)

// UsageKeyOption keeps key identity and name for the usage selectors.
type UsageKeyOption = Pick<TeamAPIKey, 'id' | 'name'>
// UsageGroupOption keeps group identity, display name, and display brand for usage
// selectors; the brand draws the group's filter-row icon.
type UsageGroupOption = {
  id: number // selector record numeric identity
  name: string // selector option display name
  brand?: string // group badge brand, absent for team key groups
}
// Filter option state combines available personal and team keys, their groups, and model
// names accumulated from statistics.
const apiKeys = ref<UsageKeyOption[]>([])
const groups = ref<UsageGroupOption[]>([])
const modelOptionValues = ref<string[]>([])
// isTeamOwner enables member attribution and member charts when the current team membership
// carries the owner role.
const isTeamOwner = computed(() => teamContext.value?.membership.role === 'owner')

// apiKeyOptions prepends the unfiltered selection to the merged personal and team key
// choices for the usage selector.
const apiKeyOptions = computed<SelectOption[]>(() => [
  { value: null, label: t('usage.allApiKeys') },
  ...apiKeys.value.map((key) => ({ value: key.id, label: key.name })),
])
// groupOptions prepends the unfiltered selection to available personal and team group
// choices using their loaded display names and brands.
const groupOptions = computed<SelectOption[]>(() => [
  { value: null, label: t('admin.usage.allGroups') },
  ...groups.value.map((group) => ({ value: group.id, label: group.name, brand: group.brand })),
])
// modelOptions prepends the unfiltered selection to accumulated model names while
// preserving the selected model after later refreshes.
const modelOptions = computed<SelectOption[]>(() => [
  { value: null, label: t('admin.usage.allModels') },
  ...modelOptionValues.value.map((model) => ({ value: model, label: model })),
])

// normalizedFilters converts UI null selections to omitted query values and resolves
// compatible stream mode. Request-ID queries remove dates, while ordinary queries use the
// currently displayed date range.
const normalizedFilters = computed<UsageQueryParams>(() => {
  const requestType = filters.value.request_type
  // Translate canonical request mode through the shared compatibility map; modes without a
  // legacy stream equivalent omit that older predicate.
  const legacyStream = requestType ? requestTypeToLegacyStream(requestType) : filters.value.stream
  return {
    ...filters.value,
    api_key_id: filters.value.api_key_id ?? undefined,
    group_id: filters.value.group_id ?? undefined,
    model: filters.value.model || undefined,
    request_type: requestType ?? undefined,
    start_date: filters.value.request_id ? undefined : startDate.value,
    end_date: filters.value.request_id ? undefined : endDate.value,
    stream: legacyStream === null ? undefined : legacyStream,
  }
})

// buildUsageListParams combines pagination, normalized filters, and the current server
// sort for the displayed usage record table.
const buildUsageListParams = (page: number, pageSize: number): UsageQueryParams => ({
  page,
  page_size: pageSize,
  ...normalizedFilters.value,
  sort_by: sortState.sort_by,
  sort_order: sortState.sort_order,
})

// loadLogs replaces the usage page using the current filters and sort order. Starting a new
// load aborts the previous controller before installing a new owner for the loading flag.
//
// A response publishes rows and total only while its signal remains active. Finalization
// checks controller identity so a superseded request cannot hide the loading indicator of a
// newer request. The error path retains previously displayed rows, with cancellation and
// ordinary failures handled by the page's notification policy.
const loadLogs = async () => {
  // Abort the previous list owner before installing the new controller so late completion
  // can identify that it no longer owns publication.
  abortController?.abort()
  const controller = new AbortController()
  abortController = controller
  loading.value = true
  try {
    const res = await usageAPI.query(buildUsageListParams(pagination.page, pagination.page_size), {
      signal: controller.signal,
    })
    if (!controller.signal.aborted) {
      usageLogs.value = res.items
      pagination.total = res.total
    }
  } catch (error: any) {
    // AbortError and client cancellation codes identify superseded work; other failures
    // notify the user while retaining the previously displayed usage records.
    if (error?.name !== 'AbortError' && error?.code !== 'ERR_CANCELED') {
      appStore.showError(t('usage.failedToLoad'))
    }
  } finally {
    if (abortController === controller) loading.value = false
  }
}

// loadStats retrieves the user summary and endpoint totals under normalized filters. Each
// invocation advances a sequence before awaiting the API so only the latest requested
// summary can publish results.
//
// Current success replaces summary and inbound endpoint counts, clearing unsupported
// upstream and raw-path arrays. Current failure clears endpoint arrays and retains the
// earlier summary only when its filtered scope matches. The same sequence protects the loading flag, preventing a late
// completion from ending progress for a newer summary request.
const loadStats = async () => {
  // Capture summary ownership before fetching so current statistics and
  // endpoint arrays publish together, with loading cleanup under the same
  // generation.
  const seq = ++statsReqSeq
  const params = normalizedFilters.value
  const scope = JSON.stringify(params)
  if (scope !== usageStatsScope) usageStats.value = null
  endpointStatsLoading.value = true
  try {
    const stats = await usageAPI.getStats(params)
    if (seq !== statsReqSeq) return
    usageStatsScope = scope
    usageStats.value = stats
    inboundEndpointStats.value = stats.endpoints || []
    upstreamEndpointStats.value = []
    endpointPathStats.value = []
  } catch (error) {
    // Only the active request clears charts when it fails; a matching summary
    // remains available because its totals came from the same queried filters.
    if (seq !== statsReqSeq) return
    console.error('Failed to load usage stats:', error)
    inboundEndpointStats.value = []
    upstreamEndpointStats.value = []
    endpointPathStats.value = []
  } finally {
    if (seq === statsReqSeq) endpointStatsLoading.value = false
  }
}

// loadModelStats retrieves requested-model statistics unless a request identifier is
// selected. It advances the model sequence before fetching and preserves displayed
// statistics until the current response settles.
//
// Success replaces model rows and merges their names into filter choices only when its
// sequence remains current. Failure clears rows under the same condition, and finalization
// likewise checks ownership before releasing progress. A superseded response therefore
// cannot overwrite the currently selected filter's model chart or option accumulation.
const loadModelStats = async () => {
  if (filters.value.request_id?.trim()) return
  // Capture model ownership before fetching so a superseded response cannot
  // publish rows, extend filter choices, or clear newer loading state.
  const seq = ++modelStatsReqSeq
  modelStatsLoading.value = true
  try {
    const response = await usageAPI.getDashboardModels({
      ...normalizedFilters.value,
      model_source: 'requested',
    })
    if (seq !== modelStatsReqSeq) return
    requestedModelStats.value = response.models || []
    refreshModelOptions(response.models || [])
  } catch (error) {
    // Only the newest failed model request clears its rows, while accumulated model
    // choices remain available for selecting another filter.
    if (seq !== modelStatsReqSeq) return
    console.error('Failed to load model stats:', error)
    requestedModelStats.value = []
  } finally {
    if (seq === modelStatsReqSeq) modelStatsLoading.value = false
  }
}

// loadChartData fetches trend and group distributions under normalized filters unless
// request-ID mode hides charts. Model statistics are excluded because their separate loader
// owns that data and its options.
//
// Each request captures a sequence and compares it before publishing success, clearing rows
// after failure, or releasing progress. This makes the most recently started chart request
// authoritative when filters change during retrieval. Current failures clear both chart
// arrays; superseded failures leave the newer selection untouched.
const loadChartData = async () => {
  if (filters.value.request_id?.trim()) return
  // Capture chart ownership before fetching so trend and group arrays publish
  // for the same current request that releases loading.
  const seq = ++chartReqSeq
  chartsLoading.value = true
  try {
    const snapshot = await usageAPI.getDashboardSnapshotV2({
      ...normalizedFilters.value,
      granularity: granularity.value,
      include_trend: true,
      include_model_stats: false,
      include_group_stats: true,
    })
    if (seq !== chartReqSeq) return
    trendData.value = snapshot.trend || []
    groupStats.value = snapshot.groups || []
  } catch (error) {
    // Clear trend and group arrays only for the current failed request so older failures
    // cannot erase a newer chart response.
    if (seq !== chartReqSeq) return
    console.error('Failed to load chart data:', error)
    trendData.value = []
    groupStats.value = []
  } finally {
    if (seq === chartReqSeq) chartsLoading.value = false
  }
}

// refreshModelOptions merges observed model names with existing choices and the current
// selection. Sorting a new set retains selected or previously observed names even when a
// filtered response omits them.
const refreshModelOptions = (models: ModelStat[]) => {
  const current = filters.value.model
  const set = new Set(modelOptionValues.value)
  models.forEach((item) => {
    if (item.model) set.add(item.model)
  })
  if (current) set.add(current)
  modelOptionValues.value = Array.from(set).sort()
}

// applyFilters resets usage pagination and refreshes records, summaries, distributions, and
// owner member charts. It also resets error rows, loading immediately only when the error
// tab is active and permitted.
const applyFilters = () => {
  pagination.page = 1
  void loadLogs()
  void loadStats()
  void loadModelStats()
  void loadChartData()
  void loadTeamMemberUsage()
  resetErrorRows()
}

// resetCurrentFilters clears predicates belonging to the current tab while retaining the
// selected dates. Clearing a shared request identifier also reapplies usage filters so
// previously skipped charts can reload.
const resetCurrentFilters = () => {
  if (activeTab.value === 'errors') {
    errorFilter.value = { model: '', category: '', api_key_id: null, status_code: null }
    if (filters.value.request_id) {
      filters.value.request_id = undefined
      applyFilters()
      return
    }
    applyErrorFilters()
    return
  }
  filters.value = {
    ...filters.value,
    request_id: undefined,
    api_key_id: null,
    group_id: null,
    model: null,
    request_type: null,
    billing_type: null,
    billing_mode: null,
    native_compaction_v2: null,
  }
  applyFilters()
}

// refreshData resamples an active rolling preset, then reloads usage records and statistics
// under the current selection. It also requests owner member charts and active error rows;
// each loader owns its visibility guard and completion state.
const refreshData = () => {
  if (activeRollingPreset.value) {
    const refreshed = resolveRollingRange(activeRollingPreset.value)
    startDate.value = refreshed.startDate
    endDate.value = refreshed.endDate
    filters.value.start_date = refreshed.startDate
    filters.value.end_date = refreshed.endDate
  }
  void loadLogs()
  void loadStats()
  void loadModelStats()
  void loadChartData()
  void loadTeamMemberUsage()
  if (activeTab.value === 'errors') void loadErrors()
}

// onDateRangeChange synchronizes the displayed dates with query filters, tracks whether a
// rolling preset is active, and chooses trend granularity. It then applies filters,
// resetting record pagination before dependent usage requests start using the new range.
const onDateRangeChange = (range: {
  startDate: string // beginning local date or timestamp
  endDate: string // ending local date or timestamp
  preset: string | null // optional date preset identifier
}) => {
  activeRollingPreset.value = isRollingRangePreset(range.preset) ? range.preset : null
  startDate.value = range.startDate
  endDate.value = range.endDate
  filters.value.start_date = range.startDate
  filters.value.end_date = range.endDate
  granularity.value = getGranularityForRange(range.startDate, range.endDate)
  applyFilters()
}

// handlePageChange selects a usage page and reloads its records.
const handlePageChange = (page: number) => {
  pagination.page = page
  void loadLogs()
}

// handlePageSizeChange updates the record count and reloads the first page. Resetting
// pagination prevents an old page index from pointing beyond the newly sized sequence of
// usage pages.
const handlePageSizeChange = (pageSize: number) => {
  pagination.page_size = pageSize
  pagination.page = 1
  void loadLogs()
}

// handleSort stores the requested server ordering and reloads page one. Returning to the
// first page gives the selected ordering a consistent starting point for the usage table.
const handleSort = (key: string, order: 'asc' | 'desc') => {
  sortState.sort_by = key
  sortState.sort_order = order
  pagination.page = 1
  void loadLogs()
}

// handleIpGeoBatchFailed reports the shared batch IP lookup failure notification.
const handleIpGeoBatchFailed = () => {
  appStore.showError(t('usage.ipGeo.batchFailed'))
}

// openExportDialog opens the background CSV export panel with inherited date bounds and
// active filter chips.
const openExportDialog = () => {
  showExportDialog.value = true
}

// exportFilterLabels summarizes active usage predicates into human-readable chips for
// UsageExportDialog, preserving zero-valued balance billing and false-valued compaction.
const exportFilterLabels = computed<UsageExportFilterLabel[]>(() => {
  const chips: UsageExportFilterLabel[] = []
  const current = filters.value

  if (typeof current.request_id === 'string' && current.request_id.trim() !== '') {
    chips.push({
      key: 'request_id',
      label: t('requests.id'),
      value: current.request_id.trim(),
    })
  }
  if (typeof current.api_key_id === 'number' && current.api_key_id > 0) {
    const keyName = apiKeys.value.find((item) => item.id === current.api_key_id)?.name
    chips.push({
      key: 'api_key_id',
      label: t('usage.apiKeyFilter'),
      value: keyName || `#${current.api_key_id}`,
    })
  }
  if (typeof current.model === 'string' && current.model.trim() !== '') {
    chips.push({
      key: 'model',
      label: t('usage.model'),
      value: current.model.trim(),
    })
  }
  if (typeof current.group_id === 'number' && current.group_id > 0) {
    const groupName = groups.value.find((item) => item.id === current.group_id)?.name
    chips.push({
      key: 'group_id',
      label: t('admin.usage.group'),
      value: groupName || `#${current.group_id}`,
    })
  }
  if (typeof current.request_type === 'string' && current.request_type.trim() !== '') {
    const typeLabel = requestTypeOptions.value.find(
      (item) => item.value === current.request_type,
    )?.label
    chips.push({
      key: 'request_type',
      label: t('usage.type'),
      value: typeLabel || current.request_type,
    })
  }
  if (typeof current.billing_type === 'number' && !Number.isNaN(current.billing_type)) {
    const billingLabel = billingTypeOptions.value.find(
      (item) => item.value === current.billing_type,
    )?.label
    chips.push({
      key: 'billing_type',
      label: t('admin.usage.billingType'),
      value: billingLabel || String(current.billing_type),
    })
  }
  if (typeof current.billing_mode === 'string' && current.billing_mode.trim() !== '') {
    const modeLabel = billingModeOptions.value.find(
      (item) => item.value === current.billing_mode,
    )?.label
    chips.push({
      key: 'billing_mode',
      label: t('admin.usage.billingMode'),
      value: modeLabel || current.billing_mode,
    })
  }
  if (typeof current.native_compaction_v2 === 'boolean') {
    const compactionLabel = compactionOptions.value.find(
      (item) => item.value === current.native_compaction_v2,
    )?.label
    chips.push({
      key: 'native_compaction_v2',
      label: t('usage.compactionFilter'),
      value: compactionLabel || String(current.native_compaction_v2),
    })
  }

  return chips
})

// Usage column constants define mandatory fields, default hidden choices, and the browser
// storage namespace for saved preferences.
const ALWAYS_VISIBLE = ['created_at']
const DEFAULT_HIDDEN_COLUMNS = ['user_agent']
const HIDDEN_COLUMNS_KEY = 'user-usage-hidden-columns'

// allColumns supplies the canonical translated usage column order before mandatory and
// saved visibility choices are applied.
const allColumns = computed<Column[]>(() => [
  ...(isTeamOwner.value
    ? [{ key: 'user', label: t('team.member'), sortable: false, class: 'w-36 min-w-36 max-w-36' }]
    : []),
  { key: 'api_key', label: t('usage.apiKeyFilter'), sortable: false },
  { key: 'model', label: t('usage.model'), sortable: true },
  { key: 'reasoning_effort', label: t('usage.reasoningEffort'), sortable: false },
  { key: 'endpoint', label: t('usage.endpoint'), sortable: false },
  { key: 'ip_address', label: 'IP', sortable: false },
  { key: 'group', label: t('admin.usage.group'), sortable: false },
  { key: 'stream', label: t('usage.type'), sortable: false },
  { key: 'billing_mode', label: t('admin.usage.billingMode'), sortable: false },
  { key: 'tokens', label: t('usage.tokens'), sortable: false },
  { key: 'cost', label: t('usage.cost'), sortable: false },
  { key: 'latency', label: t('usage.latency'), sortable: false },
  { key: 'tps', label: t('usage.tps'), sortable: false },
  { key: 'created_at', label: t('usage.time'), sortable: true },
  { key: 'request_id', label: t('requests.id'), sortable: false },
  { key: 'user_agent', label: t('usage.userAgent'), sortable: false },
])

// Usage visibility state keeps a mutable hidden-key set and derives the optional controls
// and displayed column definitions.
const hiddenColumns = reactive<Set<string>>(new Set())
const toggleableColumns = computed(() =>
  allColumns.value.filter((col) => !ALWAYS_VISIBLE.includes(col.key)),
)
const visibleColumns = computed(() =>
  allColumns.value.filter((col) => ALWAYS_VISIBLE.includes(col.key) || !hiddenColumns.has(col.key)),
)
// isColumnVisible reports whether a column key is absent from saved hidden choices.
const isColumnVisible = (key: string) => !hiddenColumns.has(key)
// toggleColumn flips a usage column in memory before persisting the hidden set. Storage
// failures propagate from this action, while the current reactive selection has already
// been updated.
const toggleColumn = (key: string) => {
  if (hiddenColumns.has(key)) hiddenColumns.delete(key)
  else hiddenColumns.add(key)
  // Update reactive visibility before writing the browser preference so the current table
  // reflects the choice even if persistence throws.
  localStorage.setItem(HIDDEN_COLUMNS_KEY, JSON.stringify([...hiddenColumns]))
}
// loadSavedColumns restores user usage hidden columns from browser storage. Missing
// preferences or parsing failures use the default hidden set so the table can render
// despite unavailable saved preferences.
const loadSavedColumns = () => {
  try {
    const saved = localStorage.getItem(HIDDEN_COLUMNS_KEY)
    const values = saved ? (JSON.parse(saved) as string[]) : DEFAULT_HIDDEN_COLUMNS
    values.forEach((key) => hiddenColumns.add(key))
  } catch {
    // Use the default usage hidden set if browser preferences are inaccessible or
    // malformed so the table can initialize its column controls.
    DEFAULT_HIDDEN_COLUMNS.forEach((key) => hiddenColumns.add(key))
  }
}

// Error column constants define mandatory detail fields and a separate browser preference
// namespace from the usage table.
const ERR_ALWAYS_VISIBLE = ['status', 'created_at']
const ERR_DEFAULT_HIDDEN_COLUMNS = ['user_agent']
const ERR_HIDDEN_COLUMNS_KEY = 'user-usage-error-hidden-columns'

// errAllColumns supplies settings keys in the order understood by the error table that
// renders these records.
const errAllColumns = computed<Column[]>(() => [
  { key: 'key_name', label: t('usage.errors.keyName') },
  { key: 'model', label: t('usage.errors.model') },
  { key: 'endpoint', label: t('usage.errors.endpoint') },
  { key: 'client_ip', label: 'IP' },
  { key: 'group', label: t('admin.usage.group') },
  { key: 'type', label: t('usage.type') },
  { key: 'platform', label: t('usage.errors.platform') },
  { key: 'category', label: t('usage.errors.category') },
  { key: 'status', label: t('usage.errors.status') },
  { key: 'message', label: t('usage.errors.message') },
  { key: 'created_at', label: t('usage.errors.time') },
  { key: 'request_id', label: t('requests.id') },
  { key: 'user_agent', label: t('usage.userAgent') },
])

// Error visibility state stores its own hidden-key set so changing error columns does not
// alter usage-table preferences.
const errHiddenColumns = reactive<Set<string>>(new Set())
const errToggleableColumns = computed(() =>
  errAllColumns.value.filter((col) => !ERR_ALWAYS_VISIBLE.includes(col.key)),
)
const errVisibleColumnKeys = computed(() =>
  errAllColumns.value
    .filter((col) => ERR_ALWAYS_VISIBLE.includes(col.key) || !errHiddenColumns.has(col.key))
    .map((col) => col.key),
)
// isErrColumnVisible reports whether an error column is absent from hidden preferences.
const isErrColumnVisible = (key: string) => !errHiddenColumns.has(key)
// toggleErrColumn flips an error column in memory before persisting its hidden set. The
// separate storage key keeps these choices independent of usage columns; write failures
// propagate to the caller.
const toggleErrColumn = (key: string) => {
  if (errHiddenColumns.has(key)) errHiddenColumns.delete(key)
  else errHiddenColumns.add(key)
  // Persist error visibility under its own key after mutating the reactive set so usage-
  // column preferences remain independently owned.
  localStorage.setItem(ERR_HIDDEN_COLUMNS_KEY, JSON.stringify([...errHiddenColumns]))
}
// loadSavedErrColumns restores the separate error hidden-column preferences from browser
// storage. Missing values or parsing failures add the error defaults so the error tab can
// render with its normal selection.
const loadSavedErrColumns = () => {
  try {
    const saved = localStorage.getItem(ERR_HIDDEN_COLUMNS_KEY)
    const values = saved ? (JSON.parse(saved) as string[]) : ERR_DEFAULT_HIDDEN_COLUMNS
    values.forEach((key) => errHiddenColumns.add(key))
  } catch {
    // Use the separate error defaults when browser preferences are inaccessible or
    // malformed, leaving usage-column preferences independently owned.
    ERR_DEFAULT_HIDDEN_COLUMNS.forEach((key) => errHiddenColumns.add(key))
  }
}

// currentToggleableColumns selects the current tab's column controls while each table
// retains its own saved visibility state.
const currentToggleableColumns = computed(() =>
  activeTab.value === 'errors' ? errToggleableColumns.value : toggleableColumns.value,
)
// isCurrentColumnVisible checks the active tab's hidden set for the requested key.
const isCurrentColumnVisible = (key: string) =>
  activeTab.value === 'errors' ? isErrColumnVisible(key) : isColumnVisible(key)
// toggleCurrentColumn routes a visibility change to the selected tab's preference updater.
const toggleCurrentColumn = (key: string) => {
  if (activeTab.value === 'errors') toggleErrColumn(key)
  else toggleColumn(key)
}

// Column menu state owns the dropdown visibility, container for outside-click dismissal,
// and viewport-clamped horizontal style.
const showColumnDropdown = ref(false)
const columnDropdownRef = ref<HTMLElement | null>(null)
const { panelStyle: columnPanelStyle } = useAnchoredPanel(columnDropdownRef, showColumnDropdown, {
  widthRem: 12,
})
// handleColumnClickOutside closes the column menu when a document click lands outside its
// container. A missing container leaves visibility untouched, allowing the handler to run
// during mount transitions.
const handleColumnClickOutside = (event: MouseEvent) => {
  if (columnDropdownRef.value && !columnDropdownRef.value.contains(event.target as HTMLElement)) {
    showColumnDropdown.value = false
  }
}

// filterOptionsReqSeq orders overlapping option refreshes so stale responses cannot overwrite
// newer personal and team candidate sets.
let filterOptionsReqSeq = 0

// ownerScopeKey encodes the active team and user identity for owner-only member charts.
// Non-owner memberships and missing teams return null so callers clear or reject stale
// member-usage responses across role, team, and account transitions.
const ownerScopeKey = (context: TeamContext | null): string | null =>
  context?.membership.role === 'owner' ? `${context.team.id}:${context.membership.user_id}` : null

// clearOwnerMemberState invalidates in-flight member-usage queries and clears owner-only
// member records and chart series. Callers invoke it whenever owner authority ends or
// switches teams or accounts so stale member data disappears even when other lookups fail.
const clearOwnerMemberState = () => {
  teamStatsReqSeq++
  teamChartsLoading.value = false
  teamMembers.value = []
  teamMemberSeries.value = []
}

// clearTeamOwnerState clears the active team context alongside owner-only member records.
// Invoking it also advances teamStatsReqSeq so pending member-usage responses cannot backfill.
const clearTeamOwnerState = () => {
  teamContext.value = null
  clearOwnerMemberState()
}

// observeTeamMembershipLoss starts a team endpoint request and clears owner state as soon as
// that individual call reports missing membership for the active option-refresh sequence. The
// original rejection still propagates so Promise.allSettled prioritizes unexpected 500 errors.
const observeTeamMembershipLoss = <T,>(seq: number, request: () => Promise<T>): Promise<T> => {
  let pending: Promise<T>
  try {
    pending = request()
  } catch (error) {
    // Convert synchronous mock or client throws into rejections so cleanup and allSettled share one path.
    pending = Promise.reject(error)
  }
  return pending.catch((error) => {
    if (isTeamMissingError(error) && seq === filterOptionsReqSeq) {
      // Clear owner columns and member-usage state immediately instead of waiting for the sibling request.
      clearTeamOwnerState()
    }
    throw error
  })
}

// loadTeamFilterData starts team identity discovery alongside personal option loads, then
// fetches team keys and owner membership lists concurrently after identity resolves.
//
// Sequence validation runs as soon as teamAPI.current settles so confirmed role demotions,
// team switches, or user changes immediately clear prior owner charts and invalidate older
// memberUsage requests. Each concurrent key and member request clears team and owner state
// the instant it reports missing membership, while Promise.allSettled still prioritizes any
// unexpected server failure across both outcomes.
const loadTeamFilterData = async (
  seq: number,
): Promise<{
  context: TeamContext | null // Active team membership context or null when absent.
  keys: TeamAPIKey[] // Visible team API keys.
  members: TeamMembership[] // Team membership list for owners.
}> => {
  let context: TeamContext
  try {
    context = await teamAPI.current()
  } catch (error) {
    // Absence of a team is expected for personal accounts; current sequences clear prior
    // owner state immediately while unexpected errors abort option publication.
    if (!isTeamMissingError(error)) throw error
    if (seq === filterOptionsReqSeq) {
      clearTeamOwnerState()
    }
    return { context: null, keys: [], members: [] }
  }

  // Publish confirmed identity transitions immediately for the active sequence so demotions
  // or switches to another team or user clear old owner charts before key/member lookups settle.
  if (seq === filterOptionsReqSeq) {
    const previousOwnerKey = ownerScopeKey(teamContext.value)
    const nextOwnerKey = ownerScopeKey(context)
    if (nextOwnerKey === null || (previousOwnerKey !== null && previousOwnerKey !== nextOwnerKey)) {
      clearOwnerMemberState()
    }
    teamContext.value = context
  } else {
    return { context: null, keys: [], members: [] }
  }

  const [keysOutcome, membersOutcome] = await Promise.allSettled([
    observeTeamMembershipLoss(seq, () => teamAPI.keys()),
    context.membership.role === 'owner'
      ? observeTeamMembershipLoss(seq, () => teamAPI.members())
      : Promise.resolve<TeamMembership[]>([]),
  ])

  // Prioritize unexpected server failures over missing-membership errors deterministically
  // regardless of whether keys or members rejected first.
  if (keysOutcome.status === 'rejected' && !isTeamMissingError(keysOutcome.reason)) {
    throw keysOutcome.reason
  }
  if (membersOutcome.status === 'rejected' && !isTeamMissingError(membersOutcome.reason)) {
    throw membersOutcome.reason
  }
  if (keysOutcome.status === 'rejected' || membersOutcome.status === 'rejected') {
    return { context: null, keys: [], members: [] }
  }

  return { context, keys: keysOutcome.value, members: membersOutcome.value }
}

// loadFilterOptions combines personal keys and groups with available team data. Personal
// lookups and team identity discovery start in parallel; team keys and owner membership
// records wait for team identity resolution, and missing team membership publishes personal
// choices alone.
//
// Keys and groups are deduplicated by numeric identity, and team-key group names augment
// personal group choices. Unexpected failures abort publication and leave previous state
// intact. After options publish, owner member usage loads through its scope-aware loader.
const loadFilterOptions = async () => {
  const seq = ++filterOptionsReqSeq
  try {
    const [personalKeys, availableGroups, teamData] = await Promise.all([
      keysAPI.list(1, 100, { scope: 'personal' }),
      userGroupsAPI.getAvailable('personal', undefined, false),
      loadTeamFilterData(seq),
    ])
    if (seq !== filterOptionsReqSeq) return
    teamContext.value = teamData.context
    teamMembers.value = teamData.members
    const uniqueKeys = new Map<number, UsageKeyOption>()
    for (const key of [...personalKeys.items, ...teamData.keys])
      uniqueKeys.set(key.id, { id: key.id, name: key.name })
    apiKeys.value = [...uniqueKeys.values()]
    const uniqueGroups = new Map<number, UsageGroupOption>()
    for (const group of availableGroups)
      uniqueGroups.set(group.id, {
        id: group.id,
        name: group.display_name || group.name,
        brand: group.display_brand,
      })
    for (const key of teamData.keys) {
      if (key.group_id && key.group_name)
        uniqueGroups.set(key.group_id, { id: key.group_id, name: key.group_name })
    }
    groups.value = [...uniqueGroups.values()]
    await loadTeamMemberUsage()
  } catch (error) {
    // Unexpected option-loading failure retains previously published choices; logging the
    // failure lets the rest of the usage page continue rendering.
    console.error('Failed to load usage filter options:', error)
  }
}

// loadTeamMemberUsage retrieves aggregate current and historical member usage for team
// owners. Request-ID selection skips the chart query, while a non-owner clears the
// displayed member series.
//
// Each eligible load advances a sequence before requesting the selected date range. Only
// the current sequence may publish mapped actor identities and summaries, clear rows after
// failure, or release progress. This keeps older date-range responses from replacing newer
// member history while preserving the backend's inclusion of departed members.
const loadTeamMemberUsage = async () => {
  if (filters.value.request_id?.trim()) return
  const targetOwnerKey = ownerScopeKey(teamContext.value)
  if (!targetOwnerKey) {
    clearOwnerMemberState()
    return
  }
  // Capture member request ownership and team/user scope before fetching so successful actor
  // rows and loading cleanup remain tied to the latest requested date range and team owner.
  const seq = ++teamStatsReqSeq
  teamChartsLoading.value = true
  try {
    // Keep date-only endpoints as calendar dates for the team calendar contract; serialize
    // timestamp endpoints as explicit-offset RFC3339 so browser and server timezones match.
    const fromParam = isDateOnlyRangeValue(startDate.value)
      ? startDate.value
      : (rangeEndpointToRFC3339(startDate.value) ?? startDate.value)
    const toParam = isDateOnlyRangeValue(endDate.value)
      ? endDate.value
      : (rangeEndpointToRFC3339(endDate.value) ?? endDate.value)
    const series = await teamAPI.memberUsage({
      from: fromParam,
      to: toParam,
    })
    if (seq !== teamStatsReqSeq || ownerScopeKey(teamContext.value) !== targetOwnerKey) return
    teamMemberSeries.value = series.map((member) => ({
      userID: member.actor_user_id,
      label: member.display_name,
      summary: member.summary,
    }))
  } catch (error) {
    // Only the newest failed member query clears the chart series so an old rejection
    // cannot erase later team history.
    if (seq !== teamStatsReqSeq || ownerScopeKey(teamContext.value) !== targetOwnerKey) return
    console.error('Failed to load team member usage charts:', error)
    teamMemberSeries.value = []
  } finally {
    if (seq === teamStatsReqSeq && ownerScopeKey(teamContext.value) === targetOwnerKey) {
      teamChartsLoading.value = false
    }
  }
}

// resetErrorRows returns error pagination to page one after shared filter changes. Active
// errors reload through the visibility guard, while inactive rows and totals clear for the
// next tab visit.
const resetErrorRows = () => {
  errorPage.value = 1
  if (activeTab.value === 'errors') {
    void loadErrors()
  } else {
    errorRows.value = []
    errorTotal.value = 0
  }
}

// loadErrors retrieves the current user error page only when the public visibility setting
// is enabled. Request-ID filtering omits dates, error-specific filters retain their own
// values, and failures keep earlier rows visible.
const loadErrors = async () => {
  if (!errorViewEnabled.value) return
  errorLoading.value = true
  try {
    const resp = await usageAPI.listMyErrorRequests({
      page: errorPage.value,
      page_size: errorPageSize.value,
      request_id: filters.value.request_id?.trim() || undefined,
      start_date: filters.value.request_id ? undefined : startDate.value,
      end_date: filters.value.request_id ? undefined : endDate.value,
      model: (errorFilter.value.model ?? '').trim() || undefined,
      category: errorFilter.value.category || undefined,
      api_key_id: errorFilter.value.api_key_id ?? undefined,
      status_code: errorFilter.value.status_code ?? undefined,
      sort_by: errorSortBy.value,
      sort_order: errorSortOrder.value,
    })
    errorRows.value = resp.items
    errorTotal.value = resp.total
  } catch (error) {
    // Keep the previous error records after retrieval fails and notify the user;
    // visibility permission was checked before starting this request.
    console.error('[UsageView] loadErrors failed:', error)
    appStore.showError(t('usage.errors.failedToLoad'))
  } finally {
    errorLoading.value = false
  }
}

// onErrorSort selects error ordering and reloads the first page.
const onErrorSort = (sortBy: string, sortOrder: 'asc' | 'desc') => {
  errorSortBy.value = sortBy
  errorSortOrder.value = sortOrder
  errorPage.value = 1
  void loadErrors()
}

// onErrorPage selects an error page and starts its retrieval.
const onErrorPage = (page: number) => {
  errorPage.value = page
  void loadErrors()
}

// onErrorPageSize changes error page size and reloads its first page.
const onErrorPageSize = (pageSize: number) => {
  errorPageSize.value = pageSize
  errorPage.value = 1
  void loadErrors()
}

// switchToErrors activates the error tab and loads when its rows are empty. The loader
// still checks the public visibility setting before sending any request for this
// interaction.
const switchToErrors = () => {
  activeTab.value = 'errors'
  if (errorRows.value.length === 0) void loadErrors()
}

onMounted(() => {
  loadSavedColumns()
  loadSavedErrColumns()
  // Register one document listener for this mounted page so clicks outside the column menu
  // can close its floating controls.
  document.addEventListener('click', handleColumnClickOutside)
  void loadFilterOptions()
  refreshData()
})

// Release page-owned request controllers and the outside-click listener when leaving this
// view so pending cancelable work cannot retain those resources.
onUnmounted(() => {
  abortController?.abort()
  document.removeEventListener('click', handleColumnClickOutside)
})

watch(endpointDistributionSource, () => {
  // The chart component selects its endpoint source from statistics already loaded by this page.
})
useLocaleRefresh(() => {
  const requests = [loadFilterOptions(), loadLogs()]
  if (activeTab.value === 'errors') {
    requests.push(loadErrors())
  } else {
    // Invalidate inactive error rows so reopening the tab fetches translated
    // messages after account language restoration or a manual language change.
    errorRows.value = []
    errorTotal.value = 0
  }
  return Promise.all(requests)
})
</script>
