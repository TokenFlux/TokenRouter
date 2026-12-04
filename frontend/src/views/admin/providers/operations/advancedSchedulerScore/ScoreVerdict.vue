<template>
  <section
    data-testid="advanced-scheduler-verdict"
    :class="[
      'rounded-surface border px-4 py-3',
      warning
        ? 'border-amber-200 bg-amber-50 dark:border-amber-500/30 dark:bg-amber-500/10'
        : 'border-gray-200 dark:border-dark-600',
    ]"
  >
    <div
      class="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-gray-500 dark:text-dark-400"
    >
      <span v-if="verdict.rank !== undefined" class="font-medium text-gray-900 dark:text-gray-100">
        {{ t(`${prefix}.rank`, { rank: verdict.rank, total: verdict.poolSize }) }}
      </span>
      <span v-if="verdict.rank !== undefined && verdict.topK > 0">
        {{
          t(target?.in_top_k ? `${prefix}.inTopK` : `${prefix}.outsideTopK`, { k: verdict.topK })
        }}
      </span>
      <span v-if="target">
        {{ t(`${prefix}.finalScore`, { value: formatScoreValue(target.final_score) }) }}
      </span>
      <span v-if="verdict.probability !== undefined">
        {{ t(`${prefix}.probability`, { value: formatProbability(verdict.probability) })
        }}<template v-if="showAverage">{{
          t(`${prefix}.averageProbability`, {
            value: formatProbability(verdict.averageProbability ?? 0),
          })
        }}</template>
      </span>
      <span
        v-if="simulated"
        class="rounded-compact bg-gray-100 px-1.5 py-0.5 text-gray-700 dark:bg-dark-700 dark:text-dark-200"
      >
        {{ t(`${prefix}.simulated`) }}
      </span>
    </div>
    <p
      v-if="sentence"
      :class="[
        'mt-1.5 text-sm leading-6',
        warning ? 'text-amber-900 dark:text-amber-200' : 'text-gray-900 dark:text-gray-100',
      ]"
    >
      {{ sentence }}
    </p>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { AdvancedSchedulerScoreDiagnosticDetail } from '@/api/admin/providers.types'
import {
  formatProbability,
  formatScoreValue,
  formatSignedScore,
  type ScoreGapItem,
  type ScoreVerdict,
} from './scoreComparison'

/**
 * ScoreVerdict.vue renders the verdict strip at the top of the scheduler diagnostic
 * dialog. It states the target's rank, Top-K membership, score, and selection
 * probability, then one sentence that names the situation or the largest score gaps
 * against the comparison peer. Situations that make the score irrelevant use the
 * amber warning surface so they are not read as ordinary ranking results.
 */

/**
 * props supplies the computed verdict, which carries the resolved target and peer
 * rows, and the detail it was derived from for reasons and scenario state.
 */
const props = defineProps<{
  verdict: ScoreVerdict // verdict derived by buildVerdict
  detail: AdvancedSchedulerScoreDiagnosticDetail // selected group's diagnostic detail
}>()

/**
 * Translation helpers and the verdict message prefix shared by every label.
 */
const { t } = useI18n()
const prefix = 'admin.providers.advancedSchedulerScore.verdict'

/**
 * Target and peer rows come from the verdict; the warning flag marks verdicts where
 * the score does not decide selection.
 */
const target = computed(() => props.verdict.target)
const peer = computed(() => props.verdict.peer)
const warning = computed(() =>
  ['ineligible', 'standby_deferred', 'degraded_probation', 'sticky_forced'].includes(
    props.verdict.kind,
  ),
)
const simulated = computed(() => !props.detail.context.baseline)
const showAverage = computed(
  () => props.verdict.kind === 'in_top_k' && props.verdict.averageProbability !== undefined,
)

/**
 * sentence chooses the explanatory sentence. Fixed situations use their own message;
 * ranked situations compare against the peer, using the cutoff wording when the target
 * sits outside Top-K. Ties need only final scores, while gap wording needs a breakdown
 * and is omitted without one.
 */
const sentence = computed(() => {
  const verdict = props.verdict
  switch (verdict.kind) {
    case 'ineligible':
      return t(`${prefix}.ineligible`, { reasons: ineligibleReasons() })
    case 'standby_deferred':
      return t(`${prefix}.standbyDeferred`)
    case 'degraded_probation':
      return t(`${prefix}.degradedProbation`)
    case 'sticky_forced':
      return t(`${prefix}.stickyForced`)
    case 'only_candidate':
      return t(`${prefix}.onlyCandidate`)
  }
  if (!peer.value) return ''
  const names = { rank: peer.value.rank, name: peer.value.name }
  if (verdict.tied) return t(`${prefix}.tied`, names)
  if (!verdict.gap) return ''
  const params = {
    ...names,
    k: verdict.topK,
    gap: formatScoreValue(Math.abs(verdict.gap.total)),
    items: joinItems(verdict.leadingItems),
  }
  if (verdict.gap.total > 0) return t(`${prefix}.leading`, params)
  return t(
    verdict.kind === 'outside_top_k' ? `${prefix}.belowCutoff` : `${prefix}.trailing`,
    params,
  )
})

/**
 * ineligibleReasons joins translated hard-filter reasons in server order, falling back
 * to the generic absence message when the server returned none.
 */
function ineligibleReasons(): string {
  const reasons = props.detail.hard_filter_reasons ?? []
  if (reasons.length === 0) return t(`${prefix}.noReason`)
  return reasons
    .map((reason) => t(`admin.providers.advancedSchedulerScore.filterReasons.${reason}`))
    .join(t(`${prefix}.itemSeparator`))
}

/**
 * joinItems formats gap terms as "label (delta)" and joins them with the locale's
 * list separator.
 */
function joinItems(items: ScoreGapItem[]): string {
  return items
    .map((item) =>
      t(`${prefix}.item`, { label: gapItemLabel(item), delta: formatSignedScore(item.delta) }),
    )
    .join(t(`${prefix}.itemSeparator`))
}

/**
 * gapItemLabel translates a gap term: factor terms use metric names, while health and
 * sticky terms reuse the matrix column labels.
 */
function gapItemLabel(item: ScoreGapItem): string {
  if (item.kind === 'factor')
    return t(`admin.providers.advancedSchedulerScore.metricNames.${item.key}`)
  return t(`admin.providers.advancedSchedulerScore.matrix.${item.kind}`)
}
</script>
