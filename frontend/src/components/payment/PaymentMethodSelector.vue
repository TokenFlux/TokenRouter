<template>
  <!-- Wider cards leave room for fee terms, and administrator-defined EasyPay methods wrap into additional rows. -->
  <div data-testid="payment-method-grid" class="grid grid-cols-1 gap-2 sm:grid-cols-2">
    <button
      v-for="method in sortedMethods"
      :key="method.type"
      type="button"
      :title="methodTitle(method)"
      :disabled="!method.available"
      :aria-pressed="selected === method.type"
      :class="[
        'flex min-h-14 min-w-0 items-center gap-3 rounded-control border px-3 py-2 text-left',
        !method.available
          ? 'cursor-not-allowed border-gray-200 bg-surface-subtle opacity-50 dark:border-dark-700'
          : selected === method.type
            ? 'border-gray-300 bg-surface-subtle text-gray-900 dark:border-dark-500 dark:text-white'
            : 'border-gray-200 bg-surface text-gray-700 hover:border-gray-300 hover:bg-surface-hover dark:border-dark-600 dark:text-dark-100 dark:hover:border-dark-500',
      ]"
      @click="method.available && emit('select', selected === method.type ? '' : method.type)"
    >
      <Icon
        v-if="method.type === 'epusdt'"
        name="recharge"
        size="lg"
        class="h-6 w-6 shrink-0 text-gray-600 dark:text-dark-300"
        :animate-on-hover="false"
      />
      <img
        v-else
        :src="paymentMethodIconUrl(method.type)"
        :alt="methodLabel(method)"
        class="h-6 w-6 shrink-0 object-contain"
      />
      <span class="flex min-w-0 flex-1 flex-col gap-0.5">
        <span
          data-testid="payment-method-label"
          class="block w-full truncate text-sm font-semibold"
        >
          {{ methodLabel(method) }}
        </span>
        <span
          v-if="!method.available && method.unavailable_reason"
          data-testid="payment-method-unavailable-reason"
          class="truncate text-xs text-amber-600 dark:text-amber-400"
        >
          {{ method.unavailable_reason }}
        </span>
        <span v-else-if="methodFeeLabel(method)" class="text-xs text-gray-500 dark:text-dark-400">
          {{ methodFeeLabel(method) }}
        </span>
      </span>
      <!-- Keep the check in the flex row so a wrapped fee never overlaps it. -->
      <Icon
        v-if="selected === method.type && method.available"
        name="check"
        size="sm"
        class="shrink-0 text-emerald-700 dark:text-emerald-400"
        :stroke-width="3"
        :animate-on-hover="false"
      />
    </button>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { formatPaymentAmount } from '@/utils/payment/currency'
import { METHOD_ORDER, paymentMethodIconUrl } from '@/utils/payment/paymentMethods'

/**
 * PaymentMethodSelector.vue renders available payment methods with settlement-currency fees,
 * icons, disabled-reason hints, and controlled selection. Clicking the selected available
 * method requests an empty selection. Built-in wallets share artwork with their direct
 * aliases, while custom methods keep their labels and use the generic payment icon.
 */

/**
 * PaymentMethodOption carries one method's display name, settlement currency, fee preview,
 * and availability state.
 */
export interface PaymentMethodOption {
  type: string // visible payment method code
  currency?: string // method settlement ISO currency
  fee_fixed: number // fixed fee display amount
  display_name?: string // configured optional display label
  fee_rate: number // percentage fee display rate
  available: boolean // current checkout eligibility
  unavailable_reason?: string // localized reason when disabled
}

const props = defineProps<{
  methods: PaymentMethodOption[] // offered checkout payment methods
  // selected holds the checkout method code, or an empty string when no card is pressed.
  selected: string
}>()

const emit = defineEmits<{
  // select requests the clicked method code or an empty string to clear the current choice.
  select: [type: string]
}>()

const { t } = useI18n()

// Sorting copies the input array so the selector can order cards without changing the checkout
// page's method collection.
const sortedMethods = computed(() => {
  const order: readonly string[] = METHOD_ORDER
  return [...props.methods].sort((a, b) => {
    const ai = order.indexOf(a.type)
    const bi = order.indexOf(b.type)
    return (ai === -1 ? 999 : ai) - (bi === -1 ? 999 : bi)
  })
})

/**
 * methodLabel prefers the configured display name and otherwise resolves its localized
 * method label. Unknown translation keys use the supplied method code, so custom methods
 * remain identifiable in the selector.
 */
function methodLabel(method: PaymentMethodOption): string {
  return method.display_name || t(`payment.methods.${method.type}`, method.type)
}

/**
 * methodTitle combines the visible method label with any unavailable reason so hovered
 * disabled cards explain why selection is blocked even when narrow columns truncate text.
 */
function methodTitle(method: PaymentMethodOption): string {
  const label = methodLabel(method)
  if (!method.available && method.unavailable_reason) {
    return `${label} (${method.unavailable_reason})`
  }
  return label
}

/**
 * methodFeeLabel joins positive fixed and percentage fees for display. Fixed fees format in
 * the method's settlement currency, and a method with no positive fee returns an empty label.
 */
function methodFeeLabel(method: PaymentMethodOption): string {
  const parts: string[] = []
  if ((method.fee_fixed || 0) > 0) {
    parts.push(formatPaymentAmount(method.fee_fixed, method.currency))
  }
  if ((method.fee_rate || 0) > 0) parts.push(`${method.fee_rate}%`)
  if (parts.length === 0) return ''
  return `${t('payment.fee')} ${parts.join(' + ')}`
}
</script>
