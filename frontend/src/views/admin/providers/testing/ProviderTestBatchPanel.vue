<template>
  <div class="flex min-h-0 flex-1 flex-col gap-4" data-testid="provider-batch-test">
    <ProviderTestResultView
      v-if="batch.detailRow"
      :run="batch.detailRow.run"
      :decision="decision"
      :decision-input="decisionInput"
    >
      <template #leading>
        <button
          type="button"
          class="btn-icon-sm text-gray-500 hover:bg-surface-hover hover:text-gray-700 dark:text-dark-400 dark:hover:text-dark-100"
          :title="t('admin.providers.testDialog.batch.back')"
          :aria-label="t('admin.providers.testDialog.batch.back')"
          @click="batch.showDetail(null)"
        >
          <Icon name="arrowLeft" size="sm" />
        </button>
        <ModelIcon :model="batch.detailRow.model" size="16px" />
        <span
          class="truncate text-sm font-medium text-gray-900 dark:text-dark-50"
          :title="batch.detailRow.model"
        >
          {{ batch.detailRow.model }}
        </span>
      </template>
    </ProviderTestResultView>

    <template v-else>
      <div class="flex shrink-0 flex-wrap items-center gap-2">
        <div class="input-icon-wrap min-w-0 flex-1">
          <div class="input-icon">
            <Icon name="search" size="sm" class="text-gray-400" />
          </div>
          <input
            v-model="query"
            type="text"
            class="input input-search input-has-icon"
            :placeholder="t('admin.providers.testDialog.batch.search')"
            :aria-label="t('admin.providers.testDialog.batch.search')"
            data-testid="provider-batch-search"
            @keydown.enter.prevent="addQueryModel"
          />
        </div>
        <button
          v-if="canAdd"
          type="button"
          class="btn btn-secondary"
          :disabled="batch.running || batch.selected.size >= MAX_BATCH_MODELS"
          @click="addQueryModel"
        >
          <Icon name="plus" size="sm" />
          {{ t('admin.providers.testDialog.batch.add') }}
        </button>
        <span
          class="text-xs text-gray-500 dark:text-dark-400"
          :title="t('admin.providers.testDialog.batch.limit', { limit: MAX_BATCH_MODELS })"
        >
          {{
            t('admin.providers.testDialog.batch.selected', {
              count: batch.selected.size,
              total: batch.models.length,
            })
          }}
        </span>
        <button
          type="button"
          class="btn btn-ghost btn-sm"
          :disabled="batch.running || batch.selected.size === 0"
          @click="batch.clearSelection()"
        >
          {{ t('admin.providers.testDialog.batch.clear') }}
        </button>
      </div>

      <div v-if="batch.entries.length > 0" class="shrink-0 space-y-2" aria-live="polite">
        <div class="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
          <span class="text-gray-700 dark:text-dark-200">{{ progressLabel }}</span>
          <span class="text-green-600 dark:text-green-400">
            {{ t('admin.providers.testDialog.batch.successCount', { count: batch.successCount }) }}
          </span>
          <span class="text-red-600 dark:text-red-400">
            {{
              t('admin.providers.testDialog.batch.failedCount', {
                count: batch.failedModels.length,
              })
            }}
          </span>
          <span v-if="batch.stoppedCount > 0" class="text-gray-500 dark:text-dark-400">
            {{ t('admin.providers.testDialog.batch.stoppedCount', { count: batch.stoppedCount }) }}
          </span>
        </div>
        <div
          class="h-1 overflow-hidden rounded-full bg-surface-strong"
          role="progressbar"
          :aria-valuenow="Math.round(batch.progress)"
          aria-valuemin="0"
          aria-valuemax="100"
          :aria-label="t('admin.providers.testDialog.batch.progressLabel')"
        >
          <div
            class="h-full rounded-full bg-primary-500 transition-all duration-normal"
            :style="{ width: `${batch.progress}%` }"
          ></div>
        </div>
      </div>

      <div
        class="flex min-h-64 flex-1 flex-col overflow-hidden rounded-surface border border-gray-200 dark:border-dark-600"
      >
        <div
          v-if="visibleModels.length > 0"
          class="min-h-0 flex-1 overflow-auto overscroll-contain"
        >
          <table
            class="w-full text-left"
            :aria-label="t('admin.providers.testDialog.batch.models')"
          >
            <thead class="sticky top-0 z-[1] bg-surface">
              <!-- check-ui-allow: Sticky column header inside the batch dialog. -->
              <tr
                class="border-b border-black/6 text-xs font-medium tracking-wider text-gray-500 dark:border-dark-700 dark:text-dark-400"
              >
                <th class="w-11 min-w-11 px-3 py-2 text-center">
                  <input
                    type="checkbox"
                    class="h-4 w-4"
                    :checked="allVisibleSelected"
                    :indeterminate="!allVisibleSelected && anyVisibleSelected"
                    :disabled="batch.running"
                    :aria-label="t('admin.providers.testDialog.batch.selectAll')"
                    @change="
                      batch.setMany(visibleModels, ($event.target as HTMLInputElement).checked)
                    "
                  />
                </th>
                <th class="px-4 py-2">{{ t('admin.providers.testDialog.model') }}</th>
                <th class="px-4 py-2">{{ t('admin.providers.testDialog.batch.status') }}</th>
                <th v-if="!decision" class="px-4 py-2">
                  {{ t('admin.providers.testDialog.metricFirstToken') }}
                </th>
                <th class="px-4 py-2">{{ t('admin.providers.testDialog.metricTotal') }}</th>
                <th class="w-20 px-4 py-2"></th>
              </tr>
            </thead>
            <tbody class="divide-y divide-black/6 bg-surface dark:divide-dark-700">
              <tr
                v-for="model in visibleModels"
                :key="model"
                class="hover:bg-surface-hover"
                :data-testid="`provider-batch-row-${model}`"
              >
                <td class="w-11 min-w-11 px-3 py-3 text-center">
                  <input
                    type="checkbox"
                    class="h-4 w-4"
                    :checked="batch.selected.has(model)"
                    :disabled="
                      batch.running ||
                      (!batch.selected.has(model) && batch.selected.size >= MAX_BATCH_MODELS)
                    "
                    :aria-label="t('admin.providers.testDialog.batch.selectModel', { model })"
                    @change="batch.toggle(model, ($event.target as HTMLInputElement).checked)"
                  />
                </td>
                <td class="max-w-64 px-4 py-3">
                  <div class="flex min-w-0 items-center gap-2">
                    <ModelIcon :model="model" size="16px" />
                    <span class="truncate text-sm text-gray-900 dark:text-dark-50" :title="model">{{
                      model
                    }}</span>
                  </div>
                </td>
                <td class="px-4 py-3">
                  <span
                    :class="[
                      'inline-flex items-center gap-1.5 rounded-full px-2 py-0.5 text-xs font-medium',
                      stateToneClass(rowOf(model)?.state),
                    ]"
                  >
                    <span
                      :class="[
                        'h-1.5 w-1.5 rounded-full bg-current',
                        { 'animate-pulse': rowOf(model)?.state === 'running' },
                      ]"
                    ></span>
                    {{
                      t(`admin.providers.testDialog.batch.state.${rowOf(model)?.state ?? 'ready'}`)
                    }}
                  </span>
                </td>
                <td
                  v-if="!decision"
                  class="px-4 py-3 font-mono text-xs tabular-nums text-gray-700 dark:text-dark-200"
                >
                  {{ formatSeconds(rowOf(model)?.run.firstTokenMs) }}
                </td>
                <td
                  class="px-4 py-3 font-mono text-xs tabular-nums text-gray-700 dark:text-dark-200"
                >
                  {{ formatSeconds(rowOf(model)?.run.totalMs) }}
                </td>
                <td class="px-4 py-3 text-right">
                  <button
                    type="button"
                    class="btn btn-ghost btn-sm"
                    :disabled="!hasDetail(model)"
                    :aria-label="t('admin.providers.testDialog.batch.detailsNamed', { model })"
                    @click="batch.showDetail(model)"
                  >
                    {{ t('admin.providers.testDialog.batch.details') }}
                  </button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <EmptyState
          v-else
          class="flex-1"
          icon-name="search"
          :title="t('admin.providers.testDialog.batch.emptyTitle')"
          :description="t('admin.providers.testDialog.batch.emptyDescription')"
        />
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import type { UnwrapNestedRefs } from 'vue'
import { useI18n } from 'vue-i18n'
import EmptyState from '@/components/common/EmptyState.vue'
import ModelIcon from '@/components/common/ModelIcon.vue'
import Icon from '@/components/icons/Icon.vue'
import ProviderTestResultView from './ProviderTestResultView.vue'
import {
  MAX_BATCH_MODELS,
  type ProviderBatchRowState,
  type ProviderBatchTest,
} from './useProviderBatchTest'

/**
 * ProviderTestBatchPanel.vue displays selectable model rows, batch progress, and an individual
 * test result. Its parent supplies the shared scheduler state; this panel updates selection and
 * custom models through that scheduler while keeping search text local to the panel.
 */

/**
 * props provides the parent-owned scheduler and result kind used by selection controls,
 * progress indicators, and the detail view.
 */
const props = defineProps<{
  /**
   * The parent supplies shared unwrapped scheduler state; panel actions mutate it through the
   * scheduler operations.
   */
  batch: UnwrapNestedRefs<ProviderBatchTest>
  decision?: boolean // render SystemOne result details
  /** Current draft identity can differ from an older batch row's submitted image and question snapshot. */
  decisionInput?: string | null
}>()

/**
 * The translator labels batch states, while query filters model identifiers locally without
 * changing the scheduler catalog or selection.
 */
const { t } = useI18n()
const query = ref('')

/**
 * Visible-selection summaries consider the filtered catalog and preserve selected models
 * outside the current search when toggling visible rows.
 */
const visibleModels = computed(() => {
  const keyword = query.value.trim().toLowerCase()
  return props.batch.models.filter((model) => model.toLowerCase().includes(keyword))
})
const allVisibleSelected = computed(
  () =>
    visibleModels.value.length > 0 &&
    visibleModels.value.every((model) => props.batch.selected.has(model)),
)
const anyVisibleSelected = computed(() =>
  visibleModels.value.some((model) => props.batch.selected.has(model)),
)

/**
 * canAdd accepts a nonempty model identifier of at most 256 characters that is absent from the
 * current combined catalog.
 */
const canAdd = computed(() => {
  const model = query.value.trim()
  // Match the custom-model input length limit used by the panel.
  return model !== '' && model.length <= 256 && !props.batch.models.includes(model)
})

/**
 * progressLabel gives graceful stopping precedence over running progress, then reports the
 * settled batch using its completed result count.
 */
const progressLabel = computed(() => {
  const params = { done: props.batch.doneCount, total: props.batch.entries.length }
  if (props.batch.stopping) return t('admin.providers.testDialog.batch.stopping')
  if (props.batch.running) return t('admin.providers.testDialog.batch.progress', params)
  return t('admin.providers.testDialog.batch.finished', params)
})

/**
 * rowOf reads the retained scheduler result for one displayed model identifier.
 */
const rowOf = (model: string) => props.batch.rows[model]

/**
 * hasDetail reports whether a model has active or terminal output to inspect. Queued, stopped,
 * and unstarted rows do not open the detail view through this predicate.
 */
const hasDetail = (model: string) => {
  const state = rowOf(model)?.state
  return state === 'running' || state === 'success' || state === 'failed'
}

/**
 * formatSeconds renders milliseconds as seconds with two decimal places. Missing values show an
 * em dash, while a measured zero remains a numeric duration for the result table.
 */
const formatSeconds = (value: number | null | undefined) =>
  // Convert browser milliseconds while retaining an unknown measurement placeholder.
  value == null ? '—' : `${(value / 1000).toFixed(2)} s`

/**
 * stateToneClass selects row-state presentation colors for the batch result table. Missing and
 * stopped states share the neutral treatment, while running, success, failed, and queued states
 * receive distinct colors.
 */
const stateToneClass = (state: ProviderBatchRowState | undefined) => {
  switch (state) {
    case 'running':
      return 'bg-primary-500/10 text-primary-600 dark:text-primary-400'
    case 'success':
      return 'bg-green-500/10 text-green-600 dark:text-green-400'
    case 'failed':
      return 'bg-red-500/10 text-red-600 dark:text-red-400'
    case 'queued':
      return 'bg-amber-500/10 text-amber-600 dark:text-amber-400'
    default:
      return 'bg-surface-badge text-gray-600 dark:text-dark-300'
  }
}

/**
 * addQueryModel adds the trimmed search text through the scheduler when valid and idle. The
 * scheduler applies its selection limit separately, so adding a catalog entry need not select
 * it.
 */
function addQueryModel() {
  if (!canAdd.value || props.batch.running) return
  props.batch.addModel(query.value.trim())
}
</script>
