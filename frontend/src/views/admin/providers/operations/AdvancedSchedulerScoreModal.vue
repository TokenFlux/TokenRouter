<template>
  <BaseDialog
    :show="show"
    :title="t('admin.providers.advancedSchedulerScore.title')"
    width="extra-wide"
    @close="handleClose"
  >
    <div class="min-h-[320px] space-y-5">
      <div v-if="loadingOverview && !response" class="space-y-4" aria-busy="true">
        <div class="h-14 animate-pulse rounded-control bg-gray-100 dark:bg-dark-700"></div>
        <div class="h-16 animate-pulse rounded-control bg-gray-100 dark:bg-dark-700"></div>
        <div class="h-56 animate-pulse rounded-control bg-gray-100 dark:bg-dark-700"></div>
      </div>

      <div
        v-else-if="errorMessage"
        class="flex min-h-[240px] flex-col items-center justify-center gap-3 text-center"
      >
        <Icon name="exclamationCircle" size="xl" class="text-red-500" />
        <p class="max-w-lg text-sm text-gray-600 dark:text-dark-300">{{ errorMessage }}</p>
        <button type="button" class="btn btn-secondary btn-sm" @click="refresh">
          <Icon
            name="refresh"
            size="sm"
            :class="loadingOverview || loadingDetail ? 'animate-spin' : ''"
          />
          {{ t('admin.providers.advancedSchedulerScore.retry') }}
        </button>
      </div>

      <template v-else-if="response">
        <header class="flex flex-wrap items-start justify-between gap-3">
          <div class="min-w-0 flex-1">
            <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
              <h4 class="truncate text-base font-semibold text-gray-900 dark:text-gray-100">
                {{ response.provider.name }}
              </h4>
              <span class="font-mono text-xs text-gray-500 dark:text-dark-400"
                >#{{ response.provider.id }}</span
              >
              <span class="text-xs text-gray-500 dark:text-dark-400"
                >{{ response.provider.platform }} / {{ response.provider.type }}</span
              >
              <span
                :class="
                  response.provider.status === 'active'
                    ? 'text-emerald-600 dark:text-emerald-400'
                    : 'text-amber-600 dark:text-amber-400'
                "
                class="text-xs font-medium"
              >
                {{ response.provider.status }}
              </span>
            </div>
            <p class="mt-1 text-xs text-gray-500 dark:text-dark-400">
              {{ t('admin.providers.advancedSchedulerScore.generatedAt') }}:
              {{ formatTimestamp(response.generated_at) }}
              <span class="mx-1">·</span>
              {{ t('admin.providers.advancedSchedulerScore.calculationVersion') }}:
              {{ response.calculation_version }}
            </p>
          </div>
          <div class="flex shrink-0 items-center gap-2">
            <div v-if="useGroupSelect" class="w-56">
              <Select
                :model-value="activeGroupID"
                :options="groupOptions"
                :aria-label="t('admin.providers.advancedSchedulerScore.groupSelect')"
                @update:model-value="handleGroupSelect"
              />
            </div>
            <button
              type="button"
              class="btn-icon-sm flex shrink-0 rounded-control border border-gray-200 text-gray-500 transition-colors hover:bg-gray-100 hover:text-gray-900 disabled:cursor-not-allowed disabled:opacity-50 dark:border-dark-600 dark:text-dark-300 dark:hover:bg-dark-700 dark:hover:text-white"
              :title="t('admin.providers.advancedSchedulerScore.refresh')"
              :aria-label="t('admin.providers.advancedSchedulerScore.refresh')"
              :disabled="loadingOverview || loadingDetail"
              @click="refresh"
            >
              <Icon
                name="refresh"
                size="sm"
                :class="loadingOverview || loadingDetail ? 'animate-spin' : ''"
              />
            </button>
          </div>
        </header>

        <div
          v-if="groups.length === 0"
          class="flex min-h-[220px] flex-col items-center justify-center gap-2 text-center"
        >
          <Icon name="calculator" size="xl" class="text-gray-400 dark:text-dark-500" />
          <p class="text-sm text-gray-600 dark:text-dark-300">
            {{ t('admin.providers.advancedSchedulerScore.empty') }}
          </p>
        </div>

        <template v-else>
          <div v-if="!useGroupSelect" class="-mx-1 overflow-x-auto px-1 pb-1">
            <div
              class="flex min-w-max gap-2"
              role="tablist"
              :aria-label="t('admin.providers.advancedSchedulerScore.groups')"
            >
              <button
                v-for="group in groups"
                :key="group.id"
                type="button"
                role="tab"
                :aria-selected="activeGroupID === group.id"
                :class="[
                  'flex min-h-10 items-center gap-2 rounded-control border px-3 text-left text-sm transition-colors',
                  activeGroupID === group.id
                    ? 'border-primary-500 bg-primary-50 text-primary-800 dark:border-primary-500/15 dark:bg-primary-500/8 dark:text-primary-500'
                    : 'border-gray-200 bg-white text-gray-700 hover:border-gray-300 dark:border-dark-600 dark:bg-dark-800 dark:text-dark-300 dark:hover:border-dark-500',
                ]"
                @click="selectGroup(group.id)"
              >
                <span class="max-w-48 truncate font-medium">{{ group.name }}</span>
                <span class="font-mono text-xs opacity-75">{{ groupScoreLabel(group) }}</span>
              </button>
            </div>
          </div>

          <div v-if="loadingDetail && !detail" class="space-y-4" aria-busy="true">
            <div class="h-16 animate-pulse rounded-control bg-gray-100 dark:bg-dark-700"></div>
            <div class="h-56 animate-pulse rounded-control bg-gray-100 dark:bg-dark-700"></div>
          </div>

          <div
            v-else-if="detail && verdict"
            :class="[
              'space-y-5 transition-opacity duration-normal',
              loadingDetail ? 'opacity-60' : '',
            ]"
            :aria-busy="loadingDetail"
          >
            <ScoreVerdict :verdict="verdict" :detail="detail" />
            <ScoreComparisonMatrix
              :key="`matrix-${activeGroupID}`"
              :detail="detail"
              :target-id="targetID"
              :peer-id="peerID"
              @select-peer="peerID = $event"
            />
            <ScoreGapBreakdown :detail="detail" :verdict="verdict" />
            <div class="space-y-4 border-t border-gray-200 pt-4 dark:border-dark-600">
              <ScoreExcludedList
                :key="`excluded-${detailKey}`"
                :pool="detail.candidate_pool"
                :target-id="targetID"
              />
              <ScoreAdvancedPanel
                :key="`advanced-${panelKey}`"
                :detail="detail"
                :loading="loadingDetail"
                @preview="preview"
                @restore="restoreBaseline"
              />
            </div>
          </div>
        </template>
      </template>
    </div>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Select, { type SelectOption } from '@/components/common/Select.vue'
import { Icon } from '@/components/icons'
import { adminAPI } from '@/api/admin'
import { formatDateTime } from '@/utils/format'
import type {
  AdvancedSchedulerScoreDiagnosticDetail,
  AdvancedSchedulerScoreDiagnosticGroupSummary,
  AdvancedSchedulerScoreDiagnosticResponse,
  AdvancedSchedulerScorePreviewRequest,
} from '@/api/admin/providers'
import type { Provider } from '@/api/admin/providers.types'
import ScoreAdvancedPanel from './advancedSchedulerScore/ScoreAdvancedPanel.vue'
import ScoreComparisonMatrix from './advancedSchedulerScore/ScoreComparisonMatrix.vue'
import ScoreExcludedList from './advancedSchedulerScore/ScoreExcludedList.vue'
import ScoreGapBreakdown from './advancedSchedulerScore/ScoreGapBreakdown.vue'
import ScoreVerdict from './advancedSchedulerScore/ScoreVerdict.vue'
import {
  buildVerdict,
  formatScoreValue,
  pickDefaultPeer,
} from './advancedSchedulerScore/scoreComparison'

/**
 * AdvancedSchedulerScoreModal.vue explains why a provider ranks where it does in each
 * advanced scheduler group it belongs to. It loads the provider's group overview, then
 * one group's detail, and arranges that detail around comparison: a verdict, a
 * candidate-by-factor matrix, and a gap breakdown against a peer the administrator can
 * change by clicking a matrix row.
 *
 * Baseline detail responses are cached per group for the dialog's lifetime, while
 * scenario previews replace the visible detail without entering the cache. Refresh
 * clears the cache and keeps the selected group when it is still available. The peer
 * resets to the default rule on group changes and whenever it leaves the ranked pool.
 */

/**
 * props identifies the visible provider; showing diagnostics loads its overview while
 * hiding clears cache, selected group, and peer.
 */
const props = defineProps<{
  show: boolean // parent-controlled diagnostic dialog visibility
  provider: Provider | null // selected provider or no selection
}>()

/**
 * emit requests that the provider page close diagnostics, leaving selection and dialog
 * visibility under the parent ownership.
 */
const emit = defineEmits<{
  /**
   * close requests that the parent hide the scheduler diagnostics dialog.
   */
  (event: 'close'): void
}>()

/**
 * GROUP_TAB_LIMIT is the largest group count shown as tabs; more groups use a select
 * so the header stays on one line.
 */
const GROUP_TAB_LIMIT = 4

/**
 * Response, loading, cache, and peer state belong to this dialog. panelKey remounts the
 * advanced panel to clear its scenario inputs after group changes and refreshes.
 */
const { t } = useI18n()
const response = ref<AdvancedSchedulerScoreDiagnosticResponse | null>(null)
const activeGroupID = ref<number | null>(null)
const loadingOverview = ref(false)
const loadingDetail = ref(false)
const errorMessage = ref('')
const peerID = ref<number | null>(null)
const panelKey = ref(0)
const detailCache = new Map<number, AdvancedSchedulerScoreDiagnosticResponse>()

/**
 * Derived view state: the visible detail, the diagnosed provider ID, group choices, the
 * verdict for the current peer, and a key that changes with every new detail response.
 */
const detail = computed<AdvancedSchedulerScoreDiagnosticDetail | undefined>(
  () => response.value?.detail,
)
const targetID = computed(() => props.provider?.id ?? response.value?.provider.id ?? 0)
const groups = computed(() => response.value?.groups ?? [])
const useGroupSelect = computed(() => groups.value.length > GROUP_TAB_LIMIT)
const groupOptions = computed<SelectOption[]>(() =>
  groups.value.map((group) => ({
    value: group.id,
    label: `${group.name} · ${groupScoreLabel(group)}`,
  })),
)
const verdict = computed(() =>
  detail.value ? buildVerdict(detail.value, targetID.value, peerID.value) : undefined,
)
const detailKey = computed(() => `${activeGroupID.value}-${response.value?.generated_at}`)

watch(
  () => [props.show, props.provider?.id] as const,
  ([visible]) => {
    if (visible) {
      void loadOverview()
    } else {
      resetState()
    }
  },
  { immediate: true },
)

// Each new detail keeps a peer that is still ranked, so scenario previews preserve the
// administrator's choice, and otherwise falls back to the default comparison rule.
watch(detail, (next) => {
  if (!next) return
  const candidates = next.candidate_pool.candidates
  const peerStillRanked = candidates.some(
    (candidate) => candidate.id === peerID.value && candidate.id !== targetID.value,
  )
  if (!peerStillRanked) {
    peerID.value = pickDefaultPeer(candidates, targetID.value)
  }
})

/**
 * resetState clears diagnostic data, group selection, peer, request feedback, and cached
 * details. It resets local display state when hidden but does not cancel an outstanding
 * API request.
 */
function resetState() {
  response.value = null
  activeGroupID.value = null
  loadingOverview.value = false
  loadingDetail.value = false
  errorMessage.value = ''
  peerID.value = null
  // Clear cached baselines so the next dialog lifecycle requests current data.
  detailCache.clear()
}

/**
 * loadOverview refreshes the provider group overview and clears cached details. It
 * retains a valid preferred group or selects the first returned group, then loads its
 * baseline diagnostic detail.
 */
async function loadOverview(preferredGroupID?: number | null) {
  if (!props.provider) return
  loadingOverview.value = true
  errorMessage.value = ''
  // Clear cached baselines before accepting a new overview so subsequent group loads
  // request current diagnostic data.
  detailCache.clear()
  try {
    const next = await adminAPI.providers.getAdvancedSchedulerScore(props.provider.id)
    response.value = next
    const targetGroupID =
      preferredGroupID && next.groups.some((group) => group.id === preferredGroupID)
        ? preferredGroupID
        : (next.groups[0]?.id ?? null)
    activeGroupID.value = targetGroupID
    if (targetGroupID) {
      await loadDetail(targetGroupID, false)
    }
  } catch (error: any) {
    errorMessage.value = error?.message || t('admin.providers.advancedSchedulerScore.loadFailed')
  } finally {
    loadingOverview.value = false
  }
}

/**
 * selectGroup selects a diagnostic group, clears the peer, scenario inputs, and prior
 * errors, then loads the group's baseline detail from cache when available. An already
 * selected group with detail needs no reload.
 */
async function selectGroup(groupID: number) {
  if (activeGroupID.value === groupID && detail.value) return
  activeGroupID.value = groupID
  peerID.value = null
  panelKey.value++
  errorMessage.value = ''
  await loadDetail(groupID, false)
}

/**
 * handleGroupSelect adapts the select control's value to selectGroup, ignoring cleared
 * or non-numeric values.
 */
function handleGroupSelect(value: unknown) {
  if (typeof value === 'number') void selectGroup(value)
}

/**
 * loadDetail loads one provider/group diagnostic response or uses its cached baseline
 * unless forced. Successful responses replace visible data and cache; failures report
 * an error while retaining prior response state.
 */
async function loadDetail(groupID: number, force: boolean) {
  if (!props.provider) return
  if (!force) {
    const cached = detailCache.get(groupID)
    if (cached) {
      response.value = cached
      return
    }
  }
  loadingDetail.value = true
  try {
    const next = await adminAPI.providers.getAdvancedSchedulerScore(props.provider.id, groupID)
    detailCache.set(groupID, next)
    response.value = next
  } catch (error: any) {
    errorMessage.value = error?.message || t('admin.providers.advancedSchedulerScore.loadFailed')
  } finally {
    loadingDetail.value = false
  }
}

/**
 * preview requests diagnostics for the active group with the panel's scenario inputs.
 * Its response replaces visible detail but is not stored in the baseline cache,
 * allowing a later baseline reload.
 */
async function preview(scenario: Omit<AdvancedSchedulerScorePreviewRequest, 'group_id'>) {
  if (!props.provider || !activeGroupID.value) return
  loadingDetail.value = true
  errorMessage.value = ''
  const payload: AdvancedSchedulerScorePreviewRequest = {
    ...scenario,
    group_id: activeGroupID.value,
  }
  try {
    response.value = await adminAPI.providers.previewAdvancedSchedulerScore(
      props.provider.id,
      payload,
    )
  } catch (error: any) {
    errorMessage.value = error?.message || t('admin.providers.advancedSchedulerScore.previewFailed')
  } finally {
    loadingDetail.value = false
  }
}

/**
 * restoreBaseline forces fresh baseline detail for the active group after the panel
 * cleared its inputs. With no active group it leaves the response unchanged.
 */
async function restoreBaseline() {
  if (!activeGroupID.value) return
  await loadDetail(activeGroupID.value, true)
}

/**
 * refresh clears the peer and scenario inputs, then reloads the overview with the
 * current group preference. Overview loading clears cached baselines and chooses
 * another group only if the previous one is unavailable.
 */
async function refresh() {
  const selected = activeGroupID.value
  peerID.value = null
  panelKey.value++
  await loadOverview(selected)
}

/**
 * handleClose requests parent-controlled dismissal of the scheduler diagnostics dialog.
 */
function handleClose() {
  emit('close')
}

/**
 * groupScoreLabel shows an eligible group's target score or the filtered label.
 */
function groupScoreLabel(group: AdvancedSchedulerScoreDiagnosticGroupSummary): string {
  return group.eligible
    ? formatScoreValue(group.final_score)
    : t('admin.providers.advancedSchedulerScore.filtered')
}

/**
 * formatTimestamp delegates a present diagnostic timestamp to the shared date formatter
 * and shows an em dash when it is missing.
 */
function formatTimestamp(value: string | undefined): string {
  if (!value) return '—'
  return formatDateTime(value)
}
</script>
