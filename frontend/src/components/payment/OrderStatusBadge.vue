<template>
  <span
    class="inline-flex items-center rounded-full px-2.5 py-0.5 text-xs font-medium"
    :class="statusClass"
  >
    {{ statusLabel }}
  </span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { OrderStatus } from '@/api/payment.types'

/**
 * OrderStatusBadge.vue renders a localized label and color for each payment order status.
 * Its presentation distinguishes payment collection, fulfillment, and refund progress; an
 * unknown runtime status remains visible as its supplied text with neutral styling.
 */

const props = defineProps<{
  status: OrderStatus // server payment order status
}>()

const { t } = useI18n()

// Each known lifecycle status retains its own translated label, including separate collection,
// fulfillment, and refund states.
const statusMap: Record<
  OrderStatus,
  {
    key: string // localized tab or status key

    class: string // status badge appearance classes
  }
> = {
  PENDING: {
    key: 'payment.status.pending',
    class: 'bg-yellow-100 text-yellow-800 dark:bg-yellow-900/30 dark:text-yellow-400',
  },
  PROCESSING: {
    key: 'payment.status.processing',
    class: 'bg-cyan-100 text-cyan-800 dark:bg-cyan-900/30 dark:text-cyan-400',
  },
  PAID: {
    key: 'payment.status.paid',
    class: 'bg-blue-100 text-blue-800 dark:bg-blue-900/30 dark:text-blue-400',
  },
  RECHARGING: {
    key: 'payment.status.recharging',
    class: 'bg-blue-100 text-blue-800 dark:bg-blue-900/30 dark:text-blue-400',
  },
  COMPLETED: {
    key: 'payment.status.completed',
    class: 'bg-green-100 text-green-800 dark:bg-green-900/30 dark:text-green-400',
  },
  EXPIRED: {
    key: 'payment.status.expired',
    class: 'bg-surface-subtle text-gray-800 dark:text-gray-400',
  },
  CANCELLED: {
    key: 'payment.status.cancelled',
    class: 'bg-surface-subtle text-gray-800 dark:text-gray-400',
  },
  FAILED: {
    key: 'payment.status.failed',
    class: 'bg-red-100 text-red-800 dark:bg-red-900/30 dark:text-red-400',
  },
  REFUND_REQUESTED: {
    key: 'payment.status.refund_requested',
    class: 'bg-orange-100 text-orange-800 dark:bg-orange-900/30 dark:text-orange-400',
  },
  REFUNDING: {
    key: 'payment.status.refunding',
    class: 'bg-orange-100 text-orange-800 dark:bg-orange-900/30 dark:text-orange-400',
  },
  REFUND_PENDING: {
    key: 'payment.status.refund_pending',
    class: 'bg-orange-100 text-orange-800 dark:bg-orange-900/30 dark:text-orange-400',
  },
  REFUNDED: {
    key: 'payment.status.refunded',
    class: 'bg-purple-100 text-purple-800 dark:bg-purple-900/30 dark:text-purple-400',
  },
  PARTIALLY_REFUNDED: {
    key: 'payment.status.partially_refunded',
    class: 'bg-purple-100 text-purple-800 dark:bg-purple-900/30 dark:text-purple-400',
  },
  REFUND_FAILED: {
    key: 'payment.status.refund_failed',
    class: 'bg-red-100 text-red-800 dark:bg-red-900/30 dark:text-red-400',
  },
}

const statusLabel = computed(() => {
  const entry = statusMap[props.status]
  return entry ? t(entry.key) : props.status
})

const statusClass = computed(() => {
  const entry = statusMap[props.status]
  return entry?.class ?? 'bg-surface-subtle text-gray-800 dark:text-gray-400'
})
</script>
