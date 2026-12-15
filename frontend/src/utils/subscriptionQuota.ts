import type { UserSubscription } from '@/api/subscriptions.types'

/**
 * subscriptionQuota.ts formats quota usage and derives expiry labels and one-time
 * daily quota status from subscription dates. Duration helpers use elapsed milliseconds with
 * separate rounding rules: detailed parts discard incomplete minutes, while compact
 * expiry labels round remaining minutes or days upward. Invalid dates and elapsed
 * targets return null where no remaining duration exists.
 *
 * Calendar labels compare local calendar components represented as UTC midnights, so a
 * daylight-saving transition does not turn tomorrow into a fractional-day comparison.
 */

/**
 * ONE_DAY_MS represents a fixed twenty-four-hour duration for subscription length and
 * remaining-time calculations, distinct from local calendar-day comparison.
 */
const ONE_DAY_MS = 24 * 60 * 60 * 1000

/**
 * formatQuotaUsagePercent keeps a rounded label from implying an exact whole
 * percent at a boundary such as 90% or 100%. Eligibility comes from the server.
 */
export function formatQuotaUsagePercent(used: number, limit: number | null): string {
  if (!limit || limit <= 0) return ''
  const percent = Math.min((used / limit) * 100, 100)
  const displayPercent = Number(percent.toFixed(2))
  // Allow for binary rounding in the division and multiplication.
  const tolerance = 2 * Number.EPSILON * percent
  if (Number.isInteger(displayPercent) && Math.abs(percent - displayPercent) > tolerance) {
    return `${percent > displayPercent ? '>' : '<'}${displayPercent}%`
  }
  return `${displayPercent}%`
}

/**
 * ExpirationDateRelation identifies expiry relative to now and its local calendar date.
 */
export type ExpirationDateRelation = 'expired' | 'today' | 'tomorrow' | 'later'

/**
 * RemainingExpiryDuration represents rounded days or an hours-and-minutes expiry label.
 */
export type RemainingExpiryDuration =
  | {
      /**
       * unit and days describe intervals of at least twenty-four hours. Partial
       * remaining days round upward so the compact expiry label includes the
       * unfinished day.
       */
      unit: 'days' // rounded day display
      days: number // rounded-up remaining days
    }
  | {
      /**
       * unit, hours, and minutes describe intervals below twenty-four hours. The
       * whole remaining interval rounds upward to minutes before splitting into
       * hour and minute components.
       */
      unit: 'hoursMinutes' // subday minute display
      hours: number // remaining hour component
      minutes: number // remaining minute component
    }

/**
 * RemainingDurationParts divides completed remaining minutes into days, hours, and
 * minutes.
 */
export interface RemainingDurationParts {
  /**
   * days, hours, and minutes divide the remaining interval after incomplete
   * minutes are discarded. Hours and minutes are remainders within their enclosing
   * day and hour.
   */
  days: number // complete remaining days
  hours: number // remaining hour component
  minutes: number // remaining minute component
}

/**
 * isOneTimeDailyQuota reports whether valid subscription endpoints span at most
 * twenty-four hours. Missing or invalid endpoints return false; the comparison also
 * accepts reversed endpoints because no positive-duration check is applied.
 */
export function isOneTimeDailyQuota(
  subscription: Pick<UserSubscription, 'starts_at' | 'expires_at'>,
): boolean {
  if (!subscription.starts_at || !subscription.expires_at) return false

  const startsAt = new Date(subscription.starts_at).getTime()
  const expiresAt = new Date(subscription.expires_at).getTime()

  if (!Number.isFinite(startsAt) || !Number.isFinite(expiresAt)) return false

  return expiresAt <= startsAt + ONE_DAY_MS
}

/**
 * getRemainingDurationParts divides a positive remaining interval into complete days,
 * hours, and minutes. Invalid dates and elapsed targets return null; the optional
 * reference date defaults to the current time.
 */
export function getRemainingDurationParts(
  targetAt: Date | string,
  now: Date = new Date(),
): RemainingDurationParts | null {
  const targetTime = targetAt instanceof Date ? targetAt.getTime() : new Date(targetAt).getTime()
  const nowTime = now.getTime()

  if (!Number.isFinite(targetTime) || !Number.isFinite(nowTime)) return null

  const diffMs = targetTime - nowTime
  if (diffMs <= 0) return null

  /**
   * Discard partial minutes before decomposing the elapsed duration into parts.
   */
  const totalMinutes = Math.floor(diffMs / (1000 * 60))
  const days = Math.floor(totalMinutes / (24 * 60))
  const hours = Math.floor((totalMinutes % (24 * 60)) / 60)
  const minutes = totalMinutes % 60

  return { days, hours, minutes }
}

/**
 * getExpirationDateRelation classifies a valid expiry instant as expired, today,
 * tomorrow, or later. Expiry at or before the supplied reference instant is expired,
 * and invalid inputs return null.
 *
 * Future instants are compared by their local year, month, and day components expressed
 * as UTC midnights. This keeps calendar-day classification independent of the actual
 * elapsed hours across daylight-saving transitions. The optional reference date
 * defaults to now, and the input Date objects remain unchanged.
 */
export function getExpirationDateRelation(
  targetAt: Date | string,
  now: Date = new Date(),
): ExpirationDateRelation | null {
  const target = targetAt instanceof Date ? targetAt : new Date(targetAt)
  const targetTime = target.getTime()
  const nowTime = now.getTime()

  if (!Number.isFinite(targetTime) || !Number.isFinite(nowTime)) return null
  if (targetTime <= nowTime) return 'expired'

  /**
   * Represent local calendar dates as UTC midnights so offset changes cannot alter the
   * number of calendar-day steps between them.
   */
  const targetDay = Date.UTC(target.getFullYear(), target.getMonth(), target.getDate())
  const currentDay = Date.UTC(now.getFullYear(), now.getMonth(), now.getDate())
  /**
   * Convert the calendar-midnight difference to a whole day count.
   */
  const calendarDays = Math.round((targetDay - currentDay) / ONE_DAY_MS)

  if (calendarDays === 0) return 'today'
  if (calendarDays === 1) return 'tomorrow'
  return 'later'
}

/**
 * getRemainingExpiryDuration returns rounded-up days for intervals of at least
 * twenty-four hours and rounded-up minutes otherwise. Invalid dates and elapsed targets
 * return null; the optional reference date defaults to now.
 */
export function getRemainingExpiryDuration(
  targetAt: Date | string,
  now: Date = new Date(),
): RemainingExpiryDuration | null {
  const targetTime = targetAt instanceof Date ? targetAt.getTime() : new Date(targetAt).getTime()
  const nowTime = now.getTime()

  if (!Number.isFinite(targetTime) || !Number.isFinite(nowTime)) return null

  const diffMs = targetTime - nowTime
  if (diffMs <= 0) return null
  if (diffMs >= ONE_DAY_MS) {
    /**
     * Round partial days upward for the compact subscription expiry label.
     */
    return { unit: 'days', days: Math.ceil(diffMs / ONE_DAY_MS) }
  }

  /**
   * Round partial minutes upward so a future expiry keeps a positive countdown.
   */
  const totalMinutes = Math.ceil(diffMs / (60 * 1000))
  return {
    unit: 'hoursMinutes',
    hours: Math.floor(totalMinutes / 60),
    minutes: totalMinutes % 60,
  }
}
