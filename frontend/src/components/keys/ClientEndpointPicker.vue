<template>
  <div class="space-y-2" data-testid="client-endpoint">
    <label v-if="endpoints && endpoints.length > 1" :for="id" class="input-label mb-0">
      {{ t('keys.endpoints.title') }}
    </label>
    <p v-else class="input-label mb-0">{{ t('keys.endpoints.title') }}</p>
    <p v-if="endpoints === undefined" role="status" class="input-hint">{{ t('common.loading') }}</p>
    <div
      v-else-if="endpoints === null"
      role="alert"
      class="flex items-center justify-between gap-2"
    >
      <span class="input-error-text">{{ t('keys.endpoints.unavailable') }}</span>
      <button type="button" class="btn btn-sm btn-secondary" @click="retry">{{
        t('common.retry')
      }}</button>
    </div>
    <template v-else-if="endpoints.length > 1">
      <Select
        :id="id"
        :model-value="modelValue"
        :aria-label="t('keys.endpoints.title')"
        :options="options"
        :placeholder="t('keys.endpoints.choose')"
        @update:model-value="
          (value) => emit('update:modelValue', typeof value === 'string' ? value : null)
        "
      >
        <template #option="{ option }">
          <div class="min-w-0 flex-1 text-left">
            <span class="block break-words font-medium">{{ option.name }}</span>
            <code class="block break-all text-xs text-ink-secondary">{{ option.address }}</code>
          </div>
        </template>
        <template #selected="{ option }">{{ option?.name ?? t('keys.endpoints.choose') }}</template>
      </Select>
      <code v-if="selected" class="block break-all text-xs text-ink-secondary">{{
        selected.endpoint
      }}</code>
    </template>
    <div
      v-else
      class="flex items-center justify-between gap-2 rounded-control bg-surface-subtle px-3 py-2"
    >
      <div class="min-w-0">
        <span v-if="endpoints.length" class="block break-words text-sm font-medium">{{
          endpoints[0].name
        }}</span>
        <code class="block break-all text-xs text-ink-secondary">{{
          endpoints[0]?.endpoint ?? origin
        }}</code>
      </div>
      <button
        v-if="modelValue === null"
        type="button"
        class="btn btn-secondary btn-sm shrink-0"
        @click="emit('update:modelValue', endpoints[0]?.id ?? '')"
      >
        {{ t('keys.endpoints.confirm') }}
      </button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import Select from '@/components/common/Select.vue'
import { useAppStore } from '@/stores/app'
import type { EndpointList } from '@/composables/useClientEndpoint'

// ClientEndpointPicker.vue presents the resolved destination and requires a
// deliberate choice between multiple named routes before a credential export.
const props = defineProps<{
  endpoints: EndpointList // Loading, unavailable, or resolved settings.
  modelValue: string | null // Stable selected ID, including the empty site-origin ID.
}>()
const emit = defineEmits<{
  'update:modelValue': [id: string | null] // The chosen record for this dialog.
}>()
const { t } = useI18n()
const id = useId()
const origin = window.location.origin
const selected = computed(() => props.endpoints?.find((item) => item.id === props.modelValue))
const options = computed(() =>
  (props.endpoints ?? []).map((item) => ({
    value: item.id,
    name: item.name,
    address: item.endpoint,
    label: item.name + ' ' + item.endpoint,
  })),
)

// retry uses the same store generation as the toolbar and the search palette.
function retry() {
  void useAppStore().fetchPublicSettings(true)
}
</script>
