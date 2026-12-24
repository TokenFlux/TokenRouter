<template>
  <div class="input-icon-wrap">
    <Icon
      v-if="leadingIcon"
      :name="leadingIcon"
      :size="field ? 'sm' : 'md'"
      :class="field ? 'filter-text-input-icon' : 'input-icon text-gray-400 dark:text-dark-400'"
      :animate-on-hover="false"
    />
    <input
      ref="inputRef"
      v-bind="$attrs"
      :value="modelValue"
      :type="type"
      class="input-frame input-search"
      :class="[
        field ? 'filter-text-input-control' : 'input',
        !field && modelValue && 'input-has-icon-right',
        leadingIcon && (field ? 'filter-text-input-control-icon' : 'input-has-icon'),
        mono && 'font-mono placeholder:font-sans',
      ]"
      :placeholder="placeholder"
      :aria-labelledby="labelledBy"
      spellcheck="false"
      autocomplete="off"
      @input="emit('update:modelValue', ($event.target as HTMLInputElement).value)"
      @keydown.enter.prevent="emit('submit')"
    />
    <button
      v-if="modelValue"
      type="button"
      class="filter-text-input-clear"
      :class="
        field
          ? 'absolute right-1 top-1/2 h-6 w-6 -translate-y-1/2'
          : 'input-icon-right input-icon-action'
      "
      :aria-label="t('common.clear')"
      @click="clear"
    >
      <Icon name="x" size="sm" :animate-on-hover="false" />
    </button>
  </div>
</template>

<script setup lang="ts">
import { computed, inject, ref, useAttrs } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import type { IconName } from '@/components/icons/registry'
import { FILTER_FIELD_KEY } from './filterPanel'

// FilterTextInput.vue renders a clearable filter with the standard input surface in
// toolbars and a compact surface matching the option rows inside a FilterField.
//
// The parent decides when typed text takes effect; Enter emits submit and the clear
// button empties the value before emitting clear. Other attributes and listeners, such
// as maxlength or blur, go to the inner input. Without an explicit aria-label the input
// takes its accessible name from the heading of the enclosing filter field.

defineOptions({ inheritAttrs: false })

// The props declare the controlled text and presentation options read by the template.
withDefaults(
  defineProps<{
    modelValue: string // Current input text.
    type?: 'text' | 'number' // Numeric filters still publish strings for the query.
    placeholder?: string // Empty input hint text.
    mono?: boolean // Monospace input text.
    leadingIcon?: IconName // Optional icon before the text.
  }>(),
  {
    type: 'text',
    placeholder: '',
    mono: false,
    leadingIcon: undefined,
  },
)
// emit publishes text edits, Enter submission, and clearing to the owning parent.
const emit = defineEmits<{
  // Publishes edited input text.
  (event: 'update:modelValue', value: string): void
  // Requests applying the current text.
  (event: 'submit'): void
  // Reports that the clear button emptied the text.
  (event: 'clear'): void
}>()
// t resolves the clear button label using the active application locale.
const { t } = useI18n()

// attrs carries caller attributes for the inner input, field supplies the heading id
// used as a fallback accessible name, and inputRef locates the input for focus.
const attrs = useAttrs()
const field = inject(FILTER_FIELD_KEY, null)
const inputRef = ref<HTMLInputElement | null>(null)

// labelledBy points at the enclosing field heading unless the caller supplied its own
// aria-label, which would otherwise be overridden by aria-labelledby.
const labelledBy = computed(() => (attrs['aria-label'] ? undefined : field?.labelId))

// clear empties the text, keeps keyboard focus in the input, and then emits clear so the
// parent can apply the empty value immediately.
function clear() {
  emit('update:modelValue', '')
  inputRef.value?.focus()
  emit('clear')
}

defineExpose({
  // focus moves keyboard focus into the inner input.
  focus: () => inputRef.value?.focus(),
})
</script>

<style scoped>
/*
  The text box is one option row tall with the compact radius, so it lines up with
  the rows and headings around it inside the panel.
*/
.filter-text-input-icon {
  @apply pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2;
  @apply text-gray-400 dark:text-dark-400;
}

.filter-text-input-control {
  @apply block h-8 w-full rounded-compact pl-2.5 pr-8 text-sm;
  @apply bg-surface-subtle text-ink outline-none placeholder:text-ink-muted;
}

.filter-text-input-control-icon {
  @apply pl-8;
}

.filter-text-input-clear {
  @apply flex items-center justify-center;
  @apply rounded-compact text-gray-400 hover:text-gray-700 dark:text-dark-400 dark:hover:text-dark-100;
  @apply transition-colors duration-fast;
}
</style>
