<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import Skeleton from './Skeleton.vue'

// DashboardSkeleton.vue reserves the summary card grid during the first request.
// The dashboard keeps its actual filters and each chart owns its loading state.

/**
 * The i18n translator resolves this component's message keys using the current
 * application locale and its configured translation catalog.
 */
const { t } = useI18n()
</script>

<template>
  <div
    class="grid grid-cols-2 gap-4 lg:grid-cols-4"
    role="status"
    :aria-label="t('common.loading')"
    aria-busy="true"
    data-testid="dashboard-skeleton"
  >
    <div v-for="card in 8" :key="card" class="card p-4" aria-hidden="true">
      <div class="flex flex-col gap-2 lg:flex-row lg:items-center">
        <Skeleton :width="34" :height="34" class="shrink-0 self-start rounded-control" />
        <div class="min-w-0 flex-1 space-y-2 py-0.5">
          <Skeleton :width="86" :height="12" class="max-w-full" />
          <Skeleton :width="58" :height="20" class="max-w-full" />
          <Skeleton :width="74" :height="12" class="max-w-full" />
        </div>
      </div>
    </div>
  </div>
</template>
