import type { OpsSystemLogCleanupRequest } from '@/api/admin/ops.types'
import { logRangeMinutes, type LogTimeRange } from './opsFilterOptions'

// opsSystemLogs.ts converts the editable log filters into one bounded selection
// shared by the paginated list and its cleanup confirmation.
export interface LogFilters {
  range: LogTimeRange | 'custom' // Selected lookback or explicit timestamps.
  start: string // Confirmed custom range start.
  end: string // Confirmed custom range end.
  q: string // Keyword search across messages, IDs and structured fields.
  request_id: string // Applied request identity, independent of the time selector.
  level: string // Exact recorded severity.
  host: string // Recorded host.
  component: string // Logger component.
  platform: string // Recorded platform.
  model: string // Exact model.
  user_id: string // Decimal user ID.
  api_key_id: string // Decimal key ID.
  provider_id: string // Decimal provider ID.
}

// Local filters default to the dashboard platform and a one-hour window.
export function defaultLogFilters(platform: string): LogFilters {
  return {
    range: '1h',
    start: '',
    end: '',
    q: '',
    request_id: '',
    level: '',
    host: '',
    component: '',
    platform,
    model: '',
    user_id: '',
    api_key_id: '',
    provider_id: '',
  }
}

// Invalid IDs must never turn into a truncated or omitted cleanup predicate.
export function validLogId(text: string): boolean {
  const value = text.trim()
  return !value || (/^\d+$/.test(value) && Number.isSafeInteger(Number(value)) && Number(value) > 0)
}

// Freeze the window at query time. Cleanup only accepts absolute timestamps,
// and recomputing a relative window later could include newly arrived rows.
export function logSelection(
  filters: LogFilters,
  now = Date.now(),
): OpsSystemLogCleanupRequest | null {
  const selection: OpsSystemLogCleanupRequest = {}
  for (const key of ['user_id', 'api_key_id', 'provider_id'] as const) {
    if (!validLogId(filters[key])) return null
    if (filters[key].trim()) selection[key] = Number(filters[key])
  }
  for (const key of [
    'host',
    'component',
    'platform',
    'model',
    'level',
    'q',
    'request_id',
  ] as const) {
    const value = filters[key].trim()
    if (value) selection[key] = value
  }
  if (selection.request_id) return selection
  if (filters.range === 'custom') {
    if (!filters.start || !filters.end) return null
    selection.start_time = filters.start
    selection.end_time = filters.end
  } else {
    selection.start_time = new Date(now - logRangeMinutes[filters.range] * 60000).toISOString()
    selection.end_time = new Date(now).toISOString()
  }
  return selection
}
