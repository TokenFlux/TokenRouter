<template>
  <section data-testid="advanced-scheduler-advanced">
    <button
      :id="`${id}-trigger`"
      type="button"
      class="flex w-full min-w-0 items-baseline gap-1.5 text-left"
      :aria-expanded="open"
      :aria-controls="`${id}-content`"
      @click="open = !open"
    >
      <Icon
        name="chevronRight"
        size="xs"
        class="shrink-0 self-center transition-transform duration-normal"
        :class="{ 'rotate-90': open }"
        :animate-on-hover="false"
      />
      <span class="shrink-0 text-sm font-semibold text-gray-900 dark:text-gray-100">
        {{ t(`${prefix}.advanced.title`) }}
      </span>
      <span class="truncate text-xs text-gray-500 dark:text-dark-400">
        {{ t(`${prefix}.advanced.summary`) }}
      </span>
    </button>
    <Collapse :id="`${id}-content`" :open="open" lazy :aria-labelledby="`${id}-trigger`">
      <div class="mt-3 space-y-5 pl-5">
        <div>
          <h6 class="text-xs font-semibold text-gray-900 dark:text-gray-100">
            {{ t(`${prefix}.scenario`) }}
          </h6>
          <p class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
            {{
              detail.context.baseline ? t(`${prefix}.baseline`) : t(`${prefix}.simulationActive`)
            }}
          </p>
          <div class="mt-3 grid gap-3 md:grid-cols-3">
            <label class="min-w-0">
              <span class="input-label">{{ t(`${prefix}.requestedModel`) }}</span>
              <input
                v-model.trim="scenario.requested_model"
                class="input"
                :placeholder="t(`${prefix}.requestedModelPlaceholder`)"
              />
            </label>
            <label class="min-w-0">
              <span class="input-label">{{ t(`${prefix}.sessionSticky`) }}</span>
              <Select
                v-model="scenario.sticky_provider_id"
                :options="candidateOptions"
                :placeholder="t(`${prefix}.notSpecified`)"
                clearable
              />
            </label>
            <label class="min-w-0">
              <span class="input-label">{{ t(`${prefix}.previousResponse`) }}</span>
              <Select
                v-model="scenario.previous_response_provider_id"
                :options="candidateOptions"
                :placeholder="t(`${prefix}.notSpecified`)"
                clearable
              />
            </label>
          </div>
          <div class="mt-3 flex flex-wrap items-center gap-2">
            <button
              type="button"
              class="btn btn-primary btn-sm"
              :disabled="loading"
              @click="submitPreview"
            >
              <Icon name="refresh" size="sm" :class="loading ? 'animate-spin' : ''" />
              {{ t(`${prefix}.recalculate`) }}
            </button>
            <button
              type="button"
              class="btn btn-secondary btn-sm"
              :disabled="loading"
              @click="submitRestore"
            >
              {{ t(`${prefix}.restoreBaseline`) }}
            </button>
          </div>
        </div>

        <div v-if="detail.score">
          <div class="flex items-center justify-between gap-3">
            <h6 class="text-xs font-semibold text-gray-900 dark:text-gray-100">
              {{ t(`${prefix}.formula`) }}
            </h6>
            <button
              type="button"
              class="btn-icon-sm flex shrink-0 rounded-control border border-gray-200 text-gray-500 transition-colors hover:bg-gray-100 hover:text-gray-900 dark:border-dark-600 dark:text-dark-300 dark:hover:bg-dark-700 dark:hover:text-white"
              :title="t(`${prefix}.copyFormula`)"
              :aria-label="t(`${prefix}.copyFormula`)"
              @click="copyFormula(detail.score.formula)"
            >
              <Icon name="copy" size="sm" />
            </button>
          </div>
          <div
            class="mt-2 overflow-x-auto rounded-control border border-gray-200 bg-gray-50 px-3 py-2.5 dark:border-dark-600 dark:bg-dark-800"
          >
            <code
              class="block min-w-max whitespace-pre font-mono text-xs leading-6 text-gray-800 dark:text-dark-200"
              >{{ detail.score.formula }}</code
            >
          </div>
        </div>

        <div class="space-y-5">
          <div>
            <h6 class="text-xs font-semibold text-gray-900 dark:text-gray-100">
              {{ t(`${prefix}.effectiveSettings`) }}
            </h6>
            <dl
              data-testid="advanced-scheduler-effective-settings"
              class="mt-2 grid grid-cols-1 gap-x-6 border-t border-gray-100 text-xs dark:border-dark-700 sm:grid-cols-2"
            >
              <div
                v-for="setting in orderedSettings"
                :key="setting.key"
                class="grid grid-cols-[minmax(0,1fr)_auto] gap-3 border-b border-gray-100 py-2 dark:border-dark-700"
              >
                <dt class="truncate text-gray-600 dark:text-dark-300">
                  {{ t(`${prefix}.settingNames.${setting.key}`) }}
                </dt>
                <dd class="flex items-baseline justify-end gap-2 whitespace-nowrap text-right">
                  <span class="font-mono text-gray-900 dark:text-gray-100">{{
                    setting.value
                  }}</span>
                  <span class="text-gray-400">{{
                    t(`${prefix}.settingSources.${setting.source}`)
                  }}</span>
                </dd>
              </div>
            </dl>
          </div>
          <div v-if="detail.policy_signals.length">
            <h6 class="text-xs font-semibold text-gray-900 dark:text-gray-100">
              {{ t(`${prefix}.policySignals`) }}
            </h6>
            <div class="mt-2 space-y-2">
              <div
                v-for="signal in detail.policy_signals"
                :key="signal.key"
                class="border-l-2 border-gray-200 pl-3 dark:border-dark-600"
              >
                <p class="text-xs font-medium text-gray-800 dark:text-dark-200">
                  {{ t(`${prefix}.policyNames.${signal.key}`) }}
                  <span class="font-normal text-gray-400">{{
                    t(`${prefix}.policyStates.${signal.state}`)
                  }}</span>
                </p>
                <p class="mt-1 text-xs leading-5 text-gray-500 dark:text-dark-400">
                  {{ signal.detail }}
                </p>
              </div>
            </div>
          </div>
        </div>

        <div>
          <h6 class="text-xs font-semibold text-gray-900 dark:text-gray-100">
            {{ t(`${prefix}.advanced.ranges`) }}
          </h6>
          <p class="mt-1 text-xs text-gray-500 dark:text-dark-400">{{ rangeText }}</p>
        </div>
      </div>
    </Collapse>
  </section>
</template>

<script setup lang="ts">
import { computed, reactive, ref, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import Collapse from '@/components/common/Collapse.vue'
import Select, { type SelectOption } from '@/components/common/Select.vue'
import { Icon } from '@/components/icons'
import { useClipboard } from '@/composables/useClipboard'
import type {
  AdvancedSchedulerScoreDiagnosticDetail,
  AdvancedSchedulerScorePreviewRequest,
} from '@/api/admin/providers.types'
import { formatScoreValue } from './scoreComparison'

/**
 * ScoreAdvancedPanel.vue holds the secondary scheduler diagnostics behind one collapsed
 * section: the request scenario simulation, the target's score formula, effective
 * settings with their sources, policy signals, and normalization ranges. The panel owns
 * the scenario inputs and emits complete requests; the dialog remounts it on group
 * changes and refreshes, which clears those inputs.
 */

/**
 * ScenarioRequest is the part of a preview request chosen in this panel. The dialog
 * adds the selected group before sending it.
 */
type ScenarioRequest = Omit<AdvancedSchedulerScorePreviewRequest, 'group_id' | 'overrides'>

/**
 * props supplies the detail whose secondary data is shown and the loading flag that
 * disables the scenario buttons while a request is in flight.
 */
const props = defineProps<{
  detail: AdvancedSchedulerScoreDiagnosticDetail // selected group's diagnostic detail
  loading: boolean // detail or preview request in flight
}>()

/**
 * emit requests a scenario preview or a return to baseline scoring.
 */
const emit = defineEmits<{
  /**
   * preview requests recalculation with the nonempty scenario inputs.
   */
  (event: 'preview', request: ScenarioRequest): void
  /**
   * restore requests a fresh baseline after the panel cleared its inputs.
   */
  (event: 'restore'): void
}>()

/**
 * Translation, clipboard, disclosure identifiers, and the closed-by-default open state.
 */
const { t } = useI18n()
const { copyToClipboard } = useClipboard()
const prefix = 'admin.providers.advancedSchedulerScore'
const id = useId()
const open = ref(false)

/**
 * scenario holds the optional model and affinity inputs. Empty text and null IDs mean
 * the input is omitted from the preview request.
 */
const scenario = reactive<{
  requested_model: string // optional scenario model identifier
  sticky_provider_id: number | null // optional session affinity provider
  previous_response_provider_id: number | null // optional continuation affinity provider
}>({
  requested_model: '',
  sticky_provider_id: null,
  previous_response_provider_id: null,
})

/**
 * Derived panel content: candidate choices for the affinity selectors, settings with
 * explicit overrides listed before process defaults, and the range summary text.
 */
const candidateOptions = computed<SelectOption[]>(() =>
  props.detail.candidate_pool.candidates.map((candidate) => ({
    value: candidate.id,
    label: `${candidate.name} #${candidate.id}`,
  })),
)
const orderedSettings = computed(() =>
  [...props.detail.effective_settings].sort(
    (left, right) =>
      Number(left.source === 'process_default') - Number(right.source === 'process_default'),
  ),
)
const rangeText = computed(() => {
  const ranges = props.detail.candidate_pool.normalization_ranges
  const parts = [
    `${t(`${prefix}.rangePriority`)}: ${ranges.priority_min}–${ranges.priority_max}`,
    `${t(`${prefix}.rangeQueue`)}: ${ranges.max_waiting_count}`,
  ]
  if (ranges.ttft_min_ms !== undefined && ranges.ttft_max_ms !== undefined) {
    parts.push(
      `${t(`${prefix}.rangeTTFT`)}: ${formatScoreValue(ranges.ttft_min_ms)}–${formatScoreValue(ranges.ttft_max_ms)} ms`,
    )
  }
  if (ranges.reset_min_seconds !== undefined && ranges.reset_max_seconds !== undefined) {
    parts.push(
      `${t(`${prefix}.rangeReset`)}: ${formatScoreValue(ranges.reset_min_seconds)}–${formatScoreValue(ranges.reset_max_seconds)} s`,
    )
  }
  return parts.join(' · ')
})

/**
 * submitPreview emits a preview request containing only the inputs the administrator
 * filled in, so omitted fields keep their baseline meaning on the server.
 */
function submitPreview() {
  const request: ScenarioRequest = {}
  if (scenario.requested_model) request.requested_model = scenario.requested_model
  if (scenario.sticky_provider_id) request.sticky_provider_id = scenario.sticky_provider_id
  if (scenario.previous_response_provider_id) {
    request.previous_response_provider_id = scenario.previous_response_provider_id
  }
  emit('preview', request)
}

/**
 * submitRestore clears every scenario input before asking the dialog for a fresh
 * baseline, so the form matches the baseline result that follows.
 */
function submitRestore() {
  scenario.requested_model = ''
  scenario.sticky_provider_id = null
  scenario.previous_response_provider_id = null
  emit('restore')
}

/**
 * copyFormula copies the displayed score formula with localized success feedback.
 */
function copyFormula(formula: string) {
  void copyToClipboard(formula, t(`${prefix}.formulaCopied`))
}
</script>
