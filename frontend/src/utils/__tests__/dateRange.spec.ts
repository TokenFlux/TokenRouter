import { describe, expect, it } from 'vitest'

import {
  ROLLING_RANGE_DURATION_MS,
  formatLocalDateTime,
  getGranularityForRange,
  isDateOnlyRangeValue,
  isRollingRangePreset,
  parseRangeEndpoint,
  rangeEndpointToRFC3339,
  resolveRollingRange,
} from '../dateRange'

// dateRange.spec.ts tests the shared browser-local range utilities across date-only
// inputs, local timestamps, RFC3339 instants, rolling preset sampling, and hourly/daily
// granularity boundaries. Deterministic Date inputs isolate calculations from host wall
// clock changes while exercising invalid calendar dates and mixed endpoint formats.

describe('dateRange utilities', () => {
  // Rolling preset identification must accept only the three rolling time windows and
  // reject calendar presets, null, and arbitrary strings so refresh resampling stays scoped.
  it('recognizes rolling range presets and distinguishes date-only values', () => {
    expect(isRollingRangePreset('last15Minutes')).toBe(true)
    expect(isRollingRangePreset('last30Minutes')).toBe(true)
    expect(isRollingRangePreset('last24Hours')).toBe(true)
    expect(isRollingRangePreset('today')).toBe(false)
    expect(isRollingRangePreset('7days')).toBe(false)
    expect(isRollingRangePreset(null)).toBe(false)
    expect(isRollingRangePreset(undefined)).toBe(false)

    expect(isDateOnlyRangeValue('2026-12-03')).toBe(true)
    expect(isDateOnlyRangeValue(' 2026-12-03 ')).toBe(true)
    expect(isDateOnlyRangeValue('2026-12-03T19:30:00')).toBe(false)
    expect(isDateOnlyRangeValue('2026-12-03T19:30:00Z')).toBe(false)
  })

  // Sampling a rolling preset from a single reference instant must produce local
  // second-precision timestamps whose elapsed difference matches the preset duration.
  it('resolves rolling ranges from one captured instant with exact durations', () => {
    const reference = new Date(2026, 11, 3, 19, 30, 15)

    const fifteenMin = resolveRollingRange('last15Minutes', reference)
    expect(fifteenMin).toEqual({
      startDate: '2026-12-03T19:15:15',
      endDate: '2026-12-03T19:30:15',
    })

    const thirtyMin = resolveRollingRange('last30Minutes', reference)
    expect(thirtyMin).toEqual({
      startDate: '2026-12-03T19:00:15',
      endDate: '2026-12-03T19:30:15',
    })

    const twentyFourHours = resolveRollingRange('last24Hours', reference)
    expect(twentyFourHours).toEqual({
      startDate: '2026-12-02T19:30:15',
      endDate: '2026-12-03T19:30:15',
    })
    expect(
      parseRangeEndpoint(twentyFourHours.endDate)!.getTime() -
        parseRangeEndpoint(twentyFourHours.startDate)!.getTime(),
    ).toBe(ROLLING_RANGE_DURATION_MS.last24Hours)

    expect(formatLocalDateTime(new Date('invalid'))).toBe('')
  })

  // Endpoint parsing and RFC3339 conversion must support date-only start/end expansion,
  // local timestamps without appending duplicate time suffixes, and invalid-input rejection.
  it('parses date-only and timestamp endpoints and converts safely to RFC3339', () => {
    const startOfDay = parseRangeEndpoint('2026-12-03')
    expect(startOfDay?.getFullYear()).toBe(2026)
    expect(startOfDay?.getMonth()).toBe(11)
    expect(startOfDay?.getDate()).toBe(3)
    expect(startOfDay?.getHours()).toBe(0)
    expect(startOfDay?.getMinutes()).toBe(0)
    expect(startOfDay?.getSeconds()).toBe(0)
    expect(startOfDay?.getMilliseconds()).toBe(0)

    const endOfDay = parseRangeEndpoint('2026-12-03', { endOfDay: true })
    expect(endOfDay?.getHours()).toBe(23)
    expect(endOfDay?.getMinutes()).toBe(59)
    expect(endOfDay?.getSeconds()).toBe(59)
    expect(endOfDay?.getMilliseconds()).toBe(999)

    // Timestamp endpoints ignore endOfDay and never concatenate T23:59:59.999.
    const exactLocal = parseRangeEndpoint('2026-12-03T19:15:30', { endOfDay: true })
    expect(exactLocal).not.toBeNull()
    expect(exactLocal?.getHours()).toBe(19)
    expect(exactLocal?.getMinutes()).toBe(15)
    expect(exactLocal?.getSeconds()).toBe(30)
    expect(rangeEndpointToRFC3339('2026-12-03T19:15:30', { endOfDay: true })).toBe(
      exactLocal!.toISOString(),
    )
    expect(rangeEndpointToRFC3339('2026-12-03T11:15:30Z', { endOfDay: true })).toBe(
      '2026-12-03T11:15:30.000Z',
    )

    expect(parseRangeEndpoint('2026-02-30')).toBeNull()
    expect(parseRangeEndpoint('2026-02-30T10:00:00')).toBeNull()
    expect(parseRangeEndpoint('2026-12-03T25:00:00')).toBeNull()
    expect(parseRangeEndpoint('')).toBeNull()
    expect(rangeEndpointToRFC3339('2026-02-30T10:00:00')).toBeUndefined()
    expect(rangeEndpointToRFC3339('not-a-date')).toBeUndefined()
    expect(rangeEndpointToRFC3339(undefined)).toBeUndefined()
  })

  // Granularity selection must keep sub-day, 24-hour, single-day, and two-day calendar
  // ranges on hourly buckets while switching longer spans and invalid inputs to daily buckets.
  it('selects hourly or daily granularity for date-only, rolling, and invalid ranges', () => {
    expect(getGranularityForRange('2026-12-03', '2026-12-03')).toBe('hour')
    expect(getGranularityForRange('2026-11-01', '2026-11-02')).toBe('hour')
    expect(getGranularityForRange('2026-11-01', '2026-11-03')).toBe('day')

    expect(getGranularityForRange('2026-12-03T19:15:00', '2026-12-03T19:30:00')).toBe('hour')
    expect(getGranularityForRange('2026-12-02T19:30:00', '2026-12-03T19:30:00')).toBe('hour')
    expect(getGranularityForRange('2026-12-02T19:29:59', '2026-12-03T19:30:00')).toBe('day')

    expect(getGranularityForRange('invalid', '2026-12-03')).toBe('day')
  })
})
