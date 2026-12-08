<template>
  <div
    class="space-y-4 rounded-surface border border-black/8 bg-surface-subtle p-4 dark:border-dark-600"
  >
    <slot />
  </div>
</template>

<script setup lang="ts">
/**
 * SettingsSubpanel.vue groups dependent settings within an inset panel beneath their
 * controlling setting row. Its border, background, and internal spacing distinguish
 * nested controls from the containing card; the parent decides when to render or hide
 * the panel.
 */
</script>
