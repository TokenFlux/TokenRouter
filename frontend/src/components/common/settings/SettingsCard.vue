<template>
  <section class="card">
    <header
      class="card-header card-header-divided flex flex-wrap items-center justify-between gap-3"
    >
      <div class="min-w-0 flex-1">
        <h2 class="text-lg font-semibold text-ink">
          {{ title }}
        </h2>
        <p v-if="description" class="mt-1 text-sm text-ink-secondary">
          {{ description }}
        </p>
        <slot name="description" />
      </div>
      <slot name="actions" />
    </header>
    <div class="space-y-6 p-6">
      <slot />
    </div>
  </section>
</template>

<script setup lang="ts">
/**
 * SettingsCard.vue groups full page settings beneath a title, description, and
 * optional header actions. The content area supplies shared section spacing; pages own
 * saving and can place refresh or test controls in the actions slot.
 */

/**
 * The card props supply its heading and optional introductory text; description
 * and actions slots let the containing settings page extend the header.
 */
defineProps<{
  title: string /* displayed heading text */
  description?: string /* optional explanatory text */
}>()
</script>
