<template>
  <!-- Two 160px cards fit once the phone has room for both gutters and the gap. -->
  <div
    class="order-stats grid grid-cols-1 gap-4 min-[368px]:grid-cols-2 md:grid-cols-6 xl:grid-cols-[1fr_1.15fr_0.95fr_1fr_1.25fr]"
  >
    <section
      v-for="card in cards"
      :key="card.icon"
      class="card row-span-2 grid min-w-0 grid-rows-subgrid gap-y-3 p-4 md:max-xl:col-span-2"
    >
      <div class="flex min-w-0 items-center gap-2">
        <span
          class="flex size-7 shrink-0 items-center justify-center rounded-control"
          :class="card.color"
        >
          <Icon :name="card.icon" size="sm" :stroke-width="2" :animate-on-hover="false" />
        </span>
        <h3 class="min-w-0 text-xs font-semibold text-ink-ui [overflow-wrap:anywhere] sm:text-sm">
          {{ card.title }}
        </h3>
        <span v-if="card.note" class="ml-auto shrink-0 text-xs tabular-nums text-ink-secondary">
          {{ card.note }}
        </span>
      </div>
      <dl v-if="stats" class="space-y-1">
        <div
          v-for="row in card.rows"
          :key="row.label"
          class="flex flex-wrap items-baseline justify-between gap-x-1"
        >
          <dt class="text-xs font-medium text-ink-secondary">{{ row.label }}</dt>
          <dd
            class="ml-auto min-w-0 text-right text-base font-semibold tabular-nums [overflow-wrap:anywhere] md:text-lg md:leading-6"
            :class="row.value == null ? 'text-ink-muted' : 'text-ink'"
          >
            {{ row.value ?? '—' }}
          </dd>
        </div>
      </dl>
      <div v-else class="space-y-1" aria-hidden="true">
        <div v-for="line in 2" :key="line" class="flex h-6 items-center justify-between">
          <Skeleton :width="32" :height="12" />
          <Skeleton width="50%" :height="18" />
        </div>
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { CurrencyAmounts, DashboardStats } from '@/api/payment.types'
import Skeleton from '@/components/common/Skeleton.vue'
import Icon from '@/components/icons/Icon.vue'
import type { IconName } from '@/components/icons/registry'
import { useBalanceDisplay } from '@/composables/useBalanceDisplay'
import { DEFAULT_PAYMENT_CURRENCY, paymentCurrencyFractionDigits } from '@/utils/payment/currency'

// OrderStatsCards.vue aligns payment metrics by currency and keeps today's order count
// separate from the selected range and the subset used to calculate purchase prices.

// Null stats reserve the same card headings and grid during the initial request.
const props = defineProps<{ stats: DashboardStats | null }>()
const { t, locale } = useI18n()
const { balanceUnitName } = useBalanceDisplay()

// StatCard presents currency amounts or counts with a shared label and value layout.
interface StatCard {
  title: string // Localized metric name.
  icon: IconName // Stable identifier and heading glyph.
  color: string // Theme-aware icon colors.
  note?: string // Number of orders included in the unit price.
  rows: { label: string; value: string | null }[] // Null indicates an absent currency.
}

// @project-doc docs/domains/payments_and_entitlements.md#payment_statistics_units
// All money cards use the same currency order. A missing currency is distinct from
// a recorded zero, and an entirely empty dashboard retains its default currency.
const cards = computed<StatCard[]>(() => {
  const stats = props.stats
  const prices = stats?.avg_reasoning_point_purchase_unit_price
  const currencies = Object.keys({
    ...stats?.today_amount,
    ...stats?.total_amount,
    ...stats?.avg_amount,
    ...prices,
  }).sort()
  const empty = currencies.length === 0
  if (empty) currencies.push(DEFAULT_PAYMENT_CURRENCY)

  // The currency code is the row label, so the value needs only localized digits.
  // Unit prices always retain four decimals, independent of the payment currency.
  function amountRows(amounts: CurrencyAmounts | undefined, unitPrice = false) {
    return currencies.map((currency) => {
      const amount = empty ? 0 : amounts?.[currency]
      const digits = unitPrice ? 4 : paymentCurrencyFractionDigits(currency)
      return {
        label: currency,
        value:
          amount == null
            ? null
            : amount.toLocaleString(locale.value, {
                minimumFractionDigits: digits,
                maximumFractionDigits: digits,
              }),
      }
    })
  }

  return [
    {
      title: t('payment.admin.todayRevenue'),
      icon: 'dollar',
      color: 'bg-emerald-100 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-400',
      rows: amountRows(stats?.today_amount),
    },
    {
      title: t('payment.admin.totalRevenue'),
      icon: 'creditCard',
      color: 'bg-blue-100 text-blue-700 dark:bg-blue-900/30 dark:text-blue-400',
      rows: amountRows(stats?.total_amount),
    },
    {
      title: t('payment.admin.orderCount'),
      icon: 'order',
      color: 'bg-purple-100 text-purple-700 dark:bg-purple-900/30 dark:text-purple-400',
      rows: [
        {
          label: t('common.today'),
          value: stats?.today_count.toLocaleString(locale.value) ?? null,
        },
        {
          label: t('payment.admin.selectedPeriod'),
          value: stats?.total_count.toLocaleString(locale.value) ?? null,
        },
      ],
    },
    {
      title: t('payment.admin.avgAmount'),
      icon: 'calculator',
      color: 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-400',
      rows: amountRows(stats?.avg_amount),
    },
    {
      title: t('payment.admin.avgBalanceUnitPurchaseUnitPrice', {
        unitName: balanceUnitName.value,
      }),
      icon: 'brain',
      color: 'bg-sky-100 text-sky-700 dark:bg-sky-900/30 dark:text-sky-400',
      note: stats
        ? t(
            'payment.admin.purchaseOrderCount',
            {
              total: stats.reasoning_point_purchase_order_count.toLocaleString(locale.value),
            },
            stats.reasoning_point_purchase_order_count,
          )
        : undefined,
      rows: amountRows(prices, true),
    },
  ]
})
</script>

<style scoped>
/* Keep the fifth card full width on phones and balance the tablet rows as three plus two. */
.order-stats > :last-child {
  @apply max-md:col-span-full;
}

.order-stats > :nth-last-child(-n + 2) {
  @apply md:max-xl:col-span-3;
}
</style>
