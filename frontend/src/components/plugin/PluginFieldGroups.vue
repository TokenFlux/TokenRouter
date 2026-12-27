<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { PluginConfigGroup, PluginField } from '@/api/plugins.types'
import SettingsCard from '@/components/common/settings/SettingsCard.vue'
import { pluginText } from './configurationFields'

// PluginFieldGroups.vue lays out nonempty categories as sibling cards. All
// rows belong to a single form, so saving and error handling cover every card.
// Declarations without groups keep their original flat presentation.

/** Props provides layout metadata only. The caller owns the field values. */
const props = defineProps<{
  fields: PluginField[] // Field order within each group follows the manifest.
  groups: PluginConfigGroup[] // Publisher-specified card order and labels.
  title?: string // Default card heading for installations without groups.
  description?: string // Shared save hint, shown once for the whole form.
}>()

// Rows are rendered by the parent field editor in each card's default slot.
defineSlots<{ default(props: { items: PluginField[] }): unknown }>()
const { t, locale } = useI18n()
const root = ref<HTMLElement | null>(null)
const cards = computed(() => {
  const byGroup = new Map(props.groups.map((group) => [group.key, [] as PluginField[]]))
  const other: PluginField[] = []
  for (const field of props.fields) {
    const items = byGroup.get(field.group ?? '') ?? other
    items.push(field)
  }
  const result = props.groups.flatMap((group) => {
    const items = byGroup.get(group.key)
    if (!items?.length) return []
    return [{ key: group.key, title: pluginText(group.label, locale.value, group.key), items }]
  })
  if (result.length && other.length) {
    result.push({ key: '', title: t('plugins.fields.other'), items: other })
  }
  return result
})

/** focusError selects the first invalid control in display order across cards. */
function focusError() {
  root.value
    ?.querySelector<HTMLElement>('[data-invalid="true"] :is(input, textarea, button)')
    ?.focus()
}
defineExpose({ focusError })
</script>

<template>
  <div ref="root" :class="cards.length ? 'space-y-6' : 'space-y-4'">
    <template v-if="cards.length">
      <p v-if="description" class="text-sm text-ink-secondary">{{ description }}</p>
      <SettingsCard v-for="card in cards" :key="card.key" :title="card.title">
        <div class="space-y-4"><slot :items="card.items" /></div>
      </SettingsCard>
    </template>
    <SettingsCard v-else-if="title" :title="title" :description="description">
      <div class="space-y-4"><slot :items="fields" /></div>
    </SettingsCard>
    <slot v-else :items="fields" />
  </div>
</template>
