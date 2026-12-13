import { useI18n } from 'vue-i18n'
import { useBalanceDisplay } from '@/composables/useBalanceDisplay'
import type { UserSubscription } from '@/api/subscriptions.types'
import { formatDateTimeToMinute } from '@/utils/format'

// useSubscriptionUsage.ts formats subscription quota windows and chooses their urgency
// presentation. Only positive configured limits participate in quota comparisons, so
// subscriptions without such windows display as unlimited. The highest usage percentage
// controls ordering and status dots across daily, weekly, and monthly windows.
// The dashboard summarizes one of those windows alongside the ranked plans.
// When every plan is unlimited, the next expiry becomes the relevant deadline.
//
// Amount formatting delegates to the configured balance display, while expiration
// formatting uses localized minute-resolution dates. Progress width is capped at one
// hundred percent, but usage percentages used for sorting retain values above the limit.
// Remaining-day colors round partial days upward, with distinct three-day and seven-day
// warning thresholds.

// PERIODS determines display order and breaks ties between equally full windows
// on the same subscription.
const PERIODS = ['daily', 'weekly', 'monthly'] as const

// SubscriptionUsageWindow represents one positive quota and its usage snapshot.
export interface SubscriptionUsageWindow {
  key: (typeof PERIODS)[number] // subscription quota period identifier
  label: string // localized quota period label
  used: number // consumed quota amount USD
  limit: number // positive quota amount USD
  percentage: number // uncapped percentage for ranking
  remaining: number // nonnegative remaining quota USD
}

// SubscriptionUsage keeps a grant and its current quota periods together
// when the dashboard selects a summary and limits the visible list.
export interface SubscriptionUsage {
  subscription: UserSubscription // source subscription record
  windows: SubscriptionUsageWindow[] // periods in display order
  // peak is absent for unlimited subscriptions, which tie with unused
  // subscriptions in the list but have no fraction to summarize.
  peak: SubscriptionUsageWindow | undefined
}

// usagePercentage compares spending to a positive limit without capping
// overages. Scale before division so integer ratios like 29 out of 100
// stay at 29 when the dashboard truncates the displayed percentage.
function usagePercentage(used: number, limit: number): number {
  // Keep the same percentage units for ranking, warnings and bar widths.
  return (used * 100) / limit
}

// useSubscriptionUsage returns quota formatting and urgency helpers for subscription
// displays. Invoke it during setup with i18n available; amounts use configured balance
// presentation, and only positive quota windows participate in usage ranking.
export function useSubscriptionUsage() {
  const { t } = useI18n()
  const { formatBalanceAmount } = useBalanceDisplay()

  // usageWindows returns only the periods that can constrain spending. Missing
  // usage starts at zero, and a period without a positive limit contributes
  // neither a progress bar nor a candidate for the summary.
  function usageWindows(subscription: UserSubscription): SubscriptionUsageWindow[] {
    const windows: SubscriptionUsageWindow[] = []
    for (const key of PERIODS) {
      const limit = subscription[`${key}_limit_usd`]
      if (limit == null || limit <= 0) continue
      const used = subscription[`${key}_usage_usd`] ?? 0
      windows.push({
        key,
        label: t(`subscriptionProgress.${key}`),
        used,
        limit,
        percentage: usagePercentage(used, limit),
        // Overages exhaust the period without implying a negative allowance.
        remaining: Math.max(0, limit - used),
      })
    }
    return windows
  }

  // subscriptionUsage pairs a subscription with its most constrained period.
  // Equal fractions retain the shorter period, including when all usage is
  // zero. An unlimited plan has no peak.
  function subscriptionUsage(subscription: UserSubscription): SubscriptionUsage {
    const windows = usageWindows(subscription)
    let peak: SubscriptionUsageWindow | undefined
    for (const window of windows) {
      if (!peak || window.percentage > peak.percentage) peak = window
    }
    return { subscription, windows, peak }
  }

  // isUnlimited reports whether the subscription has no positive configured quota limits.
  function isUnlimited(subscription: UserSubscription): boolean {
    return usageWindows(subscription).length === 0
  }

  // rankByUsage computes each grant's windows once before comparing their
  // uncapped peaks. Stable sorting preserves server order for ties without
  // rearranging the store's shared array.
  function rankByUsage(subscriptions: UserSubscription[]): SubscriptionUsage[] {
    return subscriptions
      .map(subscriptionUsage)
      .sort((a, b) => (b.peak?.percentage ?? 0) - (a.peak?.percentage ?? 0))
  }

  // sortByUsage returns subscriptions in descending usage order, retaining
  // the original records. Callers can slice the sorted result without
  // changing the order in the shared store.
  function sortByUsage(subscriptions: UserSubscription[]): UserSubscription[] {
    return rankByUsage(subscriptions).map((row) => row.subscription)
  }

  // activeUsageOverview selects the account summary and ranked active plans.
  // A finite window with zero usage still has a remaining amount, even when
  // an unlimited grant precedes it in a tie. Only an entirely unlimited
  // account uses the earliest expiry as the summary.
  //
  // Select from the full list before the dashboard trims its preview. The
  // summary is absent when no plan is active, allowing shortcuts to occupy
  // the same space after loading.
  function activeUsageOverview(subscriptions: UserSubscription[]) {
    const plans = rankByUsage(subscriptions.filter((item) => item.status === 'active'))
    let summary = plans.find((item) => item.peak)
    if (!summary) {
      // Compare absolute expiry instants without disturbing the server's
      // ordering of equally ranked unlimited grants in the card.
      for (const plan of plans) {
        if (
          !summary ||
          Date.parse(plan.subscription.expires_at) < Date.parse(summary.subscription.expires_at)
        ) {
          summary = plan
        }
      }
    }
    return { plans, summary }
  }

  // formatUsagePercent truncates to whole percentage points for compact
  // labels. A nearly exhausted window must stay below one hundred until
  // the recorded usage actually reaches the limit.
  function formatUsagePercent(window: SubscriptionUsageWindow): string {
    // Match the subscription page's whole-percent display ceiling.
    return `${Math.min(100, Math.floor(window.percentage))}%`
  }

  // getProgressDotClass chooses the dot color from the subscription's highest qualifying
  // usage percentage. Unlimited subscriptions use emerald, and each limited
  // subscription matches the bar for its most constrained period.
  function getProgressDotClass(subscription: UserSubscription): string {
    const { peak } = subscriptionUsage(subscription)
    return peak ? getProgressBarClass(peak.used, peak.limit) : 'bg-emerald-500'
  }

  // getProgressBarClass chooses a bar color from one usage and limit pair.
  // Absent or zero limits use gray. Configured windows turn orange at
  // seventy percent and red at ninety percent.
  function getProgressBarClass(used: number, limit: number | null): string {
    if (!limit) return 'bg-gray-400'
    const percentage = usagePercentage(used, limit)
    // Red marks at least ninety percent used; orange marks seventy through below ninety.
    if (percentage >= 90) return 'bg-red-500'
    if (percentage >= 70) return 'bg-orange-500'
    return 'bg-green-500'
  }

  // getProgressWidth returns a CSS percentage capped at one hundred for the usage pair.
  // Falsy limits return zero width, and callers supply nonnegative usage because negative
  // percentages are not clamped.
  function getProgressWidth(used: number, limit: number | null): string {
    if (!limit) return '0%'
    // Cap the visual bar while retaining over-limit usage elsewhere.
    return `${Math.min(usagePercentage(used, limit), 100)}%`
  }

  // formatUsage renders used and limit amounts with two fractional digits. A null limit
  // displays the infinity symbol, while numeric limits use the same configured balance
  // formatting as usage.
  function formatUsage(used: number, limit: number | null): string {
    const usedValue = formatBalanceAmount(used, { fractionDigits: 2 })
    const limitValue = limit == null ? '∞' : formatBalanceAmount(limit, { fractionDigits: 2 })
    return `${usedValue}/${limitValue}`
  }

  // formatExpiration renders a localized subscription expiry label from a timestamp. If
  // the shared date formatter returns an empty result, this helper also returns an empty
  // display string.
  function formatExpiration(expiresAt: string): string {
    const time = formatDateTimeToMinute(expiresAt)
    return time ? t('subscriptionProgress.expiresAt', { time }) : ''
  }

  // getDaysRemainingClass selects urgency text classes from rounded-up days until
  // expiration. Three days or fewer, including expired subscriptions, use red; up to seven
  // days uses orange, and later dates use neutral text.
  function getDaysRemainingClass(expiresAt: string): string {
    // Round partial remaining days upward for expiry warnings.
    const days = Math.ceil((new Date(expiresAt).getTime() - Date.now()) / (1000 * 60 * 60 * 24))
    // Red covers three days or fewer; orange covers the remaining first week.
    if (days <= 3) return 'text-red-600 dark:text-red-400'
    if (days <= 7) return 'text-orange-600 dark:text-orange-400'
    return 'text-gray-500 dark:text-dark-400'
  }

  return {
    activeUsageOverview,
    formatUsagePercent,
    usageWindows,
    isUnlimited,
    sortByUsage,
    getProgressDotClass,
    getProgressBarClass,
    getProgressWidth,
    formatUsage,
    formatExpiration,
    getDaysRemainingClass,
  }
}
