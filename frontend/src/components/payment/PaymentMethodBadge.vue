<template>
  <span
    class="inline-flex max-w-full items-center gap-1.5 rounded-compact px-2 py-0.5 align-middle text-xs font-medium ring-1 ring-inset"
    :class="appearance.badgeClass"
  >
    <Icon
      v-if="'icon' in appearance"
      :name="appearance.icon"
      size="sm"
      class="shrink-0"
      :animate-on-hover="false"
    />
    <img v-else :src="appearance.logo" alt="" class="size-4 shrink-0 select-none object-contain" />
    <span class="max-w-48 truncate" :title="label">{{ label }}</span>
  </span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { paymentMethodAppearance } from '@/utils/payment/paymentMethods'

// PaymentMethodBadge.vue pairs an order's recorded payment method with its
// localized label and wallet artwork. Custom methods keep their original code.

const props = defineProps<{
  method: string // Payment method code recorded on the order.
}>()
const { t } = useI18n()

const appearance = computed(() => paymentMethodAppearance(props.method))
const label = computed(() => t(`payment.methods.${props.method}`, props.method))
</script>
