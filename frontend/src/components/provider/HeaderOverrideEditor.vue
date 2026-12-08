<template>
  <RuleListEditor
    :items="rows"
    :add-label="t('admin.providers.headerOverride.addRow')"
    add-placement="footer"
    :empty-text="t('admin.providers.headerOverride.empty')"
    @add="addRow"
    @remove="removeRow"
  >
    <template #row="{ item: row }">
      <div class="grid min-w-0 grid-cols-1 gap-2 sm:grid-cols-2">
        <input
          v-model="row.name"
          type="text"
          class="input min-w-0 font-mono"
          :placeholder="t('admin.providers.headerOverride.namePlaceholder')"
          :aria-label="t('admin.providers.headerOverride.namePlaceholder')"
        />
        <HeaderOverrideVariablePicker
          v-model="row.value"
          :placeholder="
            t('admin.providers.headerOverride.valuePlaceholder', { example: EXAMPLE_USER_ID_TOKEN })
          "
        />
      </div>
    </template>
    <template #footer>
      <div class="flex flex-wrap gap-2">
        <HeaderOverrideJsonTools :rows="rows" @update:rows="emit('update:rows', $event)" />
        <button
          type="button"
          class="rounded-control border border-black/8 bg-surface px-3 py-1 text-xs text-gray-700 transition-colors hover:bg-surface-hover dark:border-dark-600 dark:text-dark-200"
          :aria-expanded="showVariableReference"
          @click="showVariableReference = !showVariableReference"
        >
          {{ t('admin.providers.headerOverride.variables.referenceToggle') }}
        </button>
      </div>
      <div
        v-if="showVariableReference"
        class="rounded-surface border border-gray-200 bg-surface-subtle p-4 text-xs dark:border-dark-600"
        data-testid="header-variable-reference"
      >
        <p class="mb-3 text-gray-600 dark:text-dark-300">
          {{
            t('admin.providers.headerOverride.variables.referenceHint', {
              example: EXAMPLE_USER_ID_TOKEN,
            })
          }}
        </p>
        <div class="grid grid-cols-1 gap-4 md:grid-cols-3">
          <div v-for="group in HEADER_TEMPLATE_VARIABLE_GROUPS" :key="group.id" class="space-y-1.5">
            <p class="font-medium text-gray-900 dark:text-dark-100">
              {{ t(`admin.providers.headerOverride.variables.groups.${group.titleKey}`) }}
            </p>
            <div
              v-for="item in group.items"
              :key="item.key"
              class="flex items-baseline justify-between gap-2"
            >
              <code
                class="shrink-0 rounded-compact border border-black/8 bg-surface px-1.5 py-0.5 font-mono text-gray-800 dark:border-dark-600 dark:text-dark-100"
                >{{ item.token }}</code
              >
              <span class="truncate text-gray-500 dark:text-dark-400">{{
                t(`admin.providers.headerOverride.variables.items.${item.labelKey}`)
              }}</span>
            </div>
          </div>
        </div>
      </div>
      <p class="text-xs text-gray-500 dark:text-gray-400">
        {{ t('admin.providers.headerOverride.emptyValueHint') }}
      </p>
    </template>
  </RuleListEditor>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import RuleListEditor from '@/components/common/RuleListEditor.vue'
import HeaderOverrideJsonTools from './HeaderOverrideJsonTools.vue'
import HeaderOverrideVariablePicker from './HeaderOverrideVariablePicker.vue'
import {
  HEADER_TEMPLATE_VARIABLE_GROUPS,
  type HeaderOverrideRow,
} from '@/components/provider/form/headerOverrides'

// HeaderOverrideEditor.vue edits the ordered header override rows supplied by a provider
// form and exposes per-row variable insertion plus an expandable placeholder reference.
// Add and remove operations emit replacement arrays, while field bindings edit the
// existing row objects and leave validation and credential serialization to the owning
// form.

// EXAMPLE_USER_ID_TOKEN passes literal double braces as a named interpolation value so
// vue-i18n does not compile braces inside locale message strings.
const EXAMPLE_USER_ID_TOKEN = '{{user.id}}'

// props exposes caller-owned inputs used by the template and derived state in this
// component.
const props = defineProps<{
  rows: HeaderOverrideRow[] // Parent-owned editable row objects.
}>()

// emit publishes typed draft changes and actions to the parent that owns this component.
const emit = defineEmits<{
  // update:rows supplies a replacement header-row array to the parent provider form.
  // Retained rows keep their object identities, while addition supplies a new empty
  // draft for editing.
  (e: 'update:rows', rows: HeaderOverrideRow[]): void
}>()

// t resolves interface labels from the active component locale while reactive consumers
// update their displayed text.
const { t } = useI18n()

// showVariableReference toggles the inline reference table listing all supported
// request placeholders below the toolbar.
const showVariableReference = ref(false)

// addRow emits a replacement row array ending in an empty header draft. Existing row
// objects retain their identities for field bindings and the shared list editor keys.
const addRow = () => {
  emit('update:rows', [...props.rows, { name: '', value: '' }])
}

// removeRow emits the rows remaining after the supplied position is removed. The retained
// objects are shared with the parent, and an unmatched index leaves all rows present.
const removeRow = (index: number) => {
  emit(
    'update:rows',
    props.rows.filter((_, i) => i !== index),
  )
}
</script>
