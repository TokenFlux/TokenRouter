<template>
  <div
    class="flex min-h-[61px] flex-wrap items-center justify-between gap-2 border-b border-gray-100 px-6 py-4 dark:border-dark-700"
  >
    <h2 class="flex items-center gap-2 text-lg font-semibold text-ink">
      {{ t('subscriptionProgress.title') }}
      <span
        class="rounded-compact bg-surface-badge px-2 py-0.5 text-xs font-medium tabular-nums text-ink-secondary"
      >
        {{ plans.length }}
      </span>
    </h2>
    <router-link
      to="/subscriptions"
      class="inline-flex shrink-0 items-center gap-1 text-xs font-medium text-link"
      :aria-label="t('subscriptionProgress.viewAll')"
    >
      {{ t('dashboard.subscription.viewAll') }}
      <Icon name="chevronRight" size="xs" :animate-on-hover="false" />
    </router-link>
  </div>

  <ol class="divide-y divide-gray-100 px-4 dark:divide-dark-700">
    <li
      v-for="{ subscription, windows } in visiblePlans"
      :key="subscription.id"
      class="space-y-3 py-4"
    >
      <div class="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
        <h3 class="min-w-0 break-words text-sm font-semibold text-ink">
          {{ subscription.plan?.name || `Plan #${subscription.plan_id}` }}
        </h3>
        <time
          class="text-xs tabular-nums"
          :class="getDaysRemainingClass(subscription.expires_at)"
          :datetime="subscription.expires_at"
        >
          {{
            t('dashboard.subscription.periodEnds', {
              time: formatDateTimeToMinute(subscription.expires_at),
            })
          }}
        </time>
      </div>

      <div v-if="!windows.length" class="flex items-center gap-2 text-sm text-ink-secondary">
        <span aria-hidden="true" class="text-lg text-emerald-600 dark:text-emerald-400">∞</span>
        {{ t('subscriptionProgress.unlimited') }}
      </div>
      <div v-for="window in windows" :key="window.key" class="space-y-1 text-xs tabular-nums">
        <div
          class="flex flex-wrap items-baseline justify-between gap-x-2 gap-y-1 text-ink-secondary"
        >
          <span>{{ t(`dashboard.subscription.${window.key}`) }}</span>
          <span class="ml-auto flex min-w-0 flex-wrap justify-end gap-x-1">
            <span class="font-medium text-ink">{{ formatBalanceAmount(window.used) }}</span>
            <span>/ {{ formatBalanceAmount(window.limit) }}</span>
          </span>
        </div>
        <div class="flex items-center gap-2">
          <div
            class="h-1.5 flex-1 overflow-hidden rounded-full bg-surface-strong"
            aria-hidden="true"
          >
            <div
              class="h-full rounded-full transition-[width,background-color] duration-layout"
              :class="getProgressBarClass(window.used, window.limit)"
              :style="{ width: getProgressWidth(window.used, window.limit) }"
            />
          </div>
          <span v-if="window.remaining === 0" class="font-medium text-red-600 dark:text-red-400">
            {{ t('dashboard.subscription.usedUp') }}
          </span>
          <span v-else class="w-10 text-right text-ink-secondary">
            {{ formatUsagePercent(window) }}
          </span>
        </div>
      </div>
    </li>
  </ol>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { useBalanceDisplay } from '@/composables/useBalanceDisplay'
import { useSubscriptionUsage, type SubscriptionUsage } from '@/composables/useSubscriptionUsage'
import { formatDateTimeToMinute } from '@/utils/format'

// UserDashboardSubscriptions.vue displays current quota periods for the
// most constrained active subscriptions. The heading counts every active
// grant and links to the full list. Each date belongs to the current
// grant, so a queued renewal cannot extend the displayed quota period.

// props carries the same ordered snapshots that the dashboard uses for
// its heading, including plans outside the visible preview.
const props = defineProps<{
  plans: SubscriptionUsage[] // active grants in usage order
}>()

// Shared quota colors and account units keep the display consistent with
// the subscription details available from the site header.
const { t } = useI18n()
const { formatBalanceAmount } = useBalanceDisplay()
const { formatUsagePercent, getDaysRemainingClass, getProgressBarClass, getProgressWidth } =
  useSubscriptionUsage()

// visiblePlans limits the preview to two grants so additional subscriptions
// do not push quick actions further down the dashboard.
const visiblePlans = computed(() => props.plans.slice(0, 2))
</script>
