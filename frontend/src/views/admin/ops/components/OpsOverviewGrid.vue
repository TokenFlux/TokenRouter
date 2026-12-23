<!-- OpsOverviewGrid.vue keeps the skeleton and dashboard in the same reading
     order. Container widths account for the sidebar and fullscreen mode. -->
<template>
  <div class="overview">
    <div class="overview-health"><slot name="health" /></div>
    <div class="overview-metrics"><slot name="metrics" /></div>
    <div class="overview-comparisons">
      <div class="overview-live"><slot name="traffic" /></div>
      <div class="overview-latency"><slot name="latency" /></div>
    </div>
    <div class="overview-resources"><slot name="resources" /></div>
  </div>
</template>

<style scoped>
.overview {
  @apply flex min-w-0 flex-col gap-4 tabular-nums;
  container-type: inline-size;
}

.overview-metrics {
  @apply grid grid-cols-2 gap-4;
  @apply border-t border-black/6 pt-4 dark:border-dark-700;
}

.overview-comparisons {
  @apply grid grid-cols-1 gap-4;
}

.overview-live,
.overview-latency {
  @apply min-w-0 rounded-surface border border-gray-200/70 bg-surface-subtle p-4 dark:border-dark-700;
  container-type: inline-size;
}

.overview-resources {
  @apply grid grid-cols-1 gap-x-4 gap-y-1;
}

@container (min-width: 41rem) {
  .overview-resources {
    @apply grid-cols-2;
  }
  .overview-metrics {
    @apply grid-cols-4;
  }
  .overview-metrics > :deep(:not(:first-child)) {
    @apply border-l border-black/6 pl-4 dark:border-dark-700;
  }
}

/* The six latency columns need more width than the three traffic columns. */
@container (min-width: 54rem) {
  .overview-comparisons {
    grid-template-columns: minmax(0, 2fr) minmax(0, 3fr);
  }
  .overview-resources {
    @apply grid-cols-7 gap-4;
  }
}
</style>
