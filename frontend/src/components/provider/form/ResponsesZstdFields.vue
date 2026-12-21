<template>
  <SettingToggleRow
    :id="uid"
    v-model="settings.openai_responses_zstd_enabled"
    :label="t('admin.providers.openai.zstdEnabled')"
    :hint="t('admin.providers.openai.zstdHint')"
    testid="responses-zstd-enabled"
  />
  <Collapse :open="settings.openai_responses_zstd_enabled" unmount-on-hide>
    <SettingsSubpanel>
      <div class="grid gap-4 md:grid-cols-2">
        <div>
          <label :for="uid + '-bytes'" class="input-label">{{
            t('admin.providers.openai.zstdMinBytes')
          }}</label>
          <input
            :id="uid + '-bytes'"
            :value="settings.openai_responses_zstd_min_bytes"
            @input="updateThreshold"
            class="input"
            type="number"
            min="1"
            step="1"
            required
            data-testid="responses-zstd-min-bytes"
          />
          <p class="input-hint">{{ t('admin.providers.openai.zstdMinBytesHint') }}</p>
        </div>
        <div>
          <label :id="uid + '-level'" class="input-label">{{
            t('admin.providers.openai.zstdLevel')
          }}</label>
          <Select
            v-model="settings.openai_responses_zstd_level"
            :options="responsesZstdLevels(t)"
            :aria-labelledby="uid + '-level'"
            data-testid="responses-zstd-level"
          />
        </div>
      </div>
    </SettingsSubpanel>
  </Collapse>
</template>

<script setup lang="ts">
import { useId } from 'vue'
import { useI18n } from 'vue-i18n'
import type { ResponsesZstdSettings } from '@/api/admin/providers.types'
import Collapse from '@/components/common/Collapse.vue'
import Select from '@/components/common/Select.vue'
import SettingToggleRow from '@/components/common/settings/SettingToggleRow.vue'
import SettingsSubpanel from '@/components/common/settings/SettingsSubpanel.vue'
import { responsesZstdLevels } from './responsesZstd'

// ResponsesZstdFields.vue edits the form-owned compression draft. Collapsing the
// controls retains the provider's threshold and level across switch changes.

// settings belongs to a single create or edit dialog.
const settings = defineModel<ResponsesZstdSettings>({ required: true })
// uid keeps label associations local to the current dialog.
const uid = useId()
// t resolves the field labels and encoder names in the active locale.
const { t } = useI18n()

// Keep incomplete edits in the native number input for SettingsTabs validation.
// Hiding the field must not replace the last valid threshold with an empty string.
function updateThreshold(event: Event) {
  const input = event.target as HTMLInputElement
  if (input.validity.valid) settings.value.openai_responses_zstd_min_bytes = input.valueAsNumber
}
</script>
