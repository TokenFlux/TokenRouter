<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import OpsOverviewGrid from './OpsOverviewGrid.vue'

// OpsDashboardSkeleton.vue renders placeholder cards while the Ops dashboard
// obtains its initial data. The fullscreen input selects the corresponding
// dashboard spacing and dimensions so loading content occupies the same layout
// regions as the populated screen.

// Props selects the dashboard layout represented by the loading placeholders.
interface Props {
  fullscreen?: boolean // expanded dashboard layout flag
}

// props supplies fullscreen layout state used by the skeleton template during
// initial loading.
const props = withDefaults(defineProps<Props>(), {
  fullscreen: false,
})
// The translator supplies the status label for the initial dashboard skeleton.
const { t } = useI18n()
</script>

<template>
  <div
    class="space-y-4"
    role="status"
    :aria-label="t('common.loading')"
    aria-busy="true"
    data-loading-skeleton
  >
    <div class="space-y-4" aria-hidden="true">
      <!-- Header (matches OpsDashboardHeader + overview blocks) -->
      <div
        :class="[
          'rounded-surface bg-surface shadow-sm ring-1 ring-gray-900/5 dark:ring-dark-700',
          props.fullscreen ? 'p-4 md:p-8' : 'p-4 sm:p-6',
        ]"
      >
        <div
          class="flex flex-wrap items-center justify-between gap-2 border-b border-gray-100 pb-4 dark:border-dark-700"
        >
          <div class="flex flex-wrap items-center gap-2">
            <div v-if="!fullscreen" class="h-9 w-9 skeleton rounded-control"></div>
            <div v-if="!fullscreen" class="h-9 w-9 skeleton rounded-control"></div>
            <div class="h-4 w-24 skeleton rounded-compact"></div>
          </div>
          <div class="ml-auto flex flex-wrap items-center gap-2">
            <div v-if="!fullscreen" class="h-9 w-24 skeleton rounded-control"></div>
            <div v-if="!fullscreen" class="h-9 w-20 skeleton rounded-control"></div>
            <div class="h-9 w-9 skeleton rounded-control"></div>
          </div>
        </div>

        <OpsOverviewGrid class="mt-4">
          <template #health><div class="h-14 skeleton rounded-control"></div></template>
          <template #metrics>
            <div v-for="i in 4" :key="i" class="h-20 skeleton rounded-control"></div>
          </template>
          <template #traffic><div class="h-28 skeleton rounded-control"></div></template>
          <template #latency
            ><div class="timing-placeholder skeleton rounded-control"></div
          ></template>
          <template #resources>
            <div
              v-for="i in 7"
              :key="i"
              class="resource-placeholder skeleton rounded-control"
            ></div>
          </template>
        </OpsOverviewGrid>
      </div>

      <!-- Row: Concurrency + Throughput (matches OpsDashboard.vue) -->
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <div
          :class="[
            'min-h-[360px] rounded-surface bg-surface shadow-sm ring-1 ring-gray-900/5 dark:ring-dark-700 xl:col-span-1',
            props.fullscreen ? 'p-8' : 'p-6',
          ]"
        >
          <div class="h-4 w-44 max-w-full skeleton rounded-compact"></div>
          <div class="mt-6 h-72 skeleton rounded-surface"></div>
        </div>
        <div
          :class="[
            'min-h-[360px] rounded-surface bg-surface shadow-sm ring-1 ring-gray-900/5 dark:ring-dark-700 xl:col-span-1',
            props.fullscreen ? 'p-8' : 'p-6',
          ]"
        >
          <div class="h-4 w-44 max-w-full skeleton rounded-compact"></div>
          <div class="mt-6 h-72 skeleton rounded-surface"></div>
        </div>
        <div
          :class="[
            'min-h-[360px] rounded-surface bg-surface shadow-sm ring-1 ring-gray-900/5 dark:ring-dark-700 sm:col-span-2',
            props.fullscreen ? 'p-8' : 'p-6',
          ]"
        >
          <div class="h-4 w-56 skeleton rounded-compact"></div>
          <div class="mt-6 h-72 skeleton rounded-surface"></div>
        </div>
      </div>

      <!-- Row: Visual Analysis (baseline 3-up grid) -->
      <div class="grid grid-cols-1 gap-4 md:grid-cols-3">
        <div
          v-for="i in 3"
          :key="i"
          :class="[
            'rounded-surface bg-surface shadow-sm ring-1 ring-gray-900/5 dark:ring-dark-700',
            props.fullscreen ? 'p-8' : 'p-6',
          ]"
        >
          <div class="h-4 w-44 max-w-full skeleton rounded-compact"></div>
          <div class="mt-6 h-56 skeleton rounded-surface"></div>
        </div>
      </div>

      <!-- Alert Events -->
      <div
        :class="[
          'rounded-surface bg-surface shadow-sm ring-1 ring-gray-900/5 dark:ring-dark-700',
          props.fullscreen ? 'p-8' : 'p-6',
        ]"
      >
        <div class="flex items-center justify-between gap-2">
          <div class="min-w-0 flex-1 space-y-1">
            <div class="h-4 w-20 skeleton rounded-compact"></div>
            <div class="h-3 w-64 max-w-full skeleton rounded-compact"></div>
          </div>
          <div v-for="i in 2" :key="i" class="h-9 w-9 skeleton rounded-control"></div>
        </div>
        <div class="mt-4 space-y-2">
          <div
            v-for="i in 6"
            :key="i"
            class="flex items-center justify-between gap-4 rounded-surface border border-gray-200/70 bg-surface-subtle p-4 dark:border-dark-700"
          >
            <div class="min-w-0 flex-1 space-y-2">
              <div class="h-3 w-56 max-w-full skeleton rounded-compact"></div>
              <div class="h-3 w-80 max-w-full skeleton rounded-compact"></div>
            </div>
            <div class="h-7 w-20 skeleton rounded-surface"></div>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.resource-placeholder {
  @apply h-7;
}
@container (min-width: 54rem) {
  .resource-placeholder {
    @apply h-16;
  }
}
.timing-placeholder {
  @apply h-28;
}
@container (width < 29rem) {
  .timing-placeholder {
    @apply h-56;
  }
}
</style>
