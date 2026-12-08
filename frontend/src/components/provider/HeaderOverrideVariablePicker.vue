<template>
  <div ref="anchorRef" class="input-icon-wrap min-w-0">
    <input
      ref="inputRef"
      :value="modelValue"
      type="text"
      class="input input-has-icon-right min-w-0 font-mono text-xs"
      :placeholder="placeholder"
      :aria-label="placeholder"
      @input="onInput"
    />
    <button
      type="button"
      class="input-icon input-icon-right input-icon-action flex h-6 w-6 items-center justify-center rounded-compact text-gray-400 transition-colors hover:bg-surface-hover hover:text-gray-900 dark:text-dark-400 dark:hover:text-white"
      :aria-label="t('admin.providers.headerOverride.insertVariable')"
      :aria-expanded="open"
      aria-haspopup="menu"
      :title="t('admin.providers.headerOverride.insertVariable')"
      data-testid="insert-header-variable"
      @click="toggleMenu"
    >
      <Icon name="structuredOutput" size="sm" />
    </button>

    <Teleport to="body">
      <MotionTransition name="dropdown-fade">
        <div
          v-if="open"
          ref="menuRef"
          class="dropdown fixed z-teleport-dropdown overflow-y-auto py-0"
          :style="panelStyle"
          role="menu"
          data-testid="header-variable-menu"
          @click.stop
        >
          <div
            v-for="group in HEADER_TEMPLATE_VARIABLE_GROUPS"
            :key="group.id"
            class="menu-section space-y-0.5"
          >
            <p class="menu-heading">
              {{ t(`admin.providers.headerOverride.variables.groups.${group.titleKey}`) }}
            </p>
            <button
              v-for="item in group.items"
              :key="item.key"
              type="button"
              role="menuitem"
              class="menu-item flex w-full items-center justify-between gap-3 text-left text-xs"
              :data-variable-key="item.key"
              @click="selectVariable(item.token)"
            >
              <code
                class="shrink-0 rounded-compact bg-surface-strong px-1.5 py-0.5 font-mono text-gray-800 dark:text-dark-100"
                >{{ item.token }}</code
              >
              <span class="truncate text-gray-500 dark:text-dark-400">{{
                t(`admin.providers.headerOverride.variables.items.${item.labelKey}`)
              }}</span>
            </button>
          </div>
        </div>
      </MotionTransition>
    </Teleport>
  </div>
</template>

<script setup lang="ts">
import { nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import MotionTransition from '@/components/common/MotionTransition.vue'
import Icon from '@/components/icons/Icon.vue'
import { HEADER_TEMPLATE_VARIABLE_GROUPS } from '@/components/provider/form/headerOverrides'
import { useFloatingMotion } from '@/composables/useFloatingMotion'
import { SELECT_PANEL_MAX_HEIGHT } from '@/constants/overlay'
import { getFloatingPanelPosition } from '@/utils/floatingPanel'

// HeaderOverrideVariablePicker.vue pairs a header value text input with a
// teleported variable menu that splices {{...}} placeholders into the active
// cursor selection. Teleporting the menu escapes scrollable provider dialog
// bodies while getFloatingPanelPosition flips the panel upward when bottom
// clearance is limited.
//
// Capture-phase pointer and Escape listeners dismiss an open menu before dialog
// handlers run, keeping surrounding modals open and ignoring IME composition
// keys. Ancestor observation closes the menu automatically whenever collapsible
// or bulk-edit containers become hidden or inert.

// PANEL_WIDTH_REM sets the preferred variable menu width in root-font rem units
// before viewport padding clamps narrow screens.
const PANEL_WIDTH_REM = 21

// props supplies the controlled value text and localized input placeholder from
// the parent header row editor.
const props = defineProps<{
  modelValue: string // Current header value or template expression.
  placeholder: string // Localized placeholder and accessible label text.
}>()

// emit publishes edited or token-inserted value strings back to the owning row.
const emit = defineEmits<{
  // update:modelValue delivers the updated header value after typing or variable insertion.
  (e: 'update:modelValue', value: string): void
}>()

// t resolves variable group headings and item descriptions from the active locale.
const { t } = useI18n()

// anchorRef, inputRef, menuRef, open, and panelStyle coordinate viewport
// placement, cursor replacement, and capture-phase dismissal for this row.
const anchorRef = ref<HTMLElement | null>(null)
const inputRef = ref<HTMLInputElement | null>(null)
const menuRef = ref<HTMLElement | null>(null)
const open = ref(false)
const panelStyle = ref<Record<string, string>>({})

// closeMenu hides the floating variable menu without moving keyboard focus.
function closeMenu() {
  open.value = false
}

// updatePosition measures the input wrapper and writes fixed viewport offsets,
// clamped width, maximum height, and directional transition shift to panelStyle.
// Missing DOM nodes or non-browser environments leave existing styles unchanged.
function updatePosition() {
  if (typeof window === 'undefined' || typeof document === 'undefined') return
  const rect = anchorRef.value?.getBoundingClientRect()
  if (!rect) return
  const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize) || 16
  const viewportWidth = document.documentElement.clientWidth || window.innerWidth
  const position = getFloatingPanelPosition(rect, viewportWidth, window.innerHeight, {
    maxWidth: PANEL_WIDTH_REM * rem,
    align: 'right',
    gap: 6,
  })
  const cappedHeight =
    position.maxHeight > 0
      ? Math.min(SELECT_PANEL_MAX_HEIGHT, position.maxHeight)
      : SELECT_PANEL_MAX_HEIGHT
  const nextStyle: Record<string, string> = {
    left: `${position.left}px`,
    width: `${position.width}px`,
    maxHeight: `${cappedHeight}px`,
  }
  if (position.bottom !== null) {
    nextStyle.bottom = `${position.bottom}px`
    nextStyle['--dropdown-shift'] = 'var(--motion-shift)'
  } else {
    nextStyle.top = `${position.top ?? 0}px`
  }
  panelStyle.value = nextStyle
}

useFloatingMotion(anchorRef, () => open.value, closeMenu, updatePosition)

// onInput forwards ordinary text typing to the parent row draft.
const onInput = (event: Event) => {
  emit('update:modelValue', (event.target as HTMLInputElement).value)
}

// toggleMenu flips variable menu visibility and computes initial viewport
// coordinates synchronously before the teleported menu paints its first frame.
const toggleMenu = () => {
  const next = !open.value
  if (next) {
    updatePosition()
  }
  open.value = next
}

// handleDocumentKeyDown intercepts Escape in the capture phase while the menu
// is open, closing only the variable menu and returning focus to the text input.
// IME composition keys and closed states are ignored so surrounding dialogs keep
// their normal keyboard dismissal behavior.
const handleDocumentKeyDown = (event: KeyboardEvent) => {
  if (!open.value || event.key !== 'Escape' || event.isComposing) return
  event.preventDefault()
  event.stopPropagation()
  open.value = false
  inputRef.value?.focus({ preventScroll: true })
}

// selectVariable splices token into modelValue at the input's current selection
// range or appends when unavailable. After emitting the updated text and closing
// the menu, it waits one tick to restore focus and place the caret after token.
const selectVariable = async (token: string) => {
  const input = inputRef.value
  const current = props.modelValue ?? ''
  const start = input?.selectionStart ?? current.length
  const end = input?.selectionEnd ?? start
  const nextValue = current.slice(0, start) + token + current.slice(end)
  const nextCursor = start + token.length

  emit('update:modelValue', nextValue)
  open.value = false

  // Wait for parent prop propagation before restoring cursor selection so DOM
  // value updates do not reset selectionEnd to the end of the field.
  await nextTick()
  if (inputRef.value) {
    inputRef.value.focus({ preventScroll: true })
    inputRef.value.setSelectionRange(nextCursor, nextCursor)
  }
}

// handleDocumentPointerDown closes the menu during capture phase when a pointer
// event lands outside both the input wrapper and the teleported menu panel.
// Clicks inside either region leave selection and toggle handlers in control.
const handleDocumentPointerDown = (event: PointerEvent) => {
  if (!open.value) return
  const target = event.target
  if (
    target instanceof Node &&
    (anchorRef.value?.contains(target) || menuRef.value?.contains(target))
  ) {
    return
  }
  open.value = false
}

// Bind capture-phase dismissal, scroll repositioning, and resize tracking only
// while the menu is open so closed rows attach no global listeners.
watch(open, (isOpen, _prev, onCleanup) => {
  if (!isOpen || typeof document === 'undefined' || typeof window === 'undefined') return
  updatePosition()
  document.addEventListener('pointerdown', handleDocumentPointerDown, true)
  document.addEventListener('keydown', handleDocumentKeyDown, true)
  window.addEventListener('resize', updatePosition)
  window.addEventListener('scroll', updatePosition, true)
  onCleanup(() => {
    document.removeEventListener('pointerdown', handleDocumentPointerDown, true)
    document.removeEventListener('keydown', handleDocumentKeyDown, true)
    window.removeEventListener('resize', updatePosition)
    window.removeEventListener('scroll', updatePosition, true)
  })
})

onBeforeUnmount(() => {
  if (typeof document !== 'undefined') {
    document.removeEventListener('pointerdown', handleDocumentPointerDown, true)
    document.removeEventListener('keydown', handleDocumentKeyDown, true)
  }
  if (typeof window !== 'undefined') {
    window.removeEventListener('resize', updatePosition)
    window.removeEventListener('scroll', updatePosition, true)
  }
})
</script>
