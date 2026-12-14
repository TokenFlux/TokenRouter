// dateRange.ts centralizes browser-local date-range formatting, rolling-window
// sampling, endpoint parsing, RFC3339 serialization, and trend granularity selection.
// Pages and date controls mix date-only strings (YYYY-MM-DD) with second-precision
// local timestamps (YYYY-MM-DDTHH:mm:ss) and RFC3339 query strings. Keeping parsing
// and bucket decisions here prevents call sites from concatenating time suffixes onto
// values that already contain clock times or applying fixed 24-hour math across
// daylight-saving calendar transitions.
//
// Date-only values represent local calendar days, so endpoint parsing interprets them
// at local midnight or local end-of-day only when no time component is present, and
// granularity counts calendar days via UTC midnight arithmetic. Timestamp ranges keep
// their exact clock instants and select hourly buckets up to twenty-four elapsed hours.
// Keeping this module free of i18n and store imports lets components and unit tests use
// it without initializing global application singletons.

// RollingRangePreset identifies relative time-window presets whose endpoints are
// recomputed from the current clock during manual page refreshes.
export type RollingRangePreset = 'last15Minutes' | 'last30Minutes' | 'last24Hours'

// LocalDateRange carries browser-local range endpoints emitted by date controls and
// rolling-window helpers.
export interface LocalDateRange {
  startDate: string // Local start date or timestamp string.
  endDate: string // Local end date or timestamp string.
}

// ParseRangeEndpointOptions controls how date-only range values expand to a local clock
// instant when converted into a Date object.
export interface ParseRangeEndpointOptions {
  // Selects 23:59:59.999 local time for date-only input; ignored for values that already
  // include a time component.
  endOfDay?: boolean
}

// MILLISECONDS_PER_DAY and ROLLING_RANGE_DURATION_MS define the elapsed millisecond
// lengths shared by rolling presets, range sampling, and trend granularity selection.
const MILLISECONDS_PER_DAY = 24 * 60 * 60 * 1000
export const ROLLING_RANGE_DURATION_MS: Record<RollingRangePreset, number> = {
  last15Minutes: 15 * 60 * 1000,
  last30Minutes: 30 * 60 * 1000,
  last24Hours: MILLISECONDS_PER_DAY,
}

// DATE_ONLY_PATTERN validates calendar-only YYYY-MM-DD strings, while
// LOCAL_DATETIME_PATTERN matches unzoned YYYY-MM-DD[T ]HH:mm[:ss[.sss]] timestamps so
// impossible calendar dates and out-of-range clock values can be rejected explicitly.
const DATE_ONLY_PATTERN = /^(\d{4})-(\d{2})-(\d{2})$/
const LOCAL_DATETIME_PATTERN =
  /^(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2})(?::(\d{2})(?:\.(\d+))?)?$/

// pad2 formats a non-negative integer to at least two digits with leading zeros.
function pad2(value: number): string {
  return String(value).padStart(2, '0')
}

// isRollingRangePreset reports whether preset names a supported rolling time window.
// Pages use this guard to track which date-picker shortcuts should resample from now
// when the user clicks refresh.
export function isRollingRangePreset(
  preset: string | null | undefined,
): preset is RollingRangePreset {
  return (
    typeof preset === 'string' &&
    Object.prototype.hasOwnProperty.call(ROLLING_RANGE_DURATION_MS, preset)
  )
}

// isDateOnlyRangeValue reports whether value is a trimmed YYYY-MM-DD calendar date
// without any time or timezone suffix.
export function isDateOnlyRangeValue(value: string): boolean {
  return DATE_ONLY_PATTERN.test(value.trim())
}

// formatLocalDate formats a valid Date into browser-local YYYY-MM-DD text. Invalid
// Date values return an empty string instead of NaN segments.
export function formatLocalDate(date: Date): string {
  if (Number.isNaN(date.getTime())) {
    return ''
  }
  const year = date.getFullYear()
  const month = pad2(date.getMonth() + 1)
  const day = pad2(date.getDate())
  return `${year}-${month}-${day}`
}

// formatLocalDateTime formats a valid Date into browser-local YYYY-MM-DDTHH:mm:ss text.
// Invalid Date values return an empty string instead of NaN segments.
export function formatLocalDateTime(date: Date): string {
  const datePart = formatLocalDate(date)
  if (!datePart) {
    return ''
  }
  const hours = pad2(date.getHours())
  const minutes = pad2(date.getMinutes())
  const seconds = pad2(date.getSeconds())
  return `${datePart}T${hours}:${minutes}:${seconds}`
}

// resolveRollingRange computes local timestamp endpoints for a rolling preset from one
// captured clock instant. Using a single reference instant ensures startDate and endDate
// maintain the exact configured duration without second-boundary skew.
export function resolveRollingRange(
  preset: RollingRangePreset,
  now: Date = new Date(),
): LocalDateRange {
  const end = new Date(now.getTime())
  const start = new Date(end.getTime() - ROLLING_RANGE_DURATION_MS[preset])
  return {
    startDate: formatLocalDateTime(start),
    endDate: formatLocalDateTime(end),
  }
}

// parseRangeEndpoint converts a date-only string, local datetime string, or RFC3339
// timestamp into a valid Date. Empty, malformed, or calendar-overflow strings return
// null so callers can omit or fall back safely without throwing RangeError.
//
// Date-only values build a browser-local Date at 00:00:00.000 (or 23:59:59.999 when
// endOfDay is true) and verify that year, month, and day did not roll over. Unzoned
// local datetime strings validate their calendar and clock fields round-trip before
// returning, while offset-bearing RFC3339 strings parse through Date directly.
export function parseRangeEndpoint(
  value: string,
  options?: ParseRangeEndpointOptions,
): Date | null {
  const trimmed = value.trim()
  if (!trimmed) {
    return null
  }

  const dateOnlyMatch = DATE_ONLY_PATTERN.exec(trimmed)
  if (dateOnlyMatch) {
    const year = Number(dateOnlyMatch[1])
    const month = Number(dateOnlyMatch[2])
    const day = Number(dateOnlyMatch[3])
    const endOfDay = options?.endOfDay === true
    const parsed = new Date(
      year,
      month - 1,
      day,
      endOfDay ? 23 : 0,
      endOfDay ? 59 : 0,
      endOfDay ? 59 : 0,
      endOfDay ? 999 : 0,
    )
    // Reject impossible calendar dates such as February 30 that Date silently normalizes.
    if (
      parsed.getFullYear() !== year ||
      parsed.getMonth() !== month - 1 ||
      parsed.getDate() !== day
    ) {
      return null
    }
    return Number.isFinite(parsed.getTime()) ? parsed : null
  }

  const localDateTimeMatch = LOCAL_DATETIME_PATTERN.exec(trimmed)
  if (localDateTimeMatch) {
    const year = Number(localDateTimeMatch[1])
    const month = Number(localDateTimeMatch[2])
    const day = Number(localDateTimeMatch[3])
    const hours = Number(localDateTimeMatch[4])
    const minutes = Number(localDateTimeMatch[5])
    const seconds = localDateTimeMatch[6] ? Number(localDateTimeMatch[6]) : 0
    // Retain up to millisecond precision and drop extra fractional digits.
    const milliseconds = localDateTimeMatch[7]
      ? Number(localDateTimeMatch[7].slice(0, 3).padEnd(3, '0'))
      : 0

    if (
      month < 1 ||
      month > 12 ||
      day < 1 ||
      day > 31 ||
      hours > 23 ||
      minutes > 59 ||
      seconds > 59
    ) {
      return null
    }

    const parsed = new Date(year, month - 1, day, hours, minutes, seconds, milliseconds)
    // Verify calendar and clock components round-trip so impossible local timestamps such
    // as 2026-02-30T10:00:00 are rejected rather than rolling over into March.
    if (
      parsed.getFullYear() !== year ||
      parsed.getMonth() !== month - 1 ||
      parsed.getDate() !== day ||
      parsed.getHours() !== hours ||
      parsed.getMinutes() !== minutes ||
      parsed.getSeconds() !== seconds
    ) {
      return null
    }
    return Number.isFinite(parsed.getTime()) ? parsed : null
  }

  const normalized = trimmed.replace(/^(\d{4}-\d{2}-\d{2}) (\d{2}:\d{2})/, '$1T$2')
  const parsed = new Date(normalized)
  return Number.isFinite(parsed.getTime()) ? parsed : null
}

// rangeEndpointToRFC3339 serializes a date-only or timestamp endpoint into a UTC ISO
// 8601 string. Missing or unparseable inputs return undefined so API query builders omit
// invalid bounds instead of throwing during request assembly.
export function rangeEndpointToRFC3339(
  value: string | undefined,
  options?: ParseRangeEndpointOptions,
): string | undefined {
  if (!value) {
    return undefined
  }
  const parsed = parseRangeEndpoint(value, options)
  return parsed ? parsed.toISOString() : undefined
}

// getGranularityForRange chooses hourly or daily trend buckets from start and end range
// strings. Invalid inputs select day buckets as a safe default for chart queries.
//
// Date-only pairs compare calendar-day distance in UTC so a two-day range crossing a
// 25-hour daylight-saving fall-back day still uses hourly buckets. When either endpoint
// includes a clock time, elapsed duration decides instead: intervals up to twenty-four
// hours use hourly buckets and longer windows use daily buckets.
export function getGranularityForRange(start: string, end: string): 'hour' | 'day' {
  const startIsDateOnly = isDateOnlyRangeValue(start)
  const endIsDateOnly = isDateOnlyRangeValue(end)

  if (startIsDateOnly && endIsDateOnly) {
    const startDate = parseRangeEndpoint(start)
    const endDate = parseRangeEndpoint(end)
    if (!startDate || !endDate) {
      return 'day'
    }
    // Use UTC calendar midnights so daylight-saving 23-hour or 25-hour days count as one
    // whole calendar day when checking the two-day hourly threshold.
    const startUtcDay = Date.UTC(startDate.getFullYear(), startDate.getMonth(), startDate.getDate())
    const endUtcDay = Date.UTC(endDate.getFullYear(), endDate.getMonth(), endDate.getDate())
    const calendarDayDiff = (endUtcDay - startUtcDay) / MILLISECONDS_PER_DAY
    return calendarDayDiff <= 1 ? 'hour' : 'day'
  }

  const startDate = parseRangeEndpoint(start)
  const endDate = parseRangeEndpoint(end, { endOfDay: endIsDateOnly })
  if (!startDate || !endDate) {
    return 'day'
  }
  return endDate.getTime() - startDate.getTime() <= ROLLING_RANGE_DURATION_MS.last24Hours
    ? 'hour'
    : 'day'
}

// enumerateMetricBucketKeys walks the local calendar through the last visible
// bucket, keeping gaps between samples while omitting future dates.
export function enumerateMetricBucketKeys(
  range: { startAt: Date; endAt: Date; granularity: 'hour' | 'day' },
  now: Date = new Date(),
): string[] {
  const keys: string[] = []
  const limit = Math.min(range.endAt.getTime(), now.getTime() + 1)
  const cursor = new Date(range.startAt)
  if (range.granularity === 'hour') {
    cursor.setMinutes(0, 0, 0)
    while (cursor.getTime() < limit) {
      keys.push(`${formatLocalDate(cursor)} ${pad2(cursor.getHours())}:00`)
      cursor.setHours(cursor.getHours() + 1)
    }
  } else {
    cursor.setHours(0, 0, 0, 0)
    while (cursor.getTime() < limit) {
      keys.push(formatLocalDate(cursor))
      cursor.setDate(cursor.getDate() + 1)
    }
  }
  return keys
}
