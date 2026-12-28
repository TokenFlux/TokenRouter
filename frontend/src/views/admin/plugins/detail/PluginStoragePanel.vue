<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { storage, saveStorage } from '@/api/admin/plugins'
import type { PluginStorage } from '@/api/admin/plugins.types'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import ContentSkeleton from '@/components/common/ContentSkeleton.vue'
import Input from '@/components/common/Input.vue'
import Select from '@/components/common/Select.vue'
import SettingsCard from '@/components/common/settings/SettingsCard.vue'
import SettingRow from '@/components/common/settings/SettingRow.vue'
import SettingsNotice from '@/components/common/settings/SettingsNotice.vue'
import SettingsSaveBar from '@/components/common/settings/SettingsSaveBar.vue'
import { isStepUpCancelled, useStepUp } from '@/composables/useStepUp'
import { useAppStore } from '@/stores/app'
import { pluginErrorMessage } from '../pluginErrors'

// PluginStoragePanel.vue edits the namespace ceilings independently of issuance
// permissions. Usage is a read-only snapshot and never travels in a quota write.
// A plugin switch invalidates pending reads and any step-up continuation.
const props = defineProps<{
  pluginId: string // Active installation identity.
  readOnly: boolean // Emergency switch disallows writes.
}>()
const { t, locale } = useI18n()
const stepUp = useStepUp()
const app = useAppStore()
const current = shallowRef<PluginStorage>()
const loading = ref(false)
const saving = ref(false)
const error = ref('')
const keys = ref('')
const size = ref('')
const unit = ref(1)
let generation = 0

// Choose the largest exact unit so opening and saving never rounds a quota.
const units = [
  { label: 'GiB', value: 2 ** 30 },
  { label: 'MiB', value: 2 ** 20 },
  { label: 'KiB', value: 1024 },
  { label: 'B', value: 1 },
]
const maxKeys = 2147483647
const maxSize = computed(() => Math.floor(Number.MAX_SAFE_INTEGER / unit.value))
const numberFormat = computed(
  () => new Intl.NumberFormat(locale.value, { maximumFractionDigits: 2 }),
)

/** bytes formats display sizes only. The editable values remain integers. */
function bytes(value: number): string {
  const scale = units.find((option) => value >= option.value) ?? units[3]
  return numberFormat.value.format(value / scale.value) + ' ' + scale.label
}

/** whole rejects empty, decimal, exponential and unsafe entries, keeping zero valid. */
function whole(value: string, max: number): number | null {
  if (!/^\d+$/.test(value)) return null
  const n = Number(value)
  return Number.isSafeInteger(n) && n <= max ? n : null
}

const keyCount = computed(() => whole(keys.value, maxKeys))
const capacity = computed(() => whole(size.value, maxSize.value))
const dirty = computed(
  () =>
    !!current.value &&
    (keyCount.value !== current.value.max_keys ||
      capacity.value === null ||
      capacity.value * unit.value !== current.value.max_bytes),
)
const blocked = computed(
  () =>
    !!current.value &&
    capacity.value !== null &&
    keyCount.value !== null &&
    (current.value.used_keys >= keyCount.value ||
      current.value.used_bytes >= capacity.value * unit.value),
)
const usage = computed(() => {
  const v = current.value
  if (!v) return []
  return [
    {
      label: t('admin.plugins.storage.capacity'),
      used: v.used_bytes,
      limit: v.max_bytes,
      format: bytes,
    },
    {
      label: t('admin.plugins.storage.keys'),
      used: v.used_keys,
      limit: v.max_keys,
      format: numberFormat.value.format,
    },
  ]
})

/** discard also establishes the baseline after a successful load or save. */
function discard(): void {
  if (!current.value) return
  const quota = current.value
  unit.value = units.find((option) => quota.max_bytes % option.value === 0)!.value
  keys.value = String(quota.max_keys)
  size.value = String(quota.max_bytes / unit.value)
  error.value = ''
}

/** load never overwrites an edited form or a different installation's policy. */
async function load(): Promise<void> {
  const ticket = ++generation
  loading.value = true
  error.value = ''
  try {
    const snapshot = await storage(props.pluginId)
    if (ticket !== generation) return
    current.value = snapshot
    discard()
  } catch (failure) {
    if (ticket === generation)
      error.value = pluginErrorMessage(failure, t('admin.plugins.loadFailed'))
  } finally {
    if (ticket === generation) loading.value = false
  }
}

/** save persists both ceilings in one step-up protected request. */
async function save(): Promise<void> {
  if (
    props.readOnly ||
    saving.value ||
    loading.value ||
    !dirty.value ||
    keyCount.value === null ||
    capacity.value === null
  )
    return
  const id = props.pluginId
  const ticket = generation
  const quota = { max_keys: keyCount.value, max_bytes: capacity.value * unit.value }
  saving.value = true
  error.value = ''
  try {
    const updated = await stepUp.run(() => saveStorage(id, quota))
    if (ticket !== generation) return
    current.value = updated
    discard()
    app.showSuccess(t('admin.plugins.saved'))
  } catch (failure) {
    if (ticket === generation && !isStepUpCancelled(failure))
      error.value = pluginErrorMessage(failure, t('admin.plugins.saveFailed'))
  } finally {
    if (ticket === generation) saving.value = false
  }
}

watch(
  () => props.pluginId,
  () => {
    stepUp.onCancel()
    current.value = undefined
    saving.value = false
    void load()
  },
  { immediate: true },
)
onBeforeUnmount(() => {
  generation++
  stepUp.onCancel()
})
</script>

<template>
  <form novalidate class="space-y-4" @submit.prevent="save">
    <SettingsNotice v-if="readOnly" tone="warning">{{
      t('admin.plugins.disabledNotice')
    }}</SettingsNotice>
    <SettingsNotice v-if="error" tone="error">{{ error }}</SettingsNotice>
    <SettingsCard
      :title="t('admin.plugins.storage.title')"
      :description="t('admin.plugins.storage.hint')"
    >
      <template #actions>
        <button
          type="button"
          class="btn btn-secondary"
          :disabled="loading || saving || dirty"
          @click="load"
          >{{ t(error && !current ? 'common.retry' : 'admin.plugins.refresh') }}</button
        >
      </template>
      <ContentSkeleton v-if="loading" variant="form" :rows="2" />
      <div v-else-if="current" class="grid gap-6 md:grid-cols-2">
        <div v-for="row in usage" :key="row.label" class="min-w-0 space-y-2">
          <div class="flex flex-wrap items-baseline justify-between gap-2 text-sm">
            <span class="font-medium text-ink-ui">{{ row.label }}</span>
            <span class="tabular-nums text-ink-secondary"
              >{{ row.format(row.used) }} / {{ row.format(row.limit) }}</span
            >
          </div>
          <div
            role="meter"
            :aria-label="row.label"
            aria-valuemin="0"
            aria-valuemax="100"
            :aria-valuenow="row.limit ? Math.min(100, (100 * row.used) / row.limit) : 100"
            :aria-valuetext="t('admin.plugins.storage.used', { value: row.format(row.used) })"
            class="h-2 overflow-hidden rounded-full bg-surface-hover"
          >
            <div
              :class="row.used >= row.limit ? 'bg-amber-500' : 'bg-primary-500'"
              class="h-full rounded-full"
              :style="{
                width: (row.limit ? Math.min(100, (100 * row.used) / row.limit) : 100) + '%',
              }"
            />
          </div>
          <p class="text-sm tabular-nums text-ink-secondary">{{
            t('admin.plugins.storage.remaining', {
              value: row.format(Math.max(0, row.limit - row.used)),
            })
          }}</p>
        </div>
      </div>
    </SettingsCard>
    <SettingsCard
      v-if="current && !loading"
      :title="t('admin.plugins.storage.ceiling')"
      :description="t('admin.plugins.storage.policy')"
    >
      <SettingRow
        id="storage-size"
        label-for="storage-size"
        :label="t('admin.plugins.storage.maxBytes')"
        :hint="t('admin.plugins.storage.maxBytesHint')"
        field
      >
        <div class="flex items-start gap-2">
          <Input
            id="storage-size"
            v-model="size"
            inputmode="numeric"
            :disabled="readOnly || saving"
            :error="
              capacity === null
                ? t('admin.plugins.storage.invalid', { max: numberFormat.format(maxSize) })
                : ''
            "
          />
          <Select
            v-model="unit"
            class="w-24 shrink-0"
            :options="units"
            :aria-label="t('admin.plugins.storage.unit')"
            :disabled="readOnly || saving"
          />
        </div>
      </SettingRow>
      <SettingRow
        id="storage-keys"
        label-for="storage-keys"
        :label="t('admin.plugins.storage.maxKeys')"
        :hint="t('admin.plugins.storage.maxKeysHint')"
        field
      >
        <Input
          id="storage-keys"
          v-model="keys"
          inputmode="numeric"
          :disabled="readOnly || saving"
          :error="
            keyCount === null
              ? t('admin.plugins.storage.invalid', { max: numberFormat.format(maxKeys) })
              : ''
          "
        />
      </SettingRow>
      <SettingsNotice v-if="blocked" tone="warning">{{
        t('admin.plugins.storage.blocked')
      }}</SettingsNotice>
    </SettingsCard>
    <SettingsSaveBar :visible="dirty && !readOnly" :message="t('admin.settings.unsavedChanges')">
      <button
        type="button"
        class="btn bg-transparent text-white/70 hover:bg-white/10 hover:text-white dark:text-dark-200 dark:hover:bg-surface-hover"
        :disabled="saving"
        @click="discard"
        >{{ t('admin.settings.discardChanges') }}</button
      >
      <button
        type="submit"
        class="btn btn-primary"
        :disabled="saving || capacity === null || keyCount === null"
        >{{ saving ? t('common.saving') : t('common.save') }}</button
      >
    </SettingsSaveBar>
  </form>
  <TotpStepUpDialog :controller="stepUp" />
</template>
