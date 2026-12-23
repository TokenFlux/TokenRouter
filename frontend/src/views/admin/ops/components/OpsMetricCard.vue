<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import HelpTooltip from '@/components/common/HelpTooltip.vue'
import Icon from '@/components/icons/Icon.vue'

// OpsMetricCard.vue keeps the headline value and its context together. The
// entire metric opens its own records, independently of its help trigger.
defineProps<{
  title: string // Visible metric name.
  hint: string // Explanation of the measurement.
  value: string // Formatted value, including any unit.
  tone?: string // Color of the value when a threshold applies.
  fullscreen?: boolean // Hide drilldowns on the wallboard.
}>()
const emit = defineEmits<{
  details: [] // Open the metric's own drilldown.
}>()
const { t } = useI18n()
</script>

<template>
  <div class="relative flex min-w-0 flex-col gap-1">
    <div class="flex items-center gap-1 text-sm font-medium text-ink-ui">
      <h3 class="min-w-0">{{ title }}</h3>
      <HelpTooltip
        v-if="!fullscreen"
        class="z-10"
        trigger="both"
        :closable="false"
        :content="hint"
      />
    </div>
    <div class="flex items-center gap-1 text-xl font-bold sm:text-2xl" :class="tone || 'text-ink'">
      {{ value }}
      <button
        v-if="!fullscreen"
        type="button"
        class="flex shrink-0 items-center text-ink-muted transition-colors after:absolute after:inset-0 after:rounded-control hover:text-ink focus-visible:after:ring-2 focus-visible:after:ring-primary-500"
        :aria-label="t('admin.ops.metricDetails', { metric: title })"
        @click="emit('details')"
        ><Icon name="chevronRight" size="sm"
      /></button>
    </div>
    <div class="flex flex-wrap gap-x-2 gap-y-1 text-xs text-ink-secondary">
      <slot />
    </div>
  </div>
</template>

<style scoped>
:slotted(span) {
  @apply inline-flex items-baseline gap-1;
}
:deep(strong) {
  @apply font-semibold text-ink-ui;
}
</style>
