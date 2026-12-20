<template>
  <span
    class="inline-flex items-center gap-1.5 rounded-full px-3 py-1 text-xs font-semibold ring-1 ring-inset ring-black/8 dark:ring-dark-500"
    :class="icon ? getBillingModeBadgeClass(mode) : 'badge-gray'"
  >
    <Icon v-if="icon" :name="icon" class="size-3.5" :animate-on-hover="false" />
    <span class="self-baseline">{{ label }}</span>
  </span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { getBillingModeBadgeClass } from '@/utils/billingMode'
import { BILLING_MODE_ICONS } from './filterOptionIcons'

// BillingModeBadge.vue pairs pricing filter icons with usage colors in catalog rows and details.

// The catalog may return modes that are newer than the client.
const props = defineProps<{ mode: string /* pricing mode identifier */ }>()

// Unknown modes retain their original identifier and a neutral badge.
const { t } = useI18n()
const label = computed(() => t(`admin.pricing.defaults.modes.${props.mode}`, props.mode))
const icon = computed(() => {
  const name = BILLING_MODE_ICONS[props.mode]
  return typeof name === 'string' ? name : undefined
})
</script>
