import type {
  MarketplaceModelRuntimeMetrics,
  MarketplaceModelRuntimeMetricsPoint,
  MarketplaceModelRuntimeMetricsSummary,
  MarketplaceRuntimeMetricKey,
} from '@/api/marketplace.types'

// modelRuntimeMetrics.ts provides range resolvers, bucket alignment, metric
// formatters, and a bounded client-side TTL cache for marketplace model runtime
// metrics dialogs. Local calendar endpoints match DateRangePicker and
// UserDashboardUsageChart conventions so hourly and daily axes align cleanly
// across presets and custom selections.

// RuntimeMetricsPreset selects a shortcut window or a custom DateRangePicker span.
export type RuntimeMetricsPreset = '24h' | '7d' | '30d' | 'custom'

// RuntimeMetricsGranularity selects hourly or daily server aggregation buckets.
export type RuntimeMetricsGranularity = 'hour' | 'day'

// RuntimeMetricsRange holds resolved local bounds and bucket precision for one
// metrics query.
export interface RuntimeMetricsRange {
  startAt: Date // Inclusive local window start.
  endAt: Date // Exclusive local window end.
  granularity: RuntimeMetricsGranularity // Selected server aggregation precision.
  pickerStart: string // DateRangePicker start text.
  pickerEnd: string // DateRangePicker end text.
}

// CachedMetricsEntry pairs a stored API response with its expiration epoch.
interface CachedMetricsEntry {
  expiresAt: number // Epoch milliseconds after which the entry reloads.
  data: MarketplaceModelRuntimeMetrics // Stored server response snapshot.
}

// HOUR_MS, DAY_MS, HOURLY_MAX_SPAN_MS, MAX_RANGE_DAYS, CACHE_TTL_MS, and
// CACHE_MAX_ENTRIES govern range limits and client-side caching bounds.
const HOUR_MS = 60 * 60 * 1000
const DAY_MS = 24 * HOUR_MS
const HOURLY_MAX_SPAN_MS = 2 * DAY_MS
export const MAX_RUNTIME_METRICS_DAYS = 90
const CACHE_TTL_MS = 60 * 1000
const CACHE_MAX_ENTRIES = 60

// metricsCache retains recent responses across dialog re-opens within one page
// session while bounding memory growth by FIFO eviction.
const metricsCache = new Map<string, CachedMetricsEntry>()

// pad zero-pads two-digit calendar components.
const pad = (value: number): string => String(value).padStart(2, '0')

// formatLocalDayKey formats a Date as local YYYY-MM-DD.
export const formatLocalDayKey = (date: Date): string =>
  `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`

// formatLocalHourKey formats a Date as local YYYY-MM-DD HH:00.
export const formatLocalHourKey = (date: Date): string =>
  `${formatLocalDayKey(date)} ${pad(date.getHours())}:00`

// formatLocalQueryTime formats local wall-clock time as YYYY-MM-DDTHH:mm:ss for
// query parameters paired with the browser's IANA timezone.
export const formatLocalQueryTime = (date: Date): string =>
  `${formatLocalDayKey(date)}T${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`

// startOfLocalDay returns local midnight for date without mutating it.
const startOfLocalDay = (date: Date): Date =>
  new Date(date.getFullYear(), date.getMonth(), date.getDate())

// addLocalDays shifts a cloned Date by local calendar days.
const addLocalDays = (date: Date, days: number): Date => {
  const next = new Date(date)
  next.setDate(next.getDate() + days)
  return next
}

// resolveBrowserTimezone returns the browser's IANA timezone identifier or UTC
// when Intl does not report one.
export const resolveBrowserTimezone = (): string => {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'
  } catch {
    // Fallback to UTC in restricted environments without Intl timezone metadata.
    return 'UTC'
  }
}

// resolvePresetMetricsRange converts a shortcut preset into aligned local bounds
// and DateRangePicker strings.
export const resolvePresetMetricsRange = (
  preset: Exclude<RuntimeMetricsPreset, 'custom'>,
  now: Date = new Date(),
): RuntimeMetricsRange => {
  if (preset === '24h') {
    const endAt = new Date(now.getFullYear(), now.getMonth(), now.getDate(), now.getHours() + 1)
    const startAt = new Date(endAt.getTime() - 24 * HOUR_MS)
    return {
      startAt,
      endAt,
      granularity: 'hour',
      pickerStart: formatLocalQueryTime(startAt),
      pickerEnd: formatLocalQueryTime(endAt),
    }
  }
  const days = preset === '7d' ? 7 : 30
  const today = startOfLocalDay(now)
  const endAt = addLocalDays(today, 1)
  const startAt = addLocalDays(endAt, -days)
  return {
    startAt,
    endAt,
    granularity: 'day',
    pickerStart: formatLocalDayKey(startAt),
    pickerEnd: formatLocalDayKey(today),
  }
}

// parseEndpoint converts a date-only YYYY-MM-DD or timestamp string into a Date.
const parseEndpoint = (value: string): Date | null => {
  if (!value) return null
  const parsed = new Date(value.length === 10 ? `${value}T00:00:00` : value)
  return Number.isFinite(parsed.getTime()) ? parsed : null
}

// resolveCustomMetricsRange parses DateRangePicker start/end strings into a
// validated query window. Returns 'too_long' when the span exceeds 90 days or
// null when endpoints are malformed or reversed.
export const resolveCustomMetricsRange = (
  startValue: string,
  endValue: string,
): RuntimeMetricsRange | 'too_long' | null => {
  const startAt = parseEndpoint(startValue)
  const parsedEnd = parseEndpoint(endValue)
  if (!startAt || !parsedEnd) return null
  const endAt = endValue.length === 10 ? addLocalDays(parsedEnd, 1) : parsedEnd
  const span = endAt.getTime() - startAt.getTime()
  if (span <= 0) return null
  if (span > MAX_RUNTIME_METRICS_DAYS * DAY_MS) return 'too_long'
  const granularity: RuntimeMetricsGranularity = span <= HOURLY_MAX_SPAN_MS ? 'hour' : 'day'
  return {
    startAt,
    endAt,
    granularity,
    pickerStart: startValue,
    pickerEnd: endValue,
  }
}

// enumerateMetricBucketKeys returns ordered local bucket labels up to the
// earlier of range.endAt and now so idle intervals still appear as gaps on the
// chart axis while future buckets stay omitted.
export const enumerateMetricBucketKeys = (
  range: RuntimeMetricsRange,
  now: Date = new Date(),
): string[] => {
  const keys: string[] = []
  const limit = Math.min(range.endAt.getTime(), now.getTime() + 1)
  if (range.granularity === 'hour') {
    const cursor = new Date(range.startAt)
    cursor.setMinutes(0, 0, 0)
    while (cursor.getTime() < limit) {
      keys.push(formatLocalHourKey(cursor))
      cursor.setHours(cursor.getHours() + 1)
    }
    return keys
  }
  let cursor = startOfLocalDay(range.startAt)
  while (cursor.getTime() < limit) {
    keys.push(formatLocalDayKey(cursor))
    cursor = addLocalDays(cursor, 1)
  }
  return keys
}

// alignMetricBuckets maps server points onto a continuous bucket sequence,
// leaving absent buckets as null values so charts never plot idle intervals as zero.
export const alignMetricBuckets = (
  points: readonly MarketplaceModelRuntimeMetricsPoint[],
  keys: readonly string[],
): MarketplaceModelRuntimeMetricsPoint[] => {
  const byBucket = new Map(points.map((point) => [point.bucket, point]))
  return keys.map(
    (bucket) =>
      byBucket.get(bucket) ?? {
        bucket,
        avg_ttft_ms: null,
        avg_tps: null,
        avg_cache_hit_rate: null,
        avg_duration_ms: null,
      },
  )
}

// metricValueFromPoint reads one metric's numeric value or null from a bucket.
export const metricValueFromPoint = (
  point: MarketplaceModelRuntimeMetricsPoint,
  metric: MarketplaceRuntimeMetricKey,
): number | null => {
  const raw =
    metric === 'ttft'
      ? point.avg_ttft_ms
      : metric === 'tps'
        ? point.avg_tps
        : metric === 'cache_hit_rate'
          ? point.avg_cache_hit_rate
          : point.avg_duration_ms
  return typeof raw === 'number' && Number.isFinite(raw) ? raw : null
}

// metricValueFromSummary reads one metric's period-wide weighted average or null.
export const metricValueFromSummary = (
  summary: MarketplaceModelRuntimeMetricsSummary | undefined,
  metric: MarketplaceRuntimeMetricKey,
): number | null => {
  if (!summary) return null
  const raw =
    metric === 'ttft'
      ? summary.avg_ttft_ms
      : metric === 'tps'
        ? summary.avg_tps
        : metric === 'cache_hit_rate'
          ? summary.avg_cache_hit_rate
          : summary.avg_duration_ms
  return typeof raw === 'number' && Number.isFinite(raw) ? raw : null
}

// formatRuntimeMetricValue formats a metric value with its unit, or '—' when
// no observations exist for that metric.
export const formatRuntimeMetricValue = (
  metric: MarketplaceRuntimeMetricKey,
  value: number | null | undefined,
): string => {
  if (typeof value !== 'number' || !Number.isFinite(value)) return '—'
  if (metric === 'ttft') {
    return value >= 1000 ? `${(value / 1000).toFixed(2)} s` : `${Math.round(value)} ms`
  }
  if (metric === 'tps') {
    return `${value.toFixed(1)} tok/s`
  }
  if (metric === 'cache_hit_rate') {
    return `${value.toFixed(1)}%`
  }
  return value >= 1000 ? `${(value / 1000).toFixed(2)} s` : `${Math.round(value)} ms`
}

// formatRuntimeMetricAxisValue formats compact y-axis ticks for one metric.
export const formatRuntimeMetricAxisValue = (
  metric: MarketplaceRuntimeMetricKey,
  value: number,
): string => {
  if (!Number.isFinite(value)) return ''
  if (metric === 'cache_hit_rate') return `${Math.round(value)}%`
  if (metric === 'tps') return value >= 100 ? `${Math.round(value)}` : value.toFixed(1)
  if (value >= 1000) return `${(value / 1000).toFixed(1)}s`
  return `${Math.round(value)}ms`
}

// getCachedRuntimeMetrics returns a non-expired cached snapshot or null.
export const getCachedRuntimeMetrics = (
  key: string,
  now: number = Date.now(),
): MarketplaceModelRuntimeMetrics | null => {
  const entry = metricsCache.get(key)
  if (!entry) return null
  if (entry.expiresAt <= now) {
    metricsCache.delete(key)
    return null
  }
  return entry.data
}

// setCachedRuntimeMetrics stores a snapshot for 60 seconds, evicting the oldest
// key when the map reaches CACHE_MAX_ENTRIES.
export const setCachedRuntimeMetrics = (
  key: string,
  data: MarketplaceModelRuntimeMetrics,
  now: number = Date.now(),
): void => {
  if (metricsCache.size >= CACHE_MAX_ENTRIES) {
    const oldest = metricsCache.keys().next().value
    if (oldest !== undefined) metricsCache.delete(oldest)
  }
  metricsCache.set(key, { data, expiresAt: now + CACHE_TTL_MS })
}

// clearRuntimeMetricsCache clears all client-cached snapshots (used on account
// switches and unit tests).
export const clearRuntimeMetricsCache = (): void => {
  metricsCache.clear()
}
