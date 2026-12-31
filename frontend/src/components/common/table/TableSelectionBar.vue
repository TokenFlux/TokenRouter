<template>
  <div
    v-if="count > 0"
    class="mt-2 flex flex-wrap items-center justify-between gap-2 rounded-surface border border-black/8 bg-surface px-3 py-2 sm:px-4 dark:border-dark-600"
    data-test="table-selection-bar"
  >
    <div
      class="flex min-w-0 flex-wrap items-center gap-x-3 text-sm max-sm:w-full max-sm:justify-between"
    >
      <span class="font-medium text-ink" role="status">{{ summary }}</span>
      <div class="selection-links flex flex-wrap items-center gap-x-3">
        <button
          type="button"
          data-test="select-page"
          :disabled="pageDisabled"
          @click="emit('select-page')"
        >
          {{ t('common.selectCurrentPage') }}
        </button>
        <slot name="selection" />
        <button type="button" data-test="clear-selection" @click="emit('clear')">
          {{ t('common.clearSelection') }}
        </button>
      </div>
    </div>
    <div
      v-if="$slots.default"
      class="selection-actions flex min-w-0 flex-wrap items-center gap-2 empty:hidden max-sm:w-full"
    >
      <slot />
    </div>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'

// TableSelectionBar.vue groups the current selection and its actions below
// list filters. Pages own the selected IDs and any wider result-set actions.

// @project-doc docs/architecture/frontend_ui_conventions.md#table_selection
defineProps<{
  count: number // Selected records across all pages.
  summary: string // Localized count including the record type.
  pageDisabled?: boolean // Current page is empty or being replaced.
}>()

const emit = defineEmits<{
  'select-page': [] // Add visible records without dropping off-page selections.
  clear: [] // Clear the full selection.
}>()
const { t } = useI18n()
</script>

<style scoped>
.selection-links :deep(button) {
  @apply min-h-8 whitespace-nowrap text-ink-secondary underline-offset-4 transition-colors duration-fast enabled:hover:text-ink enabled:hover:underline disabled:cursor-not-allowed disabled:opacity-60;
}

.selection-actions :deep(.btn) {
  @apply max-sm:min-h-9 max-sm:flex-auto max-xl:px-2;
}
</style>
