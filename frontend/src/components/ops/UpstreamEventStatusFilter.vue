<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import FilterTextInput from '@/components/common/FilterTextInput.vue'

// UpstreamEventStatusFilter.vue accepts a comma-separated set of upstream
// event codes. The applied value stays valid while the next code is incomplete.
const props = defineProps<{
  modelValue?: string // Applied error codes in query order.
}>()
const emit = defineEmits<{
  // Only complete error codes and explicit clears reach the query owner.
  (event: 'update:modelValue', value: string): void
}>()
const { t } = useI18n()
const draft = ref(props.modelValue ?? '')
const invalid = ref(false)

// An external reset or new selection replaces the pending edit.
watch(
  () => props.modelValue,
  (value) => {
    draft.value = value ?? ''
    invalid.value = false
  },
)

// Normalize pasted punctuation, whitespace and duplicate codes without
// permitting a client HTTP 200 to masquerade as an event failure.
function update(value: string, submitted = false) {
  draft.value = value
  const codes = value.trim() ? value.trim().split(/\s*[,，]\s*/) : []
  const incomplete = codes.findIndex((code) => !/^[45]\d{2}$/.test(code))
  invalid.value =
    incomplete >= 0 &&
    (submitted || incomplete < codes.length - 1 || !/^(?:[45]\d?)?$/.test(codes[incomplete]))
  if (incomplete >= 0) return
  const applied = [...new Set(codes)].join(',')
  if (submitted) draft.value = applied
  if (applied !== (props.modelValue ?? '')) emit('update:modelValue', applied)
}

// A partially entered value should never be mistaken for the active filter.
function restore() {
  draft.value = props.modelValue ?? ''
  invalid.value = false
}
</script>

<template>
  <div class="min-w-0">
    <FilterTextInput
      leading-icon="search"
      :model-value="draft"
      :aria-label="t('admin.ops.errorLog.upstreamEventStatus')"
      :placeholder="t('admin.ops.errorDetails.eventStatusPlaceholder')"
      :title="t('admin.ops.errorDetails.eventStatusSource')"
      :aria-invalid="invalid"
      mono
      @update:model-value="update"
      @submit="update(draft, true)"
      @blur="restore"
    />
    <p v-if="invalid" role="alert" class="mt-1 text-xs text-red-600 dark:text-red-400">{{
      t('admin.ops.errorDetails.eventStatusHint')
    }}</p>
  </div>
</template>
