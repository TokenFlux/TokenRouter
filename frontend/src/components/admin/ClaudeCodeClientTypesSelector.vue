<template>
  <div class="space-y-3" :data-testid="`${idPrefix}-claude-code-client-types`">
    <div>
      <p class="input-label mb-1">
        {{ t('admin.groups.claudeCode.allowedClientsLabel') }}
      </p>
      <p class="input-hint mt-0">
        {{ t('admin.groups.claudeCode.allowedClientsHint') }}
      </p>
    </div>

    <div class="space-y-3">
      <SettingToggleRow
        v-for="clientType in ALL_CLAUDE_CODE_CLIENT_TYPES"
        :id="`${idPrefix}-cc-client-${clientType}`"
        :key="clientType"
        :model-value="modelValue.includes(clientType)"
        :disabled="disabled"
        :label="t(`admin.groups.claudeCode.clientTypes.${clientType}.label`)"
        :hint="t(`admin.groups.claudeCode.clientTypes.${clientType}.desc`)"
        :setting="`claude_code_allow_${clientType}`"
        :testid="`${idPrefix}-cc-client-${clientType}`"
        @update:model-value="setClientType(clientType, $event)"
      />
    </div>

    <p v-if="modelValue.length === 0" class="text-xs text-red-500" role="alert">
      {{ t('admin.groups.claudeCode.clientsRequired') }}
    </p>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import SettingToggleRow from '@/components/common/settings/SettingToggleRow.vue'
import {
  ALL_CLAUDE_CODE_CLIENT_TYPES,
  normalizeClaudeCodeClientTypes,
  type ClaudeCodeClientType,
} from '@/api/groups.types'

// ClaudeCodeClientTypesSelector.vue renders the five official Claude Code client
// surface toggles shared by group and provider admission settings. It keeps
// emitted selections in canonical order and displays an inline alert whenever
// all surfaces are turned off so administrators see the non-empty requirement
// before submitting the enclosing form.

// Props supplies a unique DOM ID prefix, the current ordered selection of
// permitted surfaces, and an optional disabled state for read-only contexts.
interface Props {
  idPrefix: string // unique DOM identifier prefix
  modelValue: ClaudeCodeClientType[] // currently selected client surfaces
  disabled?: boolean // disables toggle interaction when true
}

// props binds incoming surface selections while defaulting disabled to false so
// interactive forms remain editable without passing an explicit flag.
const props = withDefaults(defineProps<Props>(), {
  disabled: false,
})

// emit forwards the updated canonical list of selected Claude Code client surfaces.
const emit = defineEmits<{
  'update:modelValue': [value: ClaudeCodeClientType[]] // updated surface allowlist
}>()

// t resolves localized surface titles, descriptions, and empty-selection alerts.
const { t } = useI18n()

// setClientType enables or removes clientType in modelValue and emits a
// deduplicated, canonically ordered array without mutating the caller's array.
function setClientType(clientType: ClaudeCodeClientType, enabled: boolean) {
  if (props.disabled) return
  const next = enabled
    ? [...props.modelValue, clientType]
    : props.modelValue.filter((item) => item !== clientType)
  emit('update:modelValue', normalizeClaudeCodeClientTypes(next))
}
</script>
