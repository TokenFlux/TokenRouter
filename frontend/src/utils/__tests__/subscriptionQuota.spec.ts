import { describe, expect, it } from 'vitest'

import {
  formatQuotaUsagePercent,
  getExpirationDateRelation,
  getRemainingExpiryDuration,
} from '../subscriptionQuota'

/**
 * subscriptionQuota.spec.ts tests percentage labels near whole numbers and expiry
 * labels across local calendar boundaries, invalid inputs, and upward rounding.
 */

describe('subscription quota usage', () => {
  // Tiny differences around whole percentages must remain visible after rounding.
  it.each([
    [2.97, 3.3, '90%'],
    [2.9700000001, 3.3, '>90%'],
    [89.9999, 100, '<90%'],
    [90.5, 100, '90.5%'],
    [99.9999, 100, '<100%'],
    [100, 100, '100%'],
    [0, null, ''],
  ] as const)('formats %s of %s as %s', (used, limit, expected) => {
    expect(formatQuotaUsagePercent(used, limit)).toBe(expected)
  })
})

describe('subscription expiry timing', () => {
  /**
   * The reference time is near local midnight and targets fall today or the next
   * calendar day. Classification follows local dates even when elapsed hours are small.
   */
  it('uses local calendar dates for today and tomorrow', () => {
    const now = new Date(2026, 2, 7, 23, 30)

    expect(getExpirationDateRelation(new Date(2026, 2, 7, 23, 45), now)).toBe('today')
    expect(getExpirationDateRelation(new Date(2026, 2, 8, 3, 30), now)).toBe('tomorrow')
  })

  /**
   * Expiry targets equal or precede the reference instant. Calendar classification
   * reports expired and remaining-duration calculation returns null for both elapsed
   * and exact-boundary cases.
   */
  it('treats the exact expiry instant and elapsed expiries as expired', () => {
    const now = new Date(2026, 6, 30, 9, 0)

    expect(getExpirationDateRelation(now, now)).toBe('expired')
    expect(getRemainingExpiryDuration(now, now)).toBeNull()
    expect(getExpirationDateRelation(new Date(2026, 6, 30, 8, 59), now)).toBe('expired')
    expect(getRemainingExpiryDuration(new Date(2026, 6, 30, 8, 59), now)).toBeNull()
  })

  /**
   * Either the target or reference Date is invalid. Both expiry helpers return null,
   * keeping malformed timestamps from producing a calendar label or remaining-time
   * object.
   */
  it('rejects invalid target and current dates', () => {
    const invalid = new Date('invalid')
    const valid = new Date(2026, 6, 30, 9, 0)

    expect(getExpirationDateRelation(invalid, valid)).toBeNull()
    expect(getExpirationDateRelation(valid, invalid)).toBeNull()
    expect(getRemainingExpiryDuration(invalid, valid)).toBeNull()
    expect(getRemainingExpiryDuration(valid, invalid)).toBeNull()
  })

  /**
   * Expiry lies below twenty-four hours and includes fractional-minute edges. Remaining
   * duration uses hours and rounded-up minutes, keeping even a one-millisecond future
   * target visible.
   */
  it('returns rounded-up hours and minutes for an expiry under 24 hours away', () => {
    const now = new Date(2026, 6, 30, 9, 0)

    expect(getRemainingExpiryDuration(new Date(2026, 6, 31, 8, 30), now)).toEqual({
      unit: 'hoursMinutes',
      hours: 23,
      minutes: 30,
    })
    expect(getRemainingExpiryDuration(new Date(now.getTime() + 1), now)).toEqual({
      unit: 'hoursMinutes',
      hours: 0,
      minutes: 1,
    })
    expect(
      getRemainingExpiryDuration(new Date(now.getTime() + 23 * 60 * 60 * 1000 + 1), now),
    ).toEqual({
      unit: 'hoursMinutes',
      hours: 23,
      minutes: 1,
    })
  })

  /**
   * Targets equal twenty-four hours and exceed it by one millisecond. Compact expiry
   * output uses one day at the boundary and two rounded-up days just afterward.
   */
  it('preserves rounded-up day display from 24 hours onward', () => {
    const now = new Date(2026, 6, 30, 9, 0)

    expect(getRemainingExpiryDuration(new Date(now.getTime() + 24 * 60 * 60 * 1000), now)).toEqual({
      unit: 'days',
      days: 1,
    })
    expect(
      getRemainingExpiryDuration(new Date(now.getTime() + 24 * 60 * 60 * 1000 + 1), now),
    ).toEqual({
      unit: 'days',
      days: 2,
    })
  })
})
