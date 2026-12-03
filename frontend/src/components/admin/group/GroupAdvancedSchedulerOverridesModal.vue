<template>
  <BaseDialog
    :show="show"
    :title="t('admin.groups.advancedSchedulerOverrides.title')"
    width="wide"
    :z-index="Z_INDEX.MODAL_NESTED"
    @close="emit('close')"
  >
    <form id="advanced-scheduler-overrides-form" class="space-y-6" @submit.prevent="handleSave">
      <p class="text-sm leading-6 text-gray-500 dark:text-gray-400">
        {{ t('admin.groups.advancedSchedulerOverrides.description') }}
      </p>

      <div>
        <div class="mb-3">
          <h4 class="text-sm font-semibold text-gray-900 dark:text-white">
            {{ t('admin.groups.advancedSchedulerOverrides.presetsTitle') }}
          </h4>
          <p class="input-hint">
            {{ t('admin.groups.advancedSchedulerOverrides.presetsHint') }}
          </p>
        </div>
        <div class="grid gap-3 sm:grid-cols-2">
          <button
            v-for="card in presetCards"
            :key="card.key"
            type="button"
            :data-test="`scheduler-preset-${card.key}`"
            :aria-pressed="draft.preset === card.key"
            :class="[
              'flex flex-col justify-between rounded-control border p-3.5 text-left transition-colors',
              draft.preset === card.key
                ? 'border-primary-500 bg-primary-50 text-primary-800 dark:border-primary-500/15 dark:bg-primary-500/8 dark:text-primary-500'
                : 'border-gray-200 bg-white text-gray-700 hover:border-gray-300 dark:border-dark-600 dark:bg-dark-800 dark:text-dark-300 dark:hover:border-dark-500',
            ]"
            @click="applyPreset(card.key)"
          >
            <div>
              <div class="flex items-center justify-between gap-2">
                <span class="text-sm font-semibold">{{ card.title }}</span>
                <span
                  class="rounded-compact border border-current/20 px-1.5 py-0.5 text-xs font-medium opacity-85"
                >
                  {{ card.badge }}
                </span>
              </div>
              <p class="mt-1.5 text-xs leading-5 opacity-80">{{ card.description }}</p>
            </div>
          </button>
        </div>
      </div>

      <div class="grid gap-4 sm:grid-cols-2">
        <div>
          <label class="input-label">{{
            t('admin.groups.advancedSchedulerOverrides.priorityMode')
          }}</label>
          <Select
            :model-value="draft.priorityMode"
            :options="priorityModeOptions"
            @update:model-value="updatePriorityMode"
          />
        </div>
        <div>
          <label class="input-label">{{
            t('admin.groups.advancedSchedulerOverrides.stickyWeighted')
          }}</label>
          <Select
            :model-value="draft.stickyWeighted"
            :options="booleanOptions"
            @update:model-value="(val) => updateBooleanSwitch('stickyWeighted', val)"
          />
        </div>
        <div>
          <label class="input-label">{{
            t('admin.groups.advancedSchedulerOverrides.subscriptionPriority')
          }}</label>
          <Select
            :model-value="draft.subscriptionPriority"
            :options="booleanOptions"
            @update:model-value="(val) => updateBooleanSwitch('subscriptionPriority', val)"
          />
        </div>
        <div>
          <label class="input-label">{{
            t('admin.groups.advancedSchedulerOverrides.stickyEscapeEnabled')
          }}</label>
          <Select
            :model-value="draft.stickyEscapeEnabled"
            :options="booleanOptions"
            @update:model-value="(val) => updateBooleanSwitch('stickyEscapeEnabled', val)"
          />
        </div>
      </div>

      <div
        v-if="groupId && groupId > 0"
        class="rounded-control border border-gray-200 p-4 dark:border-dark-600"
        data-test="advanced-scheduler-live-preview"
      >
        <div class="flex items-start justify-between gap-3">
          <div>
            <h4 class="text-sm font-semibold text-gray-900 dark:text-white">
              {{ t('admin.groups.advancedSchedulerOverrides.previewTitle') }}
            </h4>
            <p class="input-hint">
              {{ t('admin.groups.advancedSchedulerOverrides.previewHint') }}
            </p>
          </div>
          <button
            type="button"
            class="btn btn-secondary btn-sm shrink-0"
            data-test="advanced-scheduler-preview-refresh"
            :disabled="previewLoading"
            @click="loadGroupScorePreview(true)"
          >
            <Icon name="refresh" size="sm" :class="previewLoading ? 'animate-spin' : ''" />
            {{ t('admin.groups.advancedSchedulerOverrides.previewRefresh') }}
          </button>
        </div>

        <p
          v-if="previewLoading && previewCandidates.length === 0"
          class="mt-3 text-xs text-gray-500 dark:text-dark-400"
        >
          {{ t('admin.groups.advancedSchedulerOverrides.previewLoading') }}
        </p>
        <p
          v-else-if="previewCandidates.length === 0"
          class="mt-3 text-xs text-gray-500 dark:text-dark-400"
        >
          {{ t('admin.groups.advancedSchedulerOverrides.previewEmpty') }}
        </p>
        <div v-else class="mt-3 space-y-2.5">
          <div
            v-for="candidate in previewCandidates"
            :key="candidate.id"
            class="rounded-control border border-gray-100 px-3 py-2 dark:border-dark-700"
          >
            <div class="flex flex-wrap items-center justify-between gap-2 text-xs">
              <div class="flex min-w-0 items-center gap-2">
                <span class="font-mono text-gray-400 dark:text-dark-400"
                  >#{{ candidate.rank }}</span
                >
                <span class="truncate font-medium text-gray-900 dark:text-gray-100">{{
                  candidate.name
                }}</span>
                <span class="text-gray-500 dark:text-dark-400">P{{ candidate.priority }}</span>
                <span
                  :class="poolStateBadgeClass(candidate.pool_state)"
                  class="rounded-compact px-1.5 py-0.5 text-xs font-medium"
                >
                  {{ poolStateLabel(candidate.pool_state) }}
                </span>
              </div>
              <div class="flex items-center gap-3 font-mono">
                <span class="text-gray-600 dark:text-dark-300">{{
                  candidate.final_score.toFixed(2)
                }}</span>
                <span class="w-14 text-right font-semibold text-gray-900 dark:text-gray-100">
                  {{ formatProbability(candidate.selection_probability) }}
                </span>
              </div>
            </div>
            <div class="mt-1.5 h-1.5 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700">
              <div
                class="h-full rounded-full bg-primary-500 transition-all"
                :style="{ width: probabilityWidth(candidate.selection_probability) }"
              ></div>
            </div>
          </div>
        </div>
      </div>

      <div class="border-t border-gray-200 pt-4 dark:border-dark-600">
        <div class="flex items-center justify-between gap-3">
          <div>
            <h4 class="text-sm font-semibold text-gray-900 dark:text-white">
              {{ t('admin.groups.advancedSchedulerOverrides.weightsTitle') }}
            </h4>
            <p class="input-hint">{{ t('admin.groups.advancedSchedulerOverrides.weightsHint') }}</p>
          </div>
          <button
            type="button"
            class="btn btn-ghost btn-sm shrink-0"
            data-test="advanced-scheduler-toggle-raw"
            :aria-expanded="advancedParametersOpen"
            @click="advancedParametersOpen = !advancedParametersOpen"
          >
            {{
              advancedParametersOpen
                ? t('admin.groups.advancedSchedulerOverrides.advancedToggleHide')
                : t('admin.groups.advancedSchedulerOverrides.advancedToggleShow')
            }}
          </button>
        </div>

        <Collapse :open="advancedParametersOpen">
          <div class="mt-4 grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
            <div v-for="field in numericFields" :key="field.key">
              <label class="input-label">{{
                t(`admin.groups.advancedSchedulerOverrides.fields.${field.key}`)
              }}</label>
              <input
                v-model="draft[field.key]"
                type="number"
                :min="field.integer ? 1 : 0"
                :step="field.integer ? 1 : 'any'"
                class="input"
                inputmode="decimal"
                :placeholder="t('admin.groups.advancedSchedulerOverrides.inheritPlaceholder')"
                @input="markCustomIfPresetSelected"
              />
              <p class="input-hint">
                {{ t('admin.groups.advancedSchedulerOverrides.inheritHint') }}
              </p>
            </div>
          </div>
        </Collapse>
      </div>

      <p v-if="errorMessage" class="text-sm text-red-600 dark:text-red-400">{{ errorMessage }}</p>
    </form>

    <template #footer>
      <div class="flex flex-wrap items-center justify-between gap-3">
        <button
          type="button"
          class="btn btn-ghost"
          data-test="advanced-scheduler-overrides-reset"
          @click="resetToInherit"
        >
          <Icon name="refresh" size="sm" />
          {{ t('admin.groups.advancedSchedulerOverrides.reset') }}
        </button>
        <div class="flex gap-3">
          <button type="button" class="btn btn-secondary" @click="emit('close')">
            {{ t('common.cancel') }}
          </button>
          <button
            type="submit"
            form="advanced-scheduler-overrides-form"
            class="btn btn-primary"
            data-test="advanced-scheduler-overrides-save"
          >
            <Icon name="check" size="sm" :animate-on-hover="false" />
            {{ t('common.save') }}
          </button>
        </div>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { Z_INDEX } from '@/constants/overlay'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { AdvancedSchedulerScoreDiagnosticCandidate } from '@/api/admin/providers.types'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Collapse from '@/components/common/Collapse.vue'
import Select from '@/components/common/Select.vue'
import Icon from '@/components/icons/Icon.vue'
import type {
  GroupAdvancedSchedulerOverrides,
  GroupAdvancedSchedulerPreset,
  GroupAdvancedSchedulerPriorityMode,
} from '@/api/groups.types'

// GroupAdvancedSchedulerOverridesModal.vue edits optional group scheduler overrides,
// applies workload presets, and displays a live candidate traffic-split snapshot for
// saved advanced groups. Inherited selectors and blank numeric inputs omit their keys on
// save so groups continue inheriting gateway defaults unless explicitly overridden.
//
// Applying a scene template populates matching switches, priority mode, and numeric
// weights in one step, while subsequent manual edits transition a named preset to custom
// mode without adding unsolicited keys to sparse drafts. Asynchronous preview requests
// track a monotonic generation counter so late responses from previous openings or rapid
// refreshes cannot overwrite newer dialog state.

// props supplies parent-owned editor visibility, sparse overrides, and an optional
// persisted group ID for read-only candidate score previews.
const props = defineProps<{
  show: boolean // dialog visibility flag
  // modelValue supplies the parent-owned sparse override map edited by these controls.
  modelValue: GroupAdvancedSchedulerOverrides
  // groupId identifies an existing persisted group when editing; omitted during creation.
  groupId?: number
}>()

// emit forwards dialog close requests and validated replacement override payloads.
const emit = defineEmits<{
  close: [] // request dialog closure
  save: [
    value: GroupAdvancedSchedulerOverrides, // replacement field value
  ] // validated scheduler overrides
}>()

// t resolves localized labels, preset descriptions, and validation messages.
const { t } = useI18n()

// BooleanDraft distinguishes inherited scheduler switches from explicit boolean overrides.
type BooleanDraft = 'inherit' | 'true' | 'false'
// PresetDraft distinguishes omitted preset metadata from explicit template selections.
type PresetDraft = 'inherit' | GroupAdvancedSchedulerPreset
// PriorityModeDraft distinguishes inherited priority handling from explicit group overrides.
type PriorityModeDraft = 'inherit' | GroupAdvancedSchedulerPriorityMode
// BooleanSwitchKey names the three tri-state boolean fields on draft.
type BooleanSwitchKey = 'stickyWeighted' | 'subscriptionPriority' | 'stickyEscapeEnabled'

// NumericKey names the fourteen numeric draft fields displayed in the raw tuning grid.
type NumericKey =
  | 'ewmaErrorRateAlpha'
  | 'ewmaTTFTAlpha'
  | 'stickyEscapeTTFTMs'
  | 'stickyEscapeErrorRate'
  | 'lbTopK'
  | 'weightPriority'
  | 'weightLoad'
  | 'weightQueue'
  | 'weightErrorRate'
  | 'weightTTFT'
  | 'weightReset'
  | 'weightQuotaHeadroom'
  | 'weightPreviousResponse'
  | 'weightSessionSticky'

// NumericOverrideKey excludes string and boolean properties from numeric payload keys.
type NumericOverrideKey = Exclude<
  keyof GroupAdvancedSchedulerOverrides,
  | 'preset'
  | 'priority_mode'
  | 'sticky_weighted_enabled'
  | 'subscription_priority_enabled'
  | 'sticky_escape_enabled'
>

// draft, errorMessage, and advancedParametersOpen own unsaved form state, validation
// errors, and whether the raw numeric grid is expanded.
const draft = reactive<
  Record<NumericKey, string | number> & {
    preset: PresetDraft // selected scene template or inherit
    priorityMode: PriorityModeDraft // priority partition mode or inherit
    stickyWeighted: BooleanDraft // sticky weighting override
    subscriptionPriority: BooleanDraft // subscription priority override
    stickyEscapeEnabled: BooleanDraft // sticky escape override
  }
>({
  preset: 'inherit',
  priorityMode: 'inherit',
  stickyWeighted: 'inherit',
  subscriptionPriority: 'inherit',
  stickyEscapeEnabled: 'inherit',
  ewmaErrorRateAlpha: '',
  ewmaTTFTAlpha: '',
  stickyEscapeTTFTMs: '',
  stickyEscapeErrorRate: '',
  lbTopK: '',
  weightPriority: '',
  weightLoad: '',
  weightQueue: '',
  weightErrorRate: '',
  weightTTFT: '',
  weightReset: '',
  weightQuotaHeadroom: '',
  weightPreviousResponse: '',
  weightSessionSticky: '',
})
const errorMessage = ref('')
const advancedParametersOpen = ref(false)

// previewLoading, previewCandidates, previewGeneration, cachedSampleProviderId,
// cachedSampleGroupId, previewDebounceTimer, and hydratingDraft manage real-time draft
// simulation snapshots while discarding stale completions, timers, and hydration echoes.
const previewLoading = ref(false)
const previewCandidates = ref<AdvancedSchedulerScoreDiagnosticCandidate[]>([])
let previewGeneration = 0
let cachedSampleProviderId: number | null = null
let cachedSampleGroupId: number | null = null
let previewDebounceTimer: ReturnType<typeof setTimeout> | null = null
let hydratingDraft = false

// booleanOptions presents inheritance separately from explicit enabled and disabled overrides.
const booleanOptions = computed(() => [
  { value: 'inherit', label: t('admin.groups.advancedSchedulerOverrides.inherit') },
  { value: 'true', label: t('admin.groups.advancedSchedulerOverrides.enabled') },
  { value: 'false', label: t('admin.groups.advancedSchedulerOverrides.disabled') },
])

// priorityModeOptions presents gateway inheritance alongside tiered spillover and linear weighting.
const priorityModeOptions = computed(() => [
  { value: 'inherit', label: t('admin.groups.advancedSchedulerOverrides.inherit') },
  {
    value: 'tiered_spillover',
    label: t('admin.groups.advancedSchedulerOverrides.priorityModes.tieredSpillover'),
  },
  {
    value: 'weighted',
    label: t('admin.groups.advancedSchedulerOverrides.priorityModes.weighted'),
  },
])

// presetCards describes the four workload templates rendered at the top of the modal.
const presetCards = computed<
  Array<{
    key: GroupAdvancedSchedulerPreset // preset payload identifier
    title: string // localized card heading
    badge: string // localized short tag
    description: string // localized workload guidance
  }>
>(() => [
  {
    key: 'coding_agent_sticky',
    title: t('admin.groups.advancedSchedulerOverrides.presets.codingAgentSticky.title'),
    badge: t('admin.groups.advancedSchedulerOverrides.presets.codingAgentSticky.badge'),
    description: t('admin.groups.advancedSchedulerOverrides.presets.codingAgentSticky.description'),
  },
  {
    key: 'low_latency_lb',
    title: t('admin.groups.advancedSchedulerOverrides.presets.lowLatencyLb.title'),
    badge: t('admin.groups.advancedSchedulerOverrides.presets.lowLatencyLb.badge'),
    description: t('admin.groups.advancedSchedulerOverrides.presets.lowLatencyLb.description'),
  },
  {
    key: 'primary_standby',
    title: t('admin.groups.advancedSchedulerOverrides.presets.primaryStandby.title'),
    badge: t('admin.groups.advancedSchedulerOverrides.presets.primaryStandby.badge'),
    description: t('admin.groups.advancedSchedulerOverrides.presets.primaryStandby.description'),
  },
  {
    key: 'custom',
    title: t('admin.groups.advancedSchedulerOverrides.presets.custom.title'),
    badge: t('admin.groups.advancedSchedulerOverrides.presets.custom.badge'),
    description: t('admin.groups.advancedSchedulerOverrides.presets.custom.description'),
  },
])

// presetTemplates defines the exact override bundles applied when selecting a named preset.
const presetTemplates: Record<
  Exclude<GroupAdvancedSchedulerPreset, 'custom'>,
  GroupAdvancedSchedulerOverrides
> = {
  coding_agent_sticky: {
    preset: 'coding_agent_sticky',
    priority_mode: 'tiered_spillover',
    sticky_weighted_enabled: false,
    sticky_escape_enabled: true,
    sticky_escape_error_rate: 0.2,
    sticky_escape_ttft_ms: 12000,
    ewma_error_rate_alpha: 0.25,
    ewma_ttft_alpha: 0.2,
    lb_top_k: 4,
    weight_priority: 0.6,
    weight_load: 1.0,
    weight_queue: 0.8,
    weight_error_rate: 1.5,
    weight_ttft: 0.35,
    weight_quota_headroom: 0.3,
  },
  low_latency_lb: {
    preset: 'low_latency_lb',
    priority_mode: 'weighted',
    sticky_weighted_enabled: true,
    sticky_escape_enabled: true,
    sticky_escape_error_rate: 0.25,
    sticky_escape_ttft_ms: 8000,
    ewma_error_rate_alpha: 0.25,
    ewma_ttft_alpha: 0.25,
    lb_top_k: 3,
    weight_priority: 0.2,
    weight_load: 1.2,
    weight_queue: 1.0,
    weight_error_rate: 1.4,
    weight_ttft: 0.8,
    weight_previous_response: 3.0,
    weight_session_sticky: 1.2,
  },
  primary_standby: {
    preset: 'primary_standby',
    priority_mode: 'tiered_spillover',
    subscription_priority_enabled: true,
    sticky_weighted_enabled: false,
    sticky_escape_enabled: true,
    sticky_escape_error_rate: 0.2,
    sticky_escape_ttft_ms: 15000,
    ewma_error_rate_alpha: 0.3,
    ewma_ttft_alpha: 0.2,
    lb_top_k: 5,
    weight_priority: 1.2,
    weight_load: 1.0,
    weight_queue: 0.9,
    weight_error_rate: 1.6,
    weight_ttft: 0.3,
    weight_quota_headroom: 0.5,
  },
}

// numericFields maps displayed scheduler inputs to their validation category in stable DOM order.
const numericFields: Array<{
  key: NumericKey // selected property identifier
  integer?: boolean // positive integer requirement
}> = [
  { key: 'ewmaErrorRateAlpha' },
  { key: 'ewmaTTFTAlpha' },
  { key: 'stickyEscapeTTFTMs', integer: true },
  { key: 'stickyEscapeErrorRate' },
  { key: 'lbTopK', integer: true },
  { key: 'weightPriority' },
  { key: 'weightLoad' },
  { key: 'weightQueue' },
  { key: 'weightErrorRate' },
  { key: 'weightTTFT' },
  { key: 'weightReset' },
  { key: 'weightQuotaHeadroom' },
  { key: 'weightPreviousResponse' },
  { key: 'weightSessionSticky' },
]

// numericSourcePairs pairs local draft keys with serialized API override keys.
const numericSourcePairs: Array<[NumericKey, NumericOverrideKey]> = [
  ['ewmaErrorRateAlpha', 'ewma_error_rate_alpha'],
  ['ewmaTTFTAlpha', 'ewma_ttft_alpha'],
  ['stickyEscapeTTFTMs', 'sticky_escape_ttft_ms'],
  ['stickyEscapeErrorRate', 'sticky_escape_error_rate'],
  ['lbTopK', 'lb_top_k'],
  ['weightPriority', 'weight_priority'],
  ['weightLoad', 'weight_load'],
  ['weightQueue', 'weight_queue'],
  ['weightErrorRate', 'weight_error_rate'],
  ['weightTTFT', 'weight_ttft'],
  ['weightReset', 'weight_reset'],
  ['weightQuotaHeadroom', 'weight_quota_headroom'],
  ['weightPreviousResponse', 'weight_previous_response'],
  ['weightSessionSticky', 'weight_session_sticky'],
]

// resetToInherit clears all scheduler overrides, preset tags, and validation errors.
const resetToInherit = () => {
  draft.preset = 'inherit'
  draft.priorityMode = 'inherit'
  draft.stickyWeighted = 'inherit'
  draft.subscriptionPriority = 'inherit'
  draft.stickyEscapeEnabled = 'inherit'
  for (const field of numericFields) draft[field.key] = ''
  errorMessage.value = ''
}

// markCustomIfPresetSelected switches a named template to custom when the user edits an
// individual control. Unpreseted sparse drafts remain inherited so saving does not inject
// unsolicited preset metadata keys.
const markCustomIfPresetSelected = () => {
  if (draft.preset !== 'inherit' && draft.preset !== 'custom') {
    draft.preset = 'custom'
  }
}

// updatePriorityMode records a selected priority mode on the local draft. If a named workload
// preset was active, it transitions the preset tag to custom.
const updatePriorityMode = (value: string | number | boolean | null) => {
  draft.priorityMode = (String(value || 'inherit') as PriorityModeDraft) || 'inherit'
  markCustomIfPresetSelected()
}

// updateBooleanSwitch records a tri-state boolean selection for the given draft key. Editing a
// switch after choosing a named preset transitions the preset tag to custom.
const updateBooleanSwitch = (key: BooleanSwitchKey, value: string | number | boolean | null) => {
  draft[key] = (String(value || 'inherit') as BooleanDraft) || 'inherit'
  markCustomIfPresetSelected()
}

// hydrate populates draft controls from a sparse override object and opens raw parameters
// automatically when custom overrides exist without a named scene template. Undefined inputs
// reset every field to gateway inheritance and collapse the raw numeric section.
const hydrate = (value: GroupAdvancedSchedulerOverrides | undefined) => {
  resetToInherit()
  if (!value) {
    advancedParametersOpen.value = false
    return
  }
  if (value.preset !== undefined) {
    draft.preset = value.preset
  }
  if (value.priority_mode !== undefined) {
    draft.priorityMode = value.priority_mode
  }
  if (value.sticky_weighted_enabled !== undefined) {
    draft.stickyWeighted = String(value.sticky_weighted_enabled) as BooleanDraft
  }
  if (value.subscription_priority_enabled !== undefined) {
    draft.subscriptionPriority = String(value.subscription_priority_enabled) as BooleanDraft
  }
  if (value.sticky_escape_enabled !== undefined) {
    draft.stickyEscapeEnabled = String(value.sticky_escape_enabled) as BooleanDraft
  }
  let hasNumericOverride = false
  for (const [draftKey, sourceKey] of numericSourcePairs) {
    const raw = value[sourceKey]
    if (raw !== undefined) {
      draft[draftKey] = String(raw)
      hasNumericOverride = true
    }
  }
  advancedParametersOpen.value =
    value.preset === 'custom' || (value.preset === undefined && hasNumericOverride)
}

// applyPreset populates the draft with a built-in workload template or expands raw tuning
// when custom mode is chosen. Previous validation messages clear before applying the new
// template state.
const applyPreset = (preset: GroupAdvancedSchedulerPreset) => {
  errorMessage.value = ''
  if (preset === 'custom') {
    draft.preset = 'custom'
    advancedParametersOpen.value = true
    return
  }
  hydrate(presetTemplates[preset])
}

// clearPreviewTimer cancels any pending debounced draft-simulation timer before dialog
// closure, manual refresh, or component unmount. Repeated calls when no timer is active
// return without side effects.
const clearPreviewTimer = () => {
  if (previewDebounceTimer !== null) {
    clearTimeout(previewDebounceTimer)
    previewDebounceTimer = null
  }
}

// parseDraftOverrides converts the current reactive draft into a sparse override object and
// validates numeric range and finite-sum constraints. Empty custom drafts without parameter
// overrides omit the custom tag so saving preserves full inheritance.
const parseDraftOverrides = (): { valid: boolean; value: GroupAdvancedSchedulerOverrides } => {
  const value: GroupAdvancedSchedulerOverrides = {}
  if (draft.priorityMode !== 'inherit') {
    value.priority_mode = draft.priorityMode
  }
  if (draft.stickyWeighted !== 'inherit') {
    value.sticky_weighted_enabled = draft.stickyWeighted === 'true'
  }
  if (draft.subscriptionPriority !== 'inherit') {
    value.subscription_priority_enabled = draft.subscriptionPriority === 'true'
  }
  if (draft.stickyEscapeEnabled !== 'inherit') {
    value.sticky_escape_enabled = draft.stickyEscapeEnabled === 'true'
  }
  const sourceKeyByDraft = Object.fromEntries(numericSourcePairs) as Record<
    NumericKey,
    NumericOverrideKey
  >
  let weightSum = 0
  for (const field of numericFields) {
    const raw = String(draft[field.key] ?? '').trim()
    if (!raw) continue
    const parsed = Number(raw)
    const isAlpha = field.key === 'ewmaErrorRateAlpha' || field.key === 'ewmaTTFTAlpha'
    const isRate = field.key === 'stickyEscapeErrorRate'
    const valid = isAlpha
      ? Number.isFinite(parsed) && parsed > 0 && parsed <= 1
      : isRate
        ? Number.isFinite(parsed) && parsed >= 0 && parsed <= 1
        : Number.isFinite(parsed) &&
          parsed >= 0 &&
          (!field.integer || (Number.isInteger(parsed) && parsed > 0))
    if (!valid) {
      return { valid: false, value }
    }
    if (field.key.startsWith('weight')) {
      weightSum += parsed
      if (!Number.isFinite(weightSum)) {
        return { valid: false, value }
      }
    }
    value[sourceKeyByDraft[field.key]] = parsed
  }
  if (draft.preset !== 'inherit' && (draft.preset !== 'custom' || Object.keys(value).length > 0)) {
    value.preset = draft.preset
  }
  return { valid: true, value }
}

// loadGroupScorePreview simulates live candidate traffic shares using the current unsaved
// draft overrides and real-time runtime metrics. Hidden dialogs, unsaved groups, and
// temporarily invalid numeric inputs skip network requests cleanly.
//
// Each invocation advances previewGeneration before awaiting API responses, caches one
// active sample provider ID per group unless forceRefreshProvider is true, and ignores
// late completions once a newer simulation or dialog close supersedes that generation.
const loadGroupScorePreview = async (forceRefreshProvider = false) => {
  clearPreviewTimer()
  const targetGroupId = props.groupId
  if (!props.show || !targetGroupId || targetGroupId <= 0) {
    previewCandidates.value = []
    previewLoading.value = false
    return
  }
  const parsed = parseDraftOverrides()
  if (!parsed.valid) {
    return
  }
  const generation = ++previewGeneration
  previewLoading.value = true
  try {
    let sampleProviderId =
      !forceRefreshProvider && cachedSampleGroupId === targetGroupId ? cachedSampleProviderId : null
    if (!sampleProviderId) {
      const page = await adminAPI.providers.list(1, 1, {
        group: String(targetGroupId),
        status: 'active',
      })
      if (generation !== previewGeneration) return
      const sampleProvider = page.items?.[0]
      if (!sampleProvider) {
        cachedSampleGroupId = targetGroupId
        cachedSampleProviderId = null
        previewCandidates.value = []
        return
      }
      sampleProviderId = sampleProvider.id
      cachedSampleGroupId = targetGroupId
      cachedSampleProviderId = sampleProviderId
    }
    const diagnostic = await adminAPI.providers.previewAdvancedSchedulerScore(sampleProviderId, {
      group_id: targetGroupId,
      overrides: parsed.value,
    })
    if (generation !== previewGeneration) return
    previewCandidates.value = (diagnostic.detail?.candidate_pool.candidates ?? []).slice(0, 6)
  } catch {
    // Suppress preview query failures and clear stale rows so administrators can still save
    // scheduler overrides when diagnostics are unavailable.
    if (generation === previewGeneration) {
      previewCandidates.value = []
    }
  } finally {
    if (generation === previewGeneration) {
      previewLoading.value = false
    }
  }
}

// scheduleDraftPreview debounces live preview recalculation while the administrator types
// raw numeric weights or switches presets inside an open existing-group dialog. Hydration
// updates, hidden dialogs, and unsaved groups return immediately without scheduling timers.
const scheduleDraftPreview = () => {
  if (hydratingDraft || !props.show || !props.groupId || props.groupId <= 0) {
    return
  }
  clearPreviewTimer()
  previewDebounceTimer = setTimeout(() => {
    previewDebounceTimer = null
    void loadGroupScorePreview(false)
  }, 150)
}

// poolStateLabel translates a backend candidate pool partition key for badge display. Unknown
// or omitted partition identifiers fall back to the localized active pool label so legacy
// diagnostic payloads remain readable.
const poolStateLabel = (state?: string): string => {
  if (state === 'standby_deferred') {
    return t('admin.groups.advancedSchedulerOverrides.previewPoolStates.standby_deferred')
  }
  if (state === 'degraded_probation') {
    return t('admin.groups.advancedSchedulerOverrides.previewPoolStates.degraded_probation')
  }
  return t('admin.groups.advancedSchedulerOverrides.previewPoolStates.active')
}

// poolStateBadgeClass maps candidate pool states to semantic status badge classes. Active
// candidates render in emerald, standby tiers in amber, and degraded probation nodes in red
// across both light and dark themes.
const poolStateBadgeClass = (state?: string): string => {
  if (state === 'degraded_probation') {
    return 'bg-red-50 text-red-700 dark:bg-red-500/10 dark:text-red-400'
  }
  if (state === 'standby_deferred') {
    return 'bg-amber-50 text-amber-700 dark:bg-amber-500/10 dark:text-amber-300'
  }
  return 'bg-emerald-50 text-emerald-700 dark:bg-emerald-500/10 dark:text-emerald-400'
}

// formatProbability formats an optional 0..1 selection share as a percentage string. Missing,
// non-finite, or non-positive shares render as 0.0% for deferred and out-of-Top-K rows.
const formatProbability = (probability?: number): string => {
  if (probability === undefined || !Number.isFinite(probability) || probability <= 0) {
    return '0.0%'
  }
  return `${(probability * 100).toFixed(1)}%`
}

// probabilityWidth converts an optional 0..1 selection share into a bounded CSS width
// percentage. Positive shares clamp between 2% and 100% so small active probabilities remain
// visible in the bar, while non-positive shares collapse to 0%.
const probabilityWidth = (probability?: number): string => {
  if (probability === undefined || !Number.isFinite(probability) || probability <= 0) {
    return '0%'
  }
  return `${Math.min(100, Math.max(2, probability * 100)).toFixed(1)}%`
}

// Reopening or replacing visible settings hydrates the modal from its parent value and
// refreshes the live draft simulation when editing an existing group.
watch(
  () => [props.show, props.modelValue, props.groupId] as const,
  ([show], prev) => {
    if (!show) {
      clearPreviewTimer()
      previewGeneration++
      previewLoading.value = false
      previewCandidates.value = []
      errorMessage.value = ''
      return
    }
    const reopened = !prev || !prev[0]
    if (reopened || prev[1] !== props.modelValue) {
      hydratingDraft = true
      try {
        hydrate(props.modelValue)
      } finally {
        hydratingDraft = false
      }
    }
    if (reopened || prev[2] !== props.groupId) {
      previewCandidates.value = []
      errorMessage.value = ''
      void loadGroupScorePreview(true)
    }
  },
  { immediate: true, deep: true },
)

// Watch unsaved preset, switch, and weight edits synchronously so hydratingDraft suppresses
// initial hydration echoes while user edits debounce live traffic-split recalculations.
watch(
  draft,
  () => {
    scheduleDraftPreview()
  },
  { deep: true, flush: 'sync' },
)

onBeforeUnmount(() => {
  clearPreviewTimer()
  previewGeneration++
})

// handleSave validates the scheduler draft and emits a sparse override object. Inherited
// selectors and blank numbers are omitted, while explicit false and zero remain configured
// values where allowed. The first invalid numeric field sets a dialog error and stops save.
const handleSave = () => {
  errorMessage.value = ''
  const parsed = parseDraftOverrides()
  if (!parsed.valid) {
    advancedParametersOpen.value = true
    errorMessage.value = t('admin.groups.advancedSchedulerOverrides.invalidValue')
    return
  }
  emit('save', parsed.value)
}
</script>
