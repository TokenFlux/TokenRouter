import { apiClient } from '../client'
import { executeIdempotent, IDEMPOTENCY_KEY_HEADER } from '../idempotency'
import type { AdminGroup, CreateGroupRequest, UpdateGroupRequest } from '@/api/groups.types'
import type { PaginatedResponse } from '@/api/common.types'

/**
 * groups.ts sends administrator group operations and coordinates idempotent
 * group duplication in the browser. List and summary requests return server
 * records, while the RPM view extracts only entries with an override from the
 * shared rate-multiplier response. Duplication is performed by the server so
 * configuration absent from list rows participates in the copy.
 *
 * An unresolved duplicate operation retains its key in memory and, when
 * available, sessionStorage through the shared idempotency module. The cache
 * key includes both administrator identity and source group, preventing retries
 * from borrowing another administrator's pending operation. Success and
 * deterministic 4xx rejections (excluding 408, 409, and 429) clear the pending
 * key; ambiguous failures retain it so retries reattach to any completed copy.
 * When identity cannot be read, each call uses an uncached operation key.
 */

/**
 * list lists all groups with pagination. Page defaults to 1, pageSize defaults
 * to 20; the caller may cancel through the supplied AbortSignal. The function
 * returns the data portion of the completed response.
 */
export async function list(
  page: number = 1,
  pageSize: number = 20,
  filters?: {
    status?: 'active' | 'inactive' // Current server-reported status.
    is_exclusive?: boolean // Recorded is exclusive.
    search?: string // Free-text search query.
    sort_by?: string // Requested sort column.
    sort_order?: 'asc' | 'desc' // Requested ordering direction.
  },
  options?: {
    signal?: AbortSignal // Caller-owned cancellation signal.
  },
): Promise<PaginatedResponse<AdminGroup>> {
  const { data } = await apiClient.get<PaginatedResponse<AdminGroup>>('/admin/groups', {
    params: {
      page,
      page_size: pageSize,
      ...filters,
    },
    signal: options?.signal,
  })
  return data
}

/**
 * getAll retrieves all active groups (without pagination) and returns the server
 * result.
 */
export async function getAll(): Promise<AdminGroup[]> {
  const { data } = await apiClient.get<AdminGroup[]>('/admin/groups/all')
  return data
}

/**
 * getAllIncludingInactive retrieves groups including disabled entries for
 * administrator filtering and binding.
 */
export async function getAllIncludingInactive(): Promise<AdminGroup[]> {
  const { data } = await apiClient.get<AdminGroup[]>('/admin/groups/all', {
    params: { include_inactive: true },
  })
  return data
}

/**
 * getModelsListCandidates retrieves model names available for a group's custom
 * model list. Pass zero while creating a group; a missing models collection is
 * returned as an empty list.
 */
export async function getModelsListCandidates(id: number): Promise<string[]> {
  const { data } = await apiClient.get<{
    models: string[] // Model identifier list.
  }>(`/admin/groups/${id}/models-list-candidates`)
  // Missing model candidates leave the group editor with an empty selection
  // list, while the rest of the creation or edit form remains usable.
  return data.models || []
}

/**
 * create creates new group and returns the server result.
 */
export async function create(groupData: CreateGroupRequest): Promise<AdminGroup> {
  const { data } = await apiClient.post<AdminGroup>('/admin/groups', groupData)
  return data
}

/**
 * duplicate requests a server-side group copy and returns the resulting group.
 * Operation keys are scoped to the current administrator and source group via
 * the shared idempotency module so retries reuse the same key after ambiguous
 * failures while success and deterministic 4xx rejections clear it.
 */
export async function duplicate(id: number): Promise<AdminGroup> {
  return executeIdempotent(
    {
      scope: 'admin:group-duplicate',
      keyPrefix: 'group-duplicate',
      operationKey: id,
    },
    async (idempotencyKey) => {
      const { data } = await apiClient.post<AdminGroup>(
        `/admin/groups/${id}/duplicate`,
        undefined,
        {
          headers: { [IDEMPOTENCY_KEY_HEADER]: idempotencyKey },
        },
      )
      return data
    },
  )
}

/**
 * update updates group and returns the server result.
 */
export async function update(id: number, updates: UpdateGroupRequest): Promise<AdminGroup> {
  const { data } = await apiClient.put<AdminGroup>(`/admin/groups/${id}`, updates)
  return data
}

/**
 * deleteGroup deletes group and returns the server result.
 */
export async function deleteGroup(id: number): Promise<{
  message: string // Server-provided result message.
}> {
  const { data } = await apiClient.delete<{
    message: string // Server-provided result message.
  }>(`/admin/groups/${id}`)
  return data
}

/**
 * GroupRateMultiplierEntry pairs user display data with optional group-specific
 * billing and RPM overrides.
 */
export interface GroupRateMultiplierEntry {
  user_id: number // Owning user identifier.
  user_name: string // Recorded user name.
  user_email: string // Recorded user email.
  user_notes: string // Recorded user notes.
  user_status: string // Recorded user status.
  rate_multiplier?: number | null // Configured billing multiplier.
  rpm_override?: number | null // Recorded rpm override.
}

/**
 * getGroupRateMultipliers retrieves rate multipliers for users in a group.
 */
export async function getGroupRateMultipliers(id: number): Promise<GroupRateMultiplierEntry[]> {
  const { data } = await apiClient.get<GroupRateMultiplierEntry[]>(
    `/admin/groups/${id}/rate-multipliers`,
  )
  return data
}

/**
 * updateSortOrder updates group sort orders and returns the server result.
 */
export async function updateSortOrder(
  updates: Array<{
    id: number // Record identifier value.
    sort_order: number // Display ordering position.
  }>,
): Promise<{
  message: string // Server-provided result message.
}> {
  const { data } = await apiClient.put<{
    message: string // Server-provided result message.
  }>('/admin/groups/sort-order', {
    updates,
  })
  return data
}

/**
 * batchSetGroupRateMultipliers updates user billing multipliers within the
 * selected group. The endpoint edits rate_multiplier values while retaining
 * existing RPM overrides, so callers can save price adjustments independently of
 * rate limits.
 */
export async function batchSetGroupRateMultipliers(
  id: number,
  entries: Array<{
    user_id: number // Owning user identifier.
    rate_multiplier: number // Configured billing multiplier.
  }>,
): Promise<{
  message: string // Server-provided result message.
}> {
  const { data } = await apiClient.put<{
    message: string // Server-provided result message.
  }>(`/admin/groups/${id}/rate-multipliers`, { entries })
  return data
}

/**
 * GroupRPMOverrideEntry contains user display data for an entry with a defined
 * group RPM override.
 */
export interface GroupRPMOverrideEntry {
  user_id: number // Owning user identifier.
  user_name: string // Recorded user name.
  user_email: string // Recorded user email.
  user_notes: string // Recorded user notes.
  user_status: string // Recorded user status.
  rpm_override: number // Recorded rpm override.
}

/**
 * getGroupRPMOverrides retrieves rate-multiplier rows and extracts entries with
 * an RPM override. Null or missing overrides are omitted, while zero is
 * retained; returned objects contain user identity and RPM fields.
 */
export async function getGroupRPMOverrides(id: number): Promise<GroupRPMOverrideEntry[]> {
  const { data } = await apiClient.get<GroupRateMultiplierEntry[]>(
    `/admin/groups/${id}/rate-multipliers`,
  )
  return data
    .filter((e) => e.rpm_override != null)
    .map((e) => ({
      user_id: e.user_id,
      user_name: e.user_name,
      user_email: e.user_email,
      user_notes: e.user_notes,
      user_status: e.user_status,
      rpm_override: e.rpm_override as number,
    }))
}

/**
 * batchSetGroupRPMOverrides updates user RPM limits within the selected group.
 * The endpoint edits rpm_override values while retaining existing rate
 * multipliers, so callers can save rate limits independently of billing
 * adjustments.
 */
export async function batchSetGroupRPMOverrides(
  id: number,
  entries: Array<{
    user_id: number // Owning user identifier.
    rpm_override: number // Recorded rpm override.
  }>,
): Promise<{
  message: string // Server-provided result message.
}> {
  const { data } = await apiClient.put<{
    message: string // Server-provided result message.
  }>(`/admin/groups/${id}/rpm-overrides`, {
    entries,
  })
  return data
}

/**
 * clearGroupRPMOverrides clears all RPM overrides for a group (preserves
 * rate_multiplier).
 */
export async function clearGroupRPMOverrides(id: number): Promise<{
  message: string // Server-provided result message.
}> {
  const { data } = await apiClient.delete<{
    message: string // Server-provided result message.
  }>(`/admin/groups/${id}/rpm-overrides`)
  return data
}

/**
 * getUsageSummary retrieves group costs for today, yesterday and all time in the
 * server timezone.
 */
export async function getUsageSummary(): Promise<
  {
    group_id: number // Group record identifier.
    today_cost: number // Recorded today cost.
    yesterday_cost: number // Recorded yesterday cost.
    total_cost: number // Recorded total cost.
  }[]
> {
  const { data } = await apiClient.get<
    {
      group_id: number // Group record identifier.
      today_cost: number // Recorded today cost.
      yesterday_cost: number // Recorded yesterday cost.
      total_cost: number // Recorded total cost.
    }[]
  >('/admin/groups/usage-summary')
  return data
}

/**
 * getCapacitySummary retrieves capacity summary (concurrency/sessions/RPM) for
 * all active groups.
 */
export async function getCapacitySummary(): Promise<
  {
    group_id: number // Group record identifier.
    concurrency_used: number // Recorded concurrency used.
    concurrency_max: number // Recorded concurrency max.
    sessions_used: number // Recorded sessions used.
    sessions_max: number // Recorded sessions max.
    rpm_used: number // Recorded rpm used.
    rpm_max: number // Recorded rpm max.
  }[]
> {
  const { data } = await apiClient.get<
    {
      group_id: number // Group record identifier.
      concurrency_used: number // Recorded concurrency used.
      concurrency_max: number // Recorded concurrency max.
      sessions_used: number // Recorded sessions used.
      sessions_max: number // Recorded sessions max.
      rpm_used: number // Recorded rpm used.
      rpm_max: number // Recorded rpm max.
    }[]
  >('/admin/groups/capacity-summary')
  return data
}

/**
 * groupsAPI groups administrator group configuration and summaries for callers
 * using the module's named or default API object.
 */
export const groupsAPI = {
  list,
  getAll,
  getAllIncludingInactive,
  getModelsListCandidates,
  create,
  duplicate,
  update,
  delete: deleteGroup,
  getGroupRateMultipliers,
  batchSetGroupRateMultipliers,
  getGroupRPMOverrides,
  clearGroupRPMOverrides,
  batchSetGroupRPMOverrides,
  updateSortOrder,
  getUsageSummary,
  getCapacitySummary,
}

export default groupsAPI
