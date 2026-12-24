<template>
  <div ref="rootRef" class="relative shrink-0" @keydown.esc.stop.prevent="closeWithFocus">
    <button
      ref="triggerRef"
      type="button"
      class="relative"
      :class="[triggerClass, activeCount ? 'filter-trigger-active' : '']"
      :aria-label="t('common.filter')"
      :title="t('common.filter')"
      :aria-expanded="open"
      aria-haspopup="dialog"
      @click="toggle"
    >
      <Icon name="listFilter" size="md" :stroke-width="2" />
      <span v-if="activeCount" class="filter-trigger-count">{{ activeCount }}</span>
    </button>

    <MotionTransition name="dropdown-fade" :persisted="keepMounted">
      <div
        v-if="keepMounted || open"
        v-show="open"
        :inert="!open || undefined"
        class="filter-panel"
        :style="panelStyle"
        role="dialog"
        :aria-label="t('common.filter')"
        @click.stop
      >
        <div ref="bodyRef" class="filter-panel-body">
          <slot />
        </div>
        <div v-if="activeCount" class="filter-panel-footer">
          <button
            type="button"
            class="filter-panel-reset"
            data-testid="filter-reset"
            @click="resetFilters"
          >
            <Icon name="undo" size="sm" />
            {{ t('common.resetFilters') }}
          </button>
        </div>
      </div>
    </MotionTransition>
  </div>
</template>

<script setup lang="ts">
import { nextTick, onBeforeUnmount, onMounted, provide, readonly, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import MotionTransition from '@/components/common/MotionTransition.vue'
import { useAnchoredPanel } from '@/composables/useAnchoredPanel'
import { FILTER_PANEL_KEY } from './filterPanel'

// FilterDropdown.vue presents a toolbar filter button and the narrow panel holding its
// FilterField sections. The panel is a single column of collapsible sections, modeled
// on a sidebar filter list: each section expands into checkable options, so changing a
// condition takes one click inside the panel. The parent owns every filter value and
// handles reset; the trigger shows the parent's active count.
//
// Fields learn about each opening through the provided panel context, which counts
// openings and mounted fields so each field can choose its opening expansion. The panel
// width is fixed in root-font units and clamped to the viewport through the shared
// position helper; the resulting horizontal coordinate is converted back into the
// relatively positioned wrapper.

// The props declare the active count, retention, and trigger styling read by the
// template.
withDefaults(
  defineProps<{
    activeCount: number // Active filter condition count.

    // Retains child DOM while closed so nested controls keep their current local input
    // state between openings.
    keepMounted?: boolean
    triggerClass?: string // Trigger button class list.
  }>(),
  {
    keepMounted: false,
    triggerClass: 'btn btn-secondary btn-filter',
  },
)
// emit publishes the declared component notifications so the parent can update its
// owned state.
const emit = defineEmits<{
  // Allows the owner to load option catalogs only when needed.
  (event: 'open'): void
  // Requests parent filter reset.
  (event: 'reset'): void
}>()
// t resolves the component action and status labels using the active application
// locale.
const { t } = useI18n()

// PANEL_WIDTH_REM fixes the panel to a sidebar-like column; narrower viewports shrink it
// through the position helper's padding clamp.
const PANEL_WIDTH_REM = 18

// open controls visibility, rootRef supplies bounds and click ownership, triggerRef
// restores keyboard focus, and bodyRef locates the first field heading.
const open = ref(false)
const rootRef = ref<HTMLElement | null>(null)
const triggerRef = ref<HTMLButtonElement | null>(null)
const bodyRef = ref<HTMLElement | null>(null)

// panelStyle keeps the eighteen-rem panel aligned to the trigger's left edge while
// clamping horizontal placement inside the viewport on every screen width.
const { panelStyle } = useAnchoredPanel(rootRef, open, {
  widthRem: PANEL_WIDTH_REM,
  align: 'left',
})

// openCount increases on every opening and fieldCount follows mounted FilterField
// sections; fields read both through the provided panel context.
const openCount = ref(0)
const fieldCount = ref(0)
provide(FILTER_PANEL_KEY, {
  openCount: readonly(openCount),
  fieldCount: readonly(fieldCount),
  registerField: () => {
    fieldCount.value += 1
    return () => {
      fieldCount.value -= 1
    }
  },
})

// toggle changes panel visibility. Opening advances openCount so fields reset their
// expansion while useAnchoredPanel synchronously measures horizontal placement; closing
// keeps child state when keepMounted is enabled, with the template applying hidden and
// inert states during exit.
function toggle() {
  open.value = !open.value
  if (!open.value) return
  openCount.value += 1
  emit('open')
}

// resetFilters asks the parent to clear its conditions. The reset row disappears once
// nothing is active, so focus that was on it moves to the first field heading and
// keyboard users stay inside the open panel.
function resetFilters() {
  emit('reset')
  nextTick(() => {
    if (rootRef.value?.contains(document.activeElement)) return
    bodyRef.value?.querySelector<HTMLButtonElement>('button')?.focus()
  })
}

// closeWithFocus closes the filter panel and focuses its trigger button. Keyboard
// dismissal uses this path so users can continue moving through the surrounding
// toolbar after leaving the panel.
function closeWithFocus() {
  open.value = false
  triggerRef.value?.focus()
}

// closeOutside dismisses the panel when a click lands outside the wrapper. Every
// control of the panel renders inside the wrapper, so no portal needs an exemption.
function closeOutside(event: MouseEvent) {
  const target = event.target
  if (!(target instanceof Node) || rootRef.value?.contains(target)) return
  open.value = false
}

// Capture document clicks before dialog handlers stop bubbling, allowing this panel to
// dismiss when another region inside the dialog is clicked.
onMounted(() => {
  document.addEventListener('click', closeOutside, true)
})

// Release the document listener with the panel owner so removed filters cannot receive
// clicks after unmount.
onBeforeUnmount(() => {
  document.removeEventListener('click', closeOutside, true)
})

defineExpose({
  // close hides the panel through the exposed component handle.
  close: () => {
    open.value = false
  },
})
</script>

<style scoped>
/*
  Active filters use a high-contrast neutral trigger border and icon with a
  brand-colored count badge at the upper right.
*/
.filter-trigger-active {
  @apply border-black/30 text-gray-900 dark:border-dark-400 dark:text-dark-50;
}

.filter-trigger-count {
  @apply pointer-events-none absolute -right-1.5 -top-1.5 inline-flex h-4 min-w-4 items-center justify-center rounded-full px-1;
  @apply bg-primary-600 text-xs font-semibold leading-none text-white;
  @apply ring-2 ring-surface-canvas;
}

/*
  The panel keeps the date-range picker surface. Its 6px padding plus the rows'
  compact radius stays concentric with the surface radius.
*/
.filter-panel {
  @apply absolute top-full z-modal-nested mt-2 flex flex-col overflow-hidden;
  @apply max-h-[min(70vh,42rem)];
  @apply bg-surface;
  @apply rounded-surface border border-black/8 dark:border-dark-600;
  @apply shadow-lg shadow-black/10 dark:shadow-black/30;
}

.filter-panel-body {
  @apply min-h-0 overflow-y-auto p-1.5;
}

/* The reset row appears only with active conditions, separated like inset menu sections. */
.filter-panel-footer {
  @apply shrink-0 border-t border-black/6 p-1.5 dark:border-dark-700;
}

.filter-panel-reset {
  @apply flex h-9 w-full items-center gap-2.5 rounded-compact px-2.5 text-left text-sm font-medium;
  @apply text-gray-600 hover:bg-surface-hover hover:text-gray-900 dark:text-dark-300 dark:hover:text-dark-50;
  @apply transition-colors duration-fast;
  @apply outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-primary-500/50;
}
</style>
