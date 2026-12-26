<template>
  <div class="space-y-4">
    <div class="space-y-1.5">
      <label for="provider-test-search-type" class="input-label">
        {{ t('admin.providers.deepseekToolTest.searchType') }}
      </label>
      <Select
        id="provider-test-search-type"
        v-model="mode"
        :options="modes"
        :disabled="disabled"
        data-testid="provider-test-search-type"
      />
    </div>
    <template v-if="mode === 'image_to_image'">
      <div class="space-y-1.5">
        <label for="provider-test-search-url" class="input-label">
          {{ t('admin.providers.deepseekToolTest.imageUrl') }}
        </label>
        <input
          id="provider-test-search-url"
          v-model.trim="address"
          type="url"
          class="input"
          placeholder="https://…"
          :disabled="disabled || hasFile"
          :class="{ 'input-error': invalidUrl }"
          data-testid="provider-test-search-url"
        />
        <p v-if="invalidUrl" class="text-xs text-red-600 dark:text-red-400">
          {{ t('admin.providers.deepseekToolTest.invalidImageUrl') }}
        </p>
      </div>
      <div class="space-y-2">
        <label class="flex items-center gap-2 text-sm">
          <input
            v-model="crop"
            type="checkbox"
            :disabled="disabled"
            data-testid="provider-test-search-crop"
          />
          {{ t('admin.providers.deepseekToolTest.crop') }}
        </label>
        <template v-if="crop">
          <div class="grid grid-cols-2 gap-2">
            <label v-for="edge in edges" :key="edge" class="input-label">
              {{ t(`admin.providers.deepseekToolTest.${edge}`) }}
              <input
                v-model.number="region[edge]"
                type="number"
                min="0"
                max="1"
                step="any"
                class="input mt-1"
                :disabled="disabled"
                :data-testid="`provider-test-search-${edge}`"
              />
            </label>
          </div>
          <p v-if="invalidRegion" class="text-xs text-red-600 dark:text-red-400">
            {{ t('admin.providers.deepseekToolTest.invalidRegion') }}
          </p>
          <p v-else class="input-hint">{{ t('admin.providers.deepseekToolTest.regionHint') }}</p>
        </template>
      </div>
    </template>
    <label class="flex items-center gap-2 text-sm">
      <input
        v-model="needContent"
        type="checkbox"
        :disabled="disabled"
        data-testid="provider-test-search-content"
      />
      {{ t('admin.providers.deepseekToolTest.needContent') }}
    </label>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch, watchEffect } from 'vue'
import { useI18n } from 'vue-i18n'
import Select from '@/components/common/Select.vue'
import type { DeepSeekToolTestInput } from './providerTestRun'

/**
 * DeepSeekSearchFields.vue collects the standalone search mode, optional image URL and
 * normalized crop. The dialog owns uploads and query text shared with other tool tests.
 */

defineProps<{
  disabled: boolean // test in progress
  hasFile: boolean // an upload owns the image source
}>()
const emit = defineEmits<{
  change: [input: DeepSeekToolTestInput, valid: boolean]
}>()
const { t } = useI18n()
const modes = computed(() => [
  { value: 'text', label: t('admin.providers.deepseekToolTest.webSearch') },
  { value: 'text_to_image', label: t('admin.providers.deepseekToolTest.textToImage') },
  { value: 'image_to_image', label: t('admin.providers.deepseekToolTest.imageToImage') },
])
const mode = ref<NonNullable<DeepSeekToolTestInput['search_type']>>('text')
const address = ref('')
const needContent = ref(false)
const crop = ref(false)
const edges = ['x_min', 'y_min', 'x_max', 'y_max'] as const
const fullImage = { x_min: 0, y_min: 0, x_max: 1, y_max: 1 }
const region = ref({ ...fullImage })

const invalidUrl = computed(() => {
  if (!address.value) return false
  try {
    const url = new URL(address.value)
    return (
      !/^https?:\/\//i.test(address.value) ||
      /\s/.test(address.value) ||
      !!url.username ||
      !!url.password ||
      Array.from(address.value).length > 8192
    )
  } catch {
    return true
  }
})
const invalidRegion = computed(() => {
  if (!crop.value) return false
  const { x_min, y_min, x_max, y_max } = region.value
  return (
    edges.some(
      (edge) =>
        !Number.isFinite(region.value[edge]) || region.value[edge] < 0 || region.value[edge] > 1,
    ) ||
    x_min >= x_max ||
    y_min >= y_max
  )
})

watch(mode, () => {
  address.value = ''
  crop.value = false
  region.value = { ...fullImage }
})

watchEffect(() => {
  const input: DeepSeekToolTestInput = { search_type: mode.value }
  if (needContent.value) input.need_content = true
  if (mode.value === 'image_to_image') {
    if (address.value) input.image_url = address.value
    if (crop.value) input.region = { ...region.value }
  }
  emit('change', input, !invalidUrl.value && !invalidRegion.value)
})
</script>
