import type { OpsDashboardOverview, OpsMetricThresholds } from '@/api/admin/ops.types'

/**
 * opsDiagnosis.ts formats local datetime-local bounds without UTC timezone drift
 * and evaluates operations health diagnostics using operator-configured metric
 * thresholds with deterministic default fallbacks.
 */

/**
 * DiagnosisItem carries a translated severity, consequence, and optional action
 * for the OpsDashboardHeader health report.
 */
export interface DiagnosisItem {
  type: 'critical' | 'warning' | 'info' // Diagnostic severity display band.
  message: string // Translated diagnostic message text.
  impact: string // Translated diagnostic consequence text.
  action?: string // Optional translated recovery suggestion.
}

/**
 * OpsTranslateFn translates an i18n key with optional named parameters.
 */
export type OpsTranslateFn = (key: string, params?: Record<string, unknown>) => string

/**
 * formatDateTimeLocalInput formats a Date into local YYYY-MM-DDTHH:mm text
 * suitable for HTML datetime-local inputs without shifting by the browser's UTC
 * offset.
 */
export function formatDateTimeLocalInput(date: Date): string {
  const y = date.getFullYear()
  const m = String(date.getMonth() + 1).padStart(2, '0')
  const d = String(date.getDate()).padStart(2, '0')
  const hh = String(date.getHours()).padStart(2, '0')
  const mm = String(date.getMinutes()).padStart(2, '0')
  return `${y}-${m}-${d}T${hh}:${mm}`
}

/**
 * parseDateTimeLocalInputToISO parses local YYYY-MM-DDTHH:mm text into an ISO
 * UTC timestamp, returning null when the input is blank or invalid.
 */
export function parseDateTimeLocalInputToISO(value: string): string | null {
  const trimmed = value.trim()
  if (!trimmed) return null
  const parsed = new Date(trimmed)
  return Number.isNaN(parsed.getTime()) ? null : parsed.toISOString()
}

// MetricSeverity describes the visual priority shared by the reading and its diagnosis.
type MetricSeverity = 'critical' | 'warning' | 'normal'

// Configured upper bounds include the boundary, with a warning at 80%.
// Default diagnostic cutoffs retain their original strict comparisons.
function upperLevel(
  value: number,
  maximum: number | null | undefined,
  warn: number,
  critical?: number,
): MetricSeverity {
  if (!Number.isFinite(value)) return 'normal'
  if (maximum != null) {
    if (value >= maximum) return 'critical'
    return value >= maximum * 0.8 ? 'warning' : 'normal'
  }
  if (critical != null && value > critical) return 'critical'
  return value > warn ? 'warning' : 'normal'
}

// Only requests in the SLA denominator supply an availability measurement.
function slaLevel(overview: OpsDashboardOverview, minimum?: number | null): MetricSeverity {
  if (!overview.request_count_sla || !Number.isFinite(overview.sla)) return 'normal'
  const value = overview.sla * 100
  if (value < (minimum ?? 90)) return 'critical'
  return value < (minimum == null ? 98 : minimum + 0.1) ? 'warning' : 'normal'
}

// opsMetricLevels keeps percentage conversion and default cutoffs identical
// across the summary values and the detailed report.
export function opsMetricLevels(
  overview: OpsDashboardOverview,
  thresholds?: OpsMetricThresholds | null,
) {
  return {
    sla: slaLevel(overview, thresholds?.sla_percent_min),
    request: upperLevel(
      overview.error_rate * 100,
      thresholds?.request_error_rate_percent_max,
      0.5,
      3,
    ),
    upstream: upperLevel(
      overview.upstream_error_rate * 100,
      thresholds?.upstream_error_rate_percent_max,
      2,
      5,
    ),
    ttft: upperLevel(overview.ttft?.p99_ms ?? NaN, thresholds?.ttft_p99_ms_max, 500),
  }
}

// Keep the utilization bands visible next to the measurements consistent
// with the local diagnosis. Alert rules have independent operator-set limits.
export const resourceLimits = {
  cpu: { warn: 80, critical: 90 },
  memory: { warn: 85, critical: 90 },
  disk: { warn: 85, critical: 95 },
}

export function resourceSeverity(key: keyof typeof resourceLimits, value: number): MetricSeverity {
  const { warn, critical } = resourceLimits[key]
  return upperLevel(value, null, warn, critical)
}

/**
 * buildOpsDiagnosisReport evaluates resource, TTFT, upstream error rate, request
 * error rate, SLA, and health-score observations in priority order. Configured
 * OpsMetricThresholds override hardcoded defaults so header metric badges and
 * the textual diagnosis report agree on warning and critical cutoffs.
 */
export function buildOpsDiagnosisReport(
  overview: OpsDashboardOverview | null,
  thresholds: OpsMetricThresholds | null | undefined,
  isSystemIdle: boolean,
  t: OpsTranslateFn,
): DiagnosisItem[] {
  if (!overview) return []

  const report: DiagnosisItem[] = []
  const sm = overview.system_metrics
  if (sm) {
    if (sm.db_ok === false) {
      report.push({
        type: 'critical',
        message: t('admin.ops.diagnosis.dbDown'),
        impact: t('admin.ops.diagnosis.dbDownImpact'),
        action: t('admin.ops.diagnosis.dbDownAction'),
      })
    }
    if (sm.redis_ok === false) {
      report.push({
        type: 'warning',
        message: t('admin.ops.diagnosis.redisDown'),
        impact: t('admin.ops.diagnosis.redisDownImpact'),
        action: t('admin.ops.diagnosis.redisDownAction'),
      })
    }

    const readings = {
      cpu: sm.cpu_usage_percent,
      memory: sm.memory_usage_percent,
      disk: sm.disk_usage_percent,
    }
    for (const name of ['cpu', 'memory', 'disk'] as const) {
      const value = readings[name]
      if (value == null) continue
      const type = resourceSeverity(name, value)
      if (type === 'normal') continue
      const key = 'admin.ops.diagnosis.' + name + (type === 'critical' ? 'Critical' : 'High')
      report.push({
        type,
        message: t(key, { usage: value.toFixed(1) }),
        impact: t(key + 'Impact'),
        action: t(key + 'Action'),
      })
    }
  }

  // Connectivity and resource failures remain actionable without traffic.
  if (isSystemIdle) {
    if (!report.length)
      report.push({
        type: 'info',
        message: t('admin.ops.diagnosis.idle'),
        impact: t('admin.ops.diagnosis.idleImpact'),
      })
    return report
  }

  const levels = opsMetricLevels(overview, thresholds)
  if (levels.ttft !== 'normal') {
    report.push({
      type: levels.ttft,
      message: t('admin.ops.diagnosis.ttftHigh', { ttft: overview.ttft.p99_ms?.toFixed(0) }),
      impact: t('admin.ops.diagnosis.ttftHighImpact'),
      action: t('admin.ops.diagnosis.ttftHighAction'),
    })
  }

  if (levels.upstream !== 'normal') {
    const key = levels.upstream === 'critical' ? 'upstreamCritical' : 'upstreamHigh'
    report.push({
      type: levels.upstream,
      message: t('admin.ops.diagnosis.' + key, {
        rate: (overview.upstream_error_rate * 100).toFixed(2),
      }),
      impact: t('admin.ops.diagnosis.' + key + 'Impact'),
      action: t('admin.ops.diagnosis.' + key + 'Action'),
    })
  }
  if (levels.request !== 'normal') {
    const key = levels.request === 'critical' ? 'errorHigh' : 'errorElevated'
    report.push({
      type: levels.request,
      message: t('admin.ops.diagnosis.' + key, { rate: (overview.error_rate * 100).toFixed(2) }),
      impact: t('admin.ops.diagnosis.' + key + 'Impact'),
      action: t('admin.ops.diagnosis.' + key + 'Action'),
    })
  }
  if (levels.sla !== 'normal') {
    const key = levels.sla === 'critical' ? 'slaCritical' : 'slaLow'
    report.push({
      type: levels.sla,
      message: t('admin.ops.diagnosis.' + key, { sla: (overview.sla * 100).toFixed(3) }),
      impact: t('admin.ops.diagnosis.' + key + 'Impact'),
      action: t('admin.ops.diagnosis.' + key + 'Action'),
    })
  }

  const healthScore =
    typeof overview.health_score === 'number' && Number.isFinite(overview.health_score)
      ? overview.health_score
      : null
  if (healthScore != null) {
    if (healthScore < 60) {
      report.push({
        type: 'critical',
        message: t('admin.ops.diagnosis.healthCritical', { score: healthScore }),
        impact: t('admin.ops.diagnosis.healthCriticalImpact'),
        action: t('admin.ops.diagnosis.healthCriticalAction'),
      })
    } else if (healthScore < 90) {
      report.push({
        type: 'warning',
        message: t('admin.ops.diagnosis.healthLow', { score: healthScore }),
        impact: t('admin.ops.diagnosis.healthLowImpact'),
        action: t('admin.ops.diagnosis.healthLowAction'),
      })
    }
  }

  if (report.length === 0) {
    report.push({
      type: 'info',
      message: t('admin.ops.diagnosis.healthy'),
      impact: t('admin.ops.diagnosis.healthyImpact'),
    })
  }

  return report
}
