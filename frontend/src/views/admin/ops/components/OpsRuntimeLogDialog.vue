<script setup lang="ts">
import { computed, onMounted, ref, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import ContentSkeleton from '@/components/common/ContentSkeleton.vue'
import Select from '@/components/common/Select.vue'
import SettingToggleRow from '@/components/common/settings/SettingToggleRow.vue'
import { Z_INDEX } from '@/constants/overlay'
import { opsAPI } from '@/api/admin/ops'
import type { OpsRuntimeLogConfig } from '@/api/admin/ops.types'
import { useAppStore } from '@/stores/app'
import { logLevelOptions } from '../utils/opsFilterOptions'

// OpsRuntimeLogDialog.vue isolates the live logger configuration from list
// filters. Only an effective server configuration can seed an editable draft.
const emit = defineEmits<{
  close: [] // Discard unsaved changes.
  saved: [] // Refresh ingestion health after a successful update.
}>()
const { t } = useI18n()
const appStore = useAppStore()
const id = useId()
const draft = ref<OpsRuntimeLogConfig | null>(null)
const loading = ref(false)
const saving = ref(false)
const confirmReset = ref(false)
const levels = computed(() => logLevelOptions(t))
const stacktraceLevels = computed(() => [
  { value: 'none', label: t('admin.ops.systemLogs.noStack') },
  { value: 'error', label: t('admin.ops.systemLogs.errorStack') },
  { value: 'fatal', label: t('admin.ops.systemLogs.fatalStack') },
])

// Only editable fields travel back to the API. Audit metadata belongs to the server.
function setDraft(config: OpsRuntimeLogConfig) {
  const {
    level,
    caller,
    enable_sampling,
    sampling_initial,
    sampling_thereafter,
    stacktrace_level,
    retention_days,
  } = config
  draft.value = {
    level,
    caller,
    enable_sampling,
    sampling_initial,
    sampling_thereafter,
    stacktrace_level,
    retention_days,
  }
}

// Never substitute defaults if the administrator cannot read the current settings.
async function load() {
  loading.value = true
  try {
    setDraft(await opsAPI.getRuntimeLogConfig())
  } catch (error) {
    console.error('[OpsRuntimeLogDialog] Failed to load logging configuration', error)
  } finally {
    loading.value = false
  }
}

// Both operations return the configuration that actually took effect.
async function save(reset = false) {
  if (!draft.value || saving.value) return
  saving.value = true
  try {
    const result = reset
      ? await opsAPI.resetRuntimeLogConfig()
      : await opsAPI.updateRuntimeLogConfig({ ...draft.value })
    setDraft(result)
    appStore.showSuccess(
      reset ? t('admin.ops.systemLogs.resetDone') : t('admin.ops.systemLogs.saveDone'),
    )
    emit('saved')
    emit('close')
  } catch (err: any) {
    console.error('[OpsRuntimeLogDialog] Failed to update logging configuration', err)
    appStore.showError(
      err?.response?.data?.detail ||
        (reset
          ? t('admin.ops.systemLogs.resetConfigFailed')
          : t('admin.ops.systemLogs.saveConfigFailed')),
    )
  } finally {
    saving.value = false
    confirmReset.value = false
  }
}

onMounted(load)
</script>

<template>
  <BaseDialog show :title="t('admin.ops.systemLogs.config')" @close="!saving && emit('close')">
    <template #subtitle
      ><p class="mt-1 text-xs text-ink-secondary">{{
        t('admin.ops.systemLogs.configHint')
      }}</p></template
    >
    <ContentSkeleton v-if="loading" :rows="4" />
    <form v-else-if="draft" :id="id" class="space-y-4" @submit.prevent="save()">
      <div class="grid gap-4 sm:grid-cols-2">
        <div>
          <label :for="id + '-level'" class="input-label">{{
            t('admin.ops.systemLogs.minLevel')
          }}</label>
          <Select
            :id="id + '-level'"
            v-model="draft.level"
            :aria-label="t('admin.ops.systemLogs.minLevel')"
            :options="levels"
          />
        </div>
        <div>
          <label :for="id + '-stack'" class="input-label">{{
            t('admin.ops.systemLogs.stack')
          }}</label>
          <Select
            :id="id + '-stack'"
            v-model="draft.stacktrace_level"
            :aria-label="t('admin.ops.systemLogs.stack')"
            :options="stacktraceLevels"
          />
        </div>
      </div>
      <label class="block">
        <span class="input-label">{{ t('admin.ops.systemLogs.retention') }}</span>
        <input
          v-model.number="draft.retention_days"
          type="number"
          class="input"
          min="1"
          max="3650"
          required
        />
      </label>
      <SettingToggleRow
        :id="id + '-caller'"
        v-model="draft.caller"
        :label="t('admin.ops.systemLogs.caller')"
      />
      <SettingToggleRow
        :id="id + '-sampling'"
        v-model="draft.enable_sampling"
        :label="t('admin.ops.systemLogs.sampling')"
        :hint="t('admin.ops.systemLogs.samplingHint')"
      />
      <div class="grid gap-4 sm:grid-cols-2">
        <label>
          <span class="input-label">{{ t('admin.ops.systemLogs.initial') }}</span>
          <input
            v-model.number="draft.sampling_initial"
            type="number"
            min="1"
            required
            class="input"
            :disabled="!draft.enable_sampling"
          />
        </label>
        <label>
          <span class="input-label">{{ t('admin.ops.systemLogs.thereafter') }}</span>
          <input
            v-model.number="draft.sampling_thereafter"
            type="number"
            min="1"
            required
            class="input"
            :disabled="!draft.enable_sampling"
          />
        </label>
      </div>
    </form>
    <div v-else role="alert" class="space-y-2">
      <p class="text-sm text-ink-secondary">{{ t('admin.ops.systemLogs.configFailed') }}</p>
      <button type="button" class="btn btn-secondary" @click="load">{{ t('common.retry') }}</button>
    </div>
    <template v-if="draft" #footer>
      <div class="flex flex-wrap justify-between gap-2">
        <button
          type="button"
          class="btn btn-secondary"
          :disabled="saving"
          @click="confirmReset = true"
          >{{ t('admin.ops.systemLogs.resetConfig') }}</button
        >
        <button type="submit" :form="id" class="btn btn-primary" :disabled="saving">{{
          saving ? t('common.saving') : t('admin.ops.systemLogs.saveConfig')
        }}</button>
      </div>
    </template>
  </BaseDialog>
  <ConfirmDialog
    :show="confirmReset"
    :title="t('admin.ops.systemLogs.resetConfig')"
    :message="t('admin.ops.systemLogs.resetConfirm')"
    :loading="saving"
    :z-index="Z_INDEX.MODAL_NESTED"
    @cancel="!saving && (confirmReset = false)"
    @confirm="save(true)"
  />
</template>
