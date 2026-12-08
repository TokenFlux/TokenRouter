<template>
  <div class="flex flex-wrap gap-2">
    <button
      v-for="preset in presets"
      :key="preset.mode + ':' + preset.protocol + ':' + preset.url"
      type="button"
      data-testid="cn-base-url-preset"
      :class="[
        'rounded-control border px-3 py-1 text-xs transition-colors',
        isActive(preset)
          ? 'border-black/15 bg-surface-hover font-semibold text-ink dark:border-dark-500 dark:bg-surface-strong dark:text-white'
          : 'border-black/8 bg-surface text-ink-secondary hover:bg-surface-hover hover:text-ink dark:border-dark-600 dark:hover:text-white',
      ]"
      @click="emit('select', preset)"
    >
      {{ preset.label }} ({{ displayUrl(preset.url) }})
    </button>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import {
  CN_BASE_URL_PRESETS,
  type CnBaseUrlPreset,
  type CnProviderMode,
  type CnProviderPlatform,
  type ProviderMode,
} from '@/components/provider/form/providerEndpoints'

// CnBaseUrlPresets.vue offers platform endpoint presets for the provider address fields.
// Protocol filtering controls the visible choices, while selecting a preset returns its
// URL and provider mode together for the owning form to apply.

// props exposes caller-owned inputs used by the template and derived state in this
// component.
const props = defineProps<{
  platform: CnProviderPlatform // Provider platform identifier.

  // Provider billing mode used for highlighting presets; selecting a preset can change
  // this mode.
  mode?: ProviderMode

  // When supplied, restricts visible presets to this protocol while retaining both
  // billing modes.
  protocol?: 'adaptive' | 'chat_completions' | 'anthropic' | 'responses'

  // Current address used for exact URL highlighting alongside the selected provider
  // billing mode.
  currentUrl?: string

  // When true, restricts visible presets to the supplied mode and highlights only exact
  // URL matches so adaptive per-slot controls preserve the selected billing mode.
  matchMode?: boolean
}>()

// emit publishes typed draft changes and actions to the parent that owns this component.
const emit = defineEmits<{
  // select supplies the chosen preset with its address, provider mode, and protocol. The
  // parent applies those values to its form and remains responsible for validating any
  // later manual address edits.
  (e: 'select', preset: CnBaseUrlPreset): void
}>()

// presets filters the platform address shortcuts by protocol and optional billing mode.
const presets = computed(() => {
  let filtered = CN_BASE_URL_PRESETS[props.platform] ?? []

  if (props.protocol != null) {
    filtered = filtered.filter((p) => p.protocol === props.protocol)
  }
  if (props.matchMode && props.mode != null) {
    filtered = filtered.filter((p) => p.mode === props.mode)
  }
  return filtered
})

// hasDuplicateModePresets reports whether multiple regional presets share a billing mode
// within the visible protocol list, requiring URL comparison to disambiguate highlighting.
const hasDuplicateModePresets = computed(() => {
  const seen = new Set<CnProviderMode>()
  for (const item of presets.value) {
    if (seen.has(item.mode)) return true
    seen.add(item.mode)
  }
  return false
})

// isActive reports whether the preset matches the selected mode or current URL. Adaptive
// matchMode controls highlight only exact URL matches, while regional presets sharing a
// billing mode require both mode and URL to match when currentUrl is nonblank.
const isActive = (preset: CnBaseUrlPreset) => {
  if (props.matchMode) {
    return Boolean(props.currentUrl) && preset.url === props.currentUrl
  }
  if (hasDuplicateModePresets.value && props.currentUrl) {
    return (props.mode == null || preset.mode === props.mode) && preset.url === props.currentUrl
  }
  return (props.mode != null && preset.mode === props.mode) || preset.url === props.currentUrl
}

// displayUrl removes an HTTP or HTTPS scheme for compact preset labels.
const displayUrl = (url: string) => url.replace(/^https?:\/\//i, '')
</script>
