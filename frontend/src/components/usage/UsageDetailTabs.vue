<template>
  <div
    class="flex flex-wrap items-center border-b border-black/6 px-2 dark:border-dark-700 sm:px-4"
    role="tablist"
  >
    <button
      v-for="tab in tabs"
      :key="tab.key"
      type="button"
      role="tab"
      :aria-selected="active === tab.key"
      data-testid="usage-detail-tab"
      class="-mb-px inline-flex h-9 items-center gap-1.5 border-b-2 px-3 py-1.5 text-sm font-medium transition-colors sm:px-4"
      :class="
        active === tab.key
          ? 'border-primary-500 text-primary-700 dark:text-primary-400'
          : 'border-transparent text-gray-500 hover:bg-surface-hover hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200'
      "
      @click="emit('select', tab.key)"
    >
      <Icon :name="tab.icon" size="sm" />
      {{ tab.label }}
    </button>
  </div>
</template>

<script setup lang="ts" generic="K extends string">
import Icon from '@/components/icons/Icon.vue'
import type { IconName } from '@/components/icons/registry'

/**
 * UsageDetailTabs.vue renders the underline tab track that opens the usage filter
 * card on both the admin and user usage pages. The parent owns the active key and
 * decides what selecting a tab loads.
 */

/**
 * UsageDetailTab describes one tab's key, visible label, and leading icon.
 */
export interface UsageDetailTab<T extends string> {
  key: T /* tab identity emitted on selection */
  label: string /* visible tab label */
  icon: IconName /* leading icon */
}

/**
 * props supplies the ordered tabs and the parent-owned active key.
 */
defineProps<{
  tabs: readonly UsageDetailTab<K>[] /* ordered tab definitions */
  active: K /* currently selected tab key */
}>()

/**
 * emit reports the tab the user selected; the parent applies the change.
 */
const emit = defineEmits<{
  (e: 'select', key: K): void
}>()
</script>
