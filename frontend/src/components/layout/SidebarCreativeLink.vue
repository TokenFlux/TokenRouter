<template>
  <router-link
    :to="path"
    :aria-label="label"
    :title="collapsed ? label : undefined"
    class="btn w-full"
    :class="isDark ? 'bg-ink text-surface-canvas hover:bg-ink/90' : 'studio-link'"
    :style="isDark ? undefined : appearance"
    @pointerenter="trackPointer"
    @pointermove="trackPointer"
    @pointerleave="leave"
    @pointercancel="leave"
    @focus="focus"
    @blur="focused = false"
  >
    <span class="relative z-10 col-start-2 inline-flex min-w-0 items-center gap-2">
      <Icon :name="icon" size="sm" class="studio-palette" :animate-on-hover="isDark" />
      <span v-if="!collapsed" class="truncate">{{ label }}</span>
    </span>
    <svg
      v-if="!isDark"
      aria-hidden="true"
      focusable="false"
      class="pointer-events-none absolute right-0 col-start-3 h-full w-full"
      :class="{ 'studio-cards-collapsed': collapsed }"
      viewBox="0 0 67 36"
      preserveAspectRatio="none"
    >
      <rect
        v-for="(transform, layer) in cards"
        :key="layer"
        x="-15"
        :y="layer === 'middle' ? -34 : -32"
        width="30"
        height="45"
        rx="5.5"
        :fill="`var(--card-${layer})`"
        :transform="transform"
      />
    </svg>
  </router-link>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import Icon from '@/components/icons/Icon.vue'
import type { IconName } from '@/components/icons/registry'
import { useTheme } from '@/composables/useTheme'
import { useCreativeLinkMotion } from './useCreativeLinkMotion'

// SidebarCreativeLink.vue keeps the studio label centered independently of
// the decorative fan, which occupies only the space after the label.
defineProps<{ path: string; label: string; icon: IconName; collapsed: boolean }>()

const { isDark } = useTheme()
const { pose, trackPointer, leave, focus, focused } = useCreativeLinkMotion(isDark)

// Each card pivots below the bottom edge of the button. The back card
// swings out to the left first, leaving the front card free to follow.
function place(x: number, y: number, angle: number) {
  return `translate(${x} ${y}) rotate(${angle})`
}

const cards = computed(() => {
  const { back, middle, front, x, y, roll } = pose.value
  return {
    back: place(41 - 8 * back + 3 * x, 45 - 5 * back + 2 * y, -24 - 13 * back + 3 * x),
    middle: place(47 - 4 * middle + 2 * x, 42 - 6 * middle + y, -3 - 5 * middle - 2 * roll + 4 * x),
    front: place(55 + 2 * front + 3 * x, 46 - 4 * front + 2 * y, 16 + 11 * front + 4 * x),
  }
})

const appearance = computed(() => {
  const { middle, front, roll, x } = pose.value
  return {
    '--palette-angle': `${-4 * middle - 10 * roll + 4 * x}deg`,
    '--palette-scale': 1 + 0.045 * middle + 0.055 * Math.max(0, roll),
    '--studio-tint': `${Math.max(0, 32 * middle + 9 * roll)}%`,
    '--studio-wash': `${Math.max(0, 4 * middle)}%`,
    '--studio-reveal': 0.84 * front,
  }
})
</script>

<style scoped>
.studio-link {
  --studio-base: color-mix(in srgb, #eaf6ff, #316da6 var(--studio-wash));
  --card-back: color-mix(in srgb, #c8eee8, #76dec9 var(--studio-tint));
  --card-front: color-mix(in srgb, #b5d9fc, #70aff8 var(--studio-tint));
  --card-middle: color-mix(in srgb, var(--card-front) 52%, var(--card-back));
  position: relative;
  display: grid;
  grid-template-columns: 1fr auto 1fr;
  gap: 0;
  padding-inline: 0;
  overflow: hidden;
  background-color: var(--studio-base);
  color: color-mix(in srgb, var(--ink-ui), #134777 var(--studio-tint));
  transition: none;
}

.studio-link .studio-palette {
  color: color-mix(in srgb, #316da6, #175787 var(--studio-tint));
  fill: currentColor;
  transform-origin: 50% 54%;
  transform: rotate(var(--palette-angle)) scale(var(--palette-scale));
}

/* Cut the paint wells out of the filled version of the shared palette. */
.studio-link .studio-palette :deep(circle) {
  fill: var(--studio-base);
  stroke: none;
  r: 1.75px;
}

.studio-cards-collapsed {
  width: 1.85rem;
  max-width: none;
  opacity: var(--studio-reveal);
}

@media (prefers-reduced-motion: reduce) {
  .studio-link:is(:hover, :focus-visible) {
    background-color: color-mix(in srgb, #eaf6ff 94%, #316da6);
  }
}
</style>
