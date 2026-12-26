<template>
  <button
    type="button"
    class="inline-flex items-center gap-0.5 rounded-compact px-1.5 py-0.5 text-xs font-medium text-ink-ui transition-colors duration-fast enabled:hover:bg-surface-hover enabled:hover:text-primary-700 disabled:cursor-not-allowed disabled:opacity-50 dark:enabled:hover:text-primary-500"
    :disabled="loading"
  >
    <Icon name="refresh" size="xs" :class="{ 'animate-spin': loading }" :stroke-width="2" />
    {{ t('admin.providers.usageWindow.activeQuery') }}
  </button>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'

// ProviderUsageQueryButton.vue presents the inline query action across provider usage cells.
// Each cell supplies its own click handler and optional accessible label on the root button.
defineProps<{
  loading: boolean // Disable repeated queries while the refresh icon spins.
}>()

const { t } = useI18n()
</script>
