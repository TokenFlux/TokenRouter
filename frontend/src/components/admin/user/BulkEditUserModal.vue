<template>
  <BaseDialog :show="show" :title="t('admin.users.bulkLimits.title')" width="normal" @close="close">
    <template #subtitle>
      <p class="mt-1 text-xs text-ink-secondary">
        {{ t('admin.users.bulkLimits.subtitle', { count: selectedIds.length }) }}
      </p>
    </template>
    <form
      id="bulk-edit-user-limits-form"
      novalidate
      class="space-y-4"
      :inert="submitting || undefined"
      @submit.prevent="handleSubmit"
    >
      <div class="grid gap-4 sm:grid-cols-2">
        <BulkApplyField
          v-for="field in limits"
          :id="'bulk-' + field.id"
          :key="field.key"
          v-model="field.enabled"
          :label="t(field.label)"
          :apply-testid="'enable-' + field.id"
          :class="{ 'sm:col-span-2': !canEditRate && field.key === 'api_key_limit' }"
          plain
        >
          <input
            :id="'bulk-' + field.id"
            v-model="field.value"
            type="number"
            min="0"
            :max="MAX_USER_LIMIT"
            step="1"
            class="input"
            :class="{ 'input-error': invalidLimit(field) }"
            :aria-invalid="invalidLimit(field)"
            :disabled="!field.enabled"
            :aria-labelledby="'bulk-' + field.id + '-label'"
            :placeholder="t('admin.users.bulkLimits.zeroHint')"
            :data-test="field.id + '-input'"
          />
          <p v-if="invalidLimit(field)" class="input-error-text" role="alert">
            {{ t('admin.users.bulkLimits.invalidLimit', { max: MAX_USER_LIMIT.toLocaleString() }) }}
          </p>
        </BulkApplyField>

        <BulkApplyField
          v-if="canEditRate"
          id="bulk-recharge-multiplier"
          v-model="rate.enabled"
          :label="t('admin.users.columns.balanceRechargeMultiplier')"
          apply-testid="enable-recharge-multiplier"
          plain
        >
          <input
            v-if="rate.reset"
            type="text"
            class="input"
            disabled
            aria-labelledby="bulk-recharge-multiplier-label"
            :value="t('admin.users.bulkLimits.globalRate')"
          />
          <input
            v-else
            v-model="rate.value"
            type="number"
            step="any"
            class="input"
            :class="{ 'input-error': invalidRate }"
            :aria-invalid="invalidRate"
            :disabled="!rate.enabled"
            aria-labelledby="bulk-recharge-multiplier-label"
            data-test="recharge-multiplier-input"
            :placeholder="t('admin.users.bulkLimits.ratePlaceholder')"
          />
          <p v-if="invalidRate" class="input-error-text" role="alert">
            {{ t('admin.users.form.balanceRechargeMultiplierInvalid') }}
          </p>
          <label class="flex items-center gap-2 text-xs text-ink-ui">
            <input
              v-model="rate.reset"
              type="checkbox"
              :disabled="!rate.enabled"
              data-test="reset-recharge-multiplier"
            />
            {{ t('admin.users.bulkLimits.followGlobal') }}
          </label>
        </BulkApplyField>
      </div>
      <SettingsNotice v-if="selectionTooLarge" tone="error">
        {{ t('admin.users.bulkLimits.selectionLimit', { max: MAX_BATCH_USER_IDS }) }}
      </SettingsNotice>
    </form>

    <template #footer>
      <div class="flex justify-end gap-2">
        <button type="button" class="btn btn-secondary" :disabled="submitting" @click="close">
          {{ t('common.cancel') }}
        </button>
        <button
          type="submit"
          form="bulk-edit-user-limits-form"
          class="btn btn-primary"
          :disabled="!changes || submitting"
          data-test="submit"
        >
          {{
            submitting ? t('admin.users.bulkLimits.applying') : t('admin.users.bulkLimits.apply')
          }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { BatchUpdateUserLimitsRequest } from '@/api/admin/users'
import { useAppStore } from '@/stores/app'
import { extractApiErrorMessage } from '@/utils/apiError'
import BaseDialog from '@/components/common/BaseDialog.vue'
import BulkApplyField from '@/components/common/settings/BulkApplyField.vue'
import SettingsNotice from '@/components/common/settings/SettingsNotice.vue'
import { MAX_USER_LIMIT } from '@/constants/user'

// BulkEditUserModal.vue prepares a sparse patch for explicitly selected users.
// The confirmation and the write share a snapshot of the IDs and changed fields.
// Only a deliberate reset can remove a personal recharge rate.

interface LimitField {
  key: 'concurrency' | 'rpm_limit' | 'api_key_limit' // Integer field in the request.
  id: string // Form control identifier.
  label: string // Localized field label key.
  enabled: boolean // Whether to include this field in the patch.
  value: number | '' // Empty inputs never imply an unlimited cap.
}

const props = defineProps<{
  show: boolean // Parent-controlled dialog visibility.
  selectedIds: number[] // Explicit user identifiers across pages.
  canEditRate: boolean // Additional account-edit permission for payment terms.
}>()
const emit = defineEmits<{
  close: [] // Parent closure request.
  success: [affected: number] // Number of updated users.
}>()

const MAX_BATCH_USER_IDS = 500
const { t } = useI18n()
const appStore = useAppStore()
const submitting = ref(false)
const limits = ref<LimitField[]>([
  {
    key: 'concurrency',
    id: 'concurrency',
    label: 'admin.users.columns.concurrency',
    enabled: false,
    value: '',
  },
  {
    key: 'rpm_limit',
    id: 'rpm-limit',
    label: 'admin.users.form.rpmLimit',
    enabled: false,
    value: '',
  },
  {
    key: 'api_key_limit',
    id: 'api-key-limit',
    label: 'admin.users.form.apiKeyLimit',
    enabled: false,
    value: '',
  },
])
const rate = ref({ enabled: false, reset: false, value: '' as number | '' })
const selectionTooLarge = computed(() => props.selectedIds.length > MAX_BATCH_USER_IDS)

// Blank drafts keep submission disabled without showing errors before typing.
function invalidLimit({ enabled, value }: LimitField) {
  return (
    enabled && value !== '' && (!Number.isInteger(value) || value < 0 || value > MAX_USER_LIMIT)
  )
}

const invalidRate = computed(() => {
  const { enabled, reset, value } = rate.value
  return enabled && !reset && value !== '' && (!Number.isFinite(value) || value <= 0)
})

// A checked field must be complete so the server never applies a partial draft.
const changes = computed(() => {
  if (!props.selectedIds.length || selectionTooLarge.value) return null
  const request: BatchUpdateUserLimitsRequest = { user_ids: [...props.selectedIds], all: false }
  const fields: string[] = []
  for (const field of limits.value) {
    if (!field.enabled) continue
    if (field.value === '' || invalidLimit(field)) return null
    request[field.key] = field.value
    fields.push(
      t('admin.users.bulkLimits.fieldValue', {
        field: t(field.label),
        value: field.value === 0 ? t('admin.users.bulkLimits.unlimited') : field.value,
      }),
    )
  }
  if (props.canEditRate && rate.value.enabled) {
    const { reset, value } = rate.value
    if (invalidRate.value || (!reset && value === '')) return null
    request.balance_recharge_multiplier = reset ? null : Number(value)
    fields.push(
      t('admin.users.bulkLimits.fieldValue', {
        field: t('admin.users.columns.balanceRechargeMultiplier'),
        value: reset ? t('admin.users.bulkLimits.followGlobal') : value,
      }),
    )
  }
  return fields.length ? { request, fields } : null
})

watch(
  () => props.show,
  (show) => {
    if (!show) return
    for (const field of limits.value) {
      field.enabled = false
      field.value = ''
    }
    rate.value = { enabled: false, reset: false, value: '' }
  },
)

// Keep the selection stable while the server is applying the confirmed changes.
function close() {
  if (!submitting.value) emit('close')
}

async function handleSubmit() {
  if (submitting.value || !changes.value) return
  const { request, fields } = changes.value
  const message = t('admin.users.bulkLimits.confirm', {
    count: request.user_ids.length,
    fields: fields.join('\n'),
  })
  if (!window.confirm(message)) return

  submitting.value = true
  try {
    const { affected } = await adminAPI.users.batchUpdateLimits(request)
    appStore.showSuccess(t('admin.users.bulkLimits.success', { count: affected }))
    emit('success', affected)
    emit('close')
  } catch (error: unknown) {
    appStore.showError(extractApiErrorMessage(error, t('admin.users.bulkLimits.failed')))
  } finally {
    submitting.value = false
  }
}
</script>
