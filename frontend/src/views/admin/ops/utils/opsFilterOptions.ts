import type { OpsSeverity, OpsSystemLogQuery } from '@/api/admin/ops.types'
import type { OpsTranslateFn } from './opsDiagnosis'

// opsFilterOptions.ts defines the localized choices shared by Ops filters and
// rule editors. Duration labels for future silences are separate from lookbacks.
export type LogTimeRange = NonNullable<OpsSystemLogQuery['time_range']>

// Elapsed minutes also let log cleanup reuse the exact bounds of the listed page.
export const logRangeMinutes: Record<LogTimeRange, number> = {
  '5m': 5,
  '30m': 30,
  '1h': 60,
  '6h': 360,
  '24h': 1440,
  '7d': 10080,
  '30d': 43200,
}

// Completed lookback windows are available for both alerts and logs.
export function historyOptions(t: OpsTranslateFn) {
  return (Object.keys(logRangeMinutes) as LogTimeRange[]).map((value) => ({
    value,
    label: t('admin.ops.timeRange.' + value),
  }))
}

// Lower priority numbers represent more urgent rules.
export function priorityOptions(t: OpsTranslateFn) {
  const priorities: OpsSeverity[] = ['P0', 'P1', 'P2', 'P3']
  return priorities.map((value) => ({ value, label: t('admin.ops.priorities.' + value) }))
}

// The runtime threshold and the exact log-level filter share the same four values.
export function logLevelOptions(t: OpsTranslateFn) {
  return ['debug', 'info', 'warn', 'error'].map((value) => ({
    value,
    label: t('admin.ops.systemLogs.levels.' + value),
  }))
}
