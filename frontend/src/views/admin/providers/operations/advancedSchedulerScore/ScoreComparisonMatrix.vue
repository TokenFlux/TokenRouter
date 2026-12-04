<template>
  <section data-testid="advanced-scheduler-matrix">
    <div class="flex flex-wrap items-end justify-between gap-2">
      <div class="min-w-0">
        <h5 class="text-sm font-semibold text-gray-900 dark:text-gray-100">
          {{ t(`${prefix}.title`) }}
        </h5>
        <p class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
          {{
            t(`${prefix}.summary`, {
              eligible: pool.eligible_candidates,
              excluded: pool.excluded_candidates,
              k: pool.top_k,
            })
          }}
        </p>
      </div>
      <button
        v-if="factorColumns.hiddenCount > 0 || showZeroWeight"
        type="button"
        class="text-xs text-gray-500 underline-offset-2 hover:text-gray-900 hover:underline dark:text-dark-400 dark:hover:text-gray-100"
        @click="showZeroWeight = !showZeroWeight"
      >
        {{
          showZeroWeight
            ? t(`${prefix}.hideZeroWeight`)
            : t(`${prefix}.showZeroWeight`, { count: factorColumns.hiddenCount })
        }}
      </button>
    </div>

    <p v-if="!hasFactors" class="mt-2 text-xs text-gray-500 dark:text-dark-400">
      {{ t(`${prefix}.noFactors`) }}
    </p>

    <div
      class="mt-3 max-h-[28rem] overflow-auto rounded-surface border border-gray-200 dark:border-dark-600"
    >
      <table class="w-full min-w-max border-collapse text-left text-xs">
        <thead
          class="sticky top-0 z-10 bg-gray-50 text-gray-500 dark:bg-dark-800 dark:text-dark-400"
        >
          <tr>
            <th scope="col" class="w-8 px-2 py-2 font-medium">{{ t(`${prefix}.rank`) }}</th>
            <th scope="col" class="sticky left-0 bg-gray-50 px-2 py-2 font-medium dark:bg-dark-800">
              {{ t(`${prefix}.provider`) }}
            </th>
            <th
              v-for="key in factorColumns.keys"
              :key="key"
              scope="col"
              :class="[
                'px-2 py-2 text-right font-medium',
                uniformKeys.has(key) ? 'opacity-50' : '',
              ]"
              :title="uniformKeys.has(key) ? t(`${prefix}.uniformColumn`) : undefined"
            >
              <span class="block whitespace-nowrap">{{ metricLabel(key) }}</span>
              <span class="block font-mono font-normal text-gray-400 dark:text-dark-500">
                ×{{ formatScoreValue(factorWeights.get(key)) }}
              </span>
            </th>
            <th v-if="hasFactors" scope="col" class="px-2 py-2 text-right font-medium">
              {{ t(`${prefix}.health`) }}
            </th>
            <th v-if="showStickyColumn" scope="col" class="px-2 py-2 text-right font-medium">
              {{ t(`${prefix}.sticky`) }}
            </th>
            <th scope="col" class="px-2 py-2 text-right font-medium">{{ t(`${prefix}.final`) }}</th>
            <th scope="col" class="px-2 py-2 text-right font-medium">
              {{ t(`${prefix}.probability`) }}
            </th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="row in visible.rows"
            :key="row.id"
            :data-testid="`advanced-scheduler-matrix-row-${row.id}`"
            :tabindex="row.id === targetId ? -1 : 0"
            :aria-current="row.id === peerId ? 'true' : undefined"
            :class="[
              'group border-t border-gray-100 align-middle dark:border-dark-700',
              rowSurfaceClass(row.id),
              row.id === targetId ? '' : 'cursor-pointer',
            ]"
            @click="selectPeer(row.id)"
            @keydown.enter.prevent="selectPeer(row.id)"
            @keydown.space.prevent="selectPeer(row.id)"
          >
            <td class="px-2 py-2 font-mono text-gray-500 dark:text-dark-400">{{ row.rank }}</td>
            <td :class="['sticky left-0 max-w-40 px-2 py-2 sm:max-w-64', stickyCellClass(row.id)]">
              <div class="flex min-w-0 items-center gap-1.5">
                <span
                  :class="[
                    'truncate',
                    row.in_top_k
                      ? 'text-gray-900 dark:text-gray-100'
                      : 'text-gray-500 dark:text-dark-400',
                    row.id === targetId ? 'font-semibold' : '',
                  ]"
                  :title="row.name"
                >
                  {{ row.name }}
                </span>
                <span class="shrink-0 font-mono text-gray-400 dark:text-dark-500"
                  >#{{ row.id }}</span
                >
                <span
                  v-if="row.id === targetId"
                  class="shrink-0 rounded-compact border border-primary-500 px-1 text-primary-800 dark:border-primary-500/15 dark:text-primary-500"
                >
                  {{ t(`${prefix}.target`) }}
                </span>
                <span
                  v-else-if="row.id === peerId"
                  class="shrink-0 rounded-compact border border-gray-300 px-1 text-gray-700 dark:border-dark-500 dark:text-dark-200"
                >
                  {{ t(`${prefix}.peer`) }}
                </span>
                <span
                  v-if="poolStateLabel(row.pool_state)"
                  class="shrink-0 rounded-compact bg-amber-50 px-1 text-amber-700 dark:bg-amber-500/10 dark:text-amber-300"
                >
                  {{ poolStateLabel(row.pool_state) }}
                </span>
              </div>
            </td>
            <td
              v-for="key in factorColumns.keys"
              :key="key"
              :class="['px-2 py-2 text-right', uniformKeys.has(key) ? 'opacity-50' : '']"
              :title="cellTitle(row, key)"
            >
              <template v-if="factorOf(row, key)">
                <span
                  :class="[
                    'font-mono',
                    factorOf(row, key)?.neutral
                      ? 'text-gray-400 dark:text-dark-400'
                      : 'text-gray-900 dark:text-gray-100',
                  ]"
                >
                  {{ formatScoreValue(factorOf(row, key)?.weighted_contribution) }}
                </span>
                <span
                  class="ml-auto mt-1 block h-1 w-14 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700"
                  aria-hidden="true"
                >
                  <span
                    :class="[
                      'block h-full rounded-full',
                      factorOf(row, key)?.neutral
                        ? 'bg-gray-300 dark:bg-dark-500'
                        : 'bg-primary-500',
                    ]"
                    :style="{ width: barWidth(factorOf(row, key)?.normalized_value) }"
                  ></span>
                </span>
              </template>
              <span v-else class="text-gray-400">—</span>
            </td>
            <td v-if="hasFactors" class="px-2 py-2 text-right font-mono">
              <span
                :class="
                  (row.health_multiplier ?? 1) < 1 - SCORE_EPSILON
                    ? 'text-red-600 dark:text-red-400'
                    : 'text-gray-500 dark:text-dark-400'
                "
              >
                {{ formatScoreValue(row.health_multiplier) }}
              </span>
            </td>
            <td
              v-if="showStickyColumn"
              class="px-2 py-2 text-right font-mono text-gray-900 dark:text-gray-100"
            >
              {{ formatScoreValue(row.sticky_bonus) }}
            </td>
            <td
              class="px-2 py-2 text-right font-mono font-semibold text-gray-900 dark:text-gray-100"
            >
              {{ formatScoreValue(row.final_score) }}
            </td>
            <td class="px-2 py-2 text-right font-mono text-gray-700 dark:text-dark-200">
              {{
                row.selection_probability === undefined
                  ? '—'
                  : formatProbability(row.selection_probability)
              }}
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <div class="mt-2 flex flex-wrap items-center justify-between gap-2 text-xs">
      <p v-if="hasFactors" class="text-gray-500 dark:text-dark-400">{{ t(`${prefix}.hint`) }}</p>
      <button
        v-if="visible.hiddenCount > 0 || showAllRows"
        type="button"
        class="text-gray-500 underline-offset-2 hover:text-gray-900 hover:underline dark:text-dark-400 dark:hover:text-gray-100"
        @click="showAllRows = !showAllRows"
      >
        {{
          showAllRows
            ? t(`${prefix}.showFewerRows`)
            : t(`${prefix}.showAllRows`, { count: pool.candidates.length })
        }}
      </button>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type {
  AdvancedSchedulerScoreDiagnosticCandidate,
  AdvancedSchedulerScoreDiagnosticCandidateFactor,
  AdvancedSchedulerScoreDiagnosticDetail,
} from '@/api/admin/providers.types'
import {
  SCORE_EPSILON,
  formatProbability,
  formatScoreValue,
  hasFactorBreakdown,
  uniformFactorKeys,
  visibleFactorKeys,
  visibleRows,
} from './scoreComparison'

/**
 * ScoreComparisonMatrix.vue renders the candidate-by-factor table of the scheduler
 * diagnostic dialog. Each cell shows a factor's weighted contribution with a bar for its
 * normalized value, so an administrator can scan a column to see which providers lose
 * points on that factor. Rows are clickable and choose the comparison peer; the target
 * row stays highlighted and cannot be chosen as its own peer.
 */

/**
 * props supplies the selected group's detail and the target and peer identifiers that
 * decide row highlighting.
 */
const props = defineProps<{
  detail: AdvancedSchedulerScoreDiagnosticDetail // selected group's diagnostic detail
  targetId: number // diagnosed provider identifier
  peerId: number | null // comparison provider identifier, or null without a peer
}>()

/**
 * emit reports a row chosen as the new comparison peer.
 */
const emit = defineEmits<{
  /**
   * selectPeer requests that the dialog compare the target with providerId.
   */
  (event: 'selectPeer', providerId: number): void
}>()

/**
 * Translation helpers, the matrix message prefix, and local toggles for collapsed rows
 * and zero-weight columns. Both toggles reset when the dialog remounts the matrix.
 */
const { t } = useI18n()
const prefix = 'admin.providers.advancedSchedulerScore.matrix'
const showAllRows = ref(false)
const showZeroWeight = ref(false)

/**
 * Derived table structure: pool and factor availability, visible columns and rows,
 * columns that cannot change the ranking, per-key weights for the column headers, and
 * per-row factor lookups.
 */
const pool = computed(() => props.detail.candidate_pool)
const hasFactors = computed(() => pool.value.candidates.some(hasFactorBreakdown))
const factorColumns = computed(() => visibleFactorKeys(pool.value.candidates, showZeroWeight.value))
const uniformKeys = computed(() => {
  // Dimming only steers attention when some column still differs; a pool where every
  // visible column is uniform stays at full contrast and the verdict reports the tie.
  const uniform = uniformFactorKeys(pool.value.candidates)
  const visibleKeys = factorColumns.value.keys
  return visibleKeys.every((key) => uniform.has(key)) ? new Set<string>() : uniform
})
const visible = computed(() =>
  visibleRows(pool.value.candidates, props.targetId, props.peerId, showAllRows.value),
)
const showStickyColumn = computed(() =>
  pool.value.candidates.some((candidate) => (candidate.sticky_bonus ?? 0) > SCORE_EPSILON),
)
const factorWeights = computed(() => {
  const sample = pool.value.candidates.find(hasFactorBreakdown)
  return new Map((sample?.factors ?? []).map((factor) => [factor.key, factor.weight]))
})
const factorsByRow = computed(() => {
  const lookup = new Map<number, Map<string, AdvancedSchedulerScoreDiagnosticCandidateFactor>>()
  for (const candidate of pool.value.candidates) {
    lookup.set(
      candidate.id,
      new Map((candidate.factors ?? []).map((factor) => [factor.key, factor])),
    )
  }
  return lookup
})

/**
 * selectPeer forwards a row choice unless it is the target, which cannot be compared
 * with itself.
 */
function selectPeer(providerId: number) {
  if (providerId === props.targetId) return
  emit('selectPeer', providerId)
}

/**
 * factorOf returns one row's factor entry, or undefined for older responses.
 */
function factorOf(
  row: AdvancedSchedulerScoreDiagnosticCandidate,
  key: string,
): AdvancedSchedulerScoreDiagnosticCandidateFactor | undefined {
  return factorsByRow.value.get(row.id)?.get(key)
}

/**
 * cellTitle builds the hover text showing the raw observation and how it becomes the
 * contribution, marking neutral substitutes explicitly.
 */
function cellTitle(row: AdvancedSchedulerScoreDiagnosticCandidate, key: string): string {
  const factor = factorOf(row, key)
  if (!factor) return ''
  const raw = factor.neutral
    ? `${factor.raw_value} (${t(`${prefix}.neutralCell`)})`
    : factor.raw_value
  return t(`${prefix}.cellTitle`, {
    label: metricLabel(key),
    raw,
    normalized: formatScoreValue(factor.normalized_value),
    weight: formatScoreValue(factor.weight),
    contribution: formatScoreValue(factor.weighted_contribution),
  })
}

/**
 * barWidth converts a normalized factor into a CSS width, clamping to the 0..1 range
 * the scorer guarantees so malformed values cannot overflow the track.
 */
function barWidth(normalized: number | undefined): string {
  const value = Math.min(Math.max(normalized ?? 0, 0), 1)
  return `${(value * 100).toFixed(1)}%`
}

/**
 * rowSurfaceClass highlights the target with the selected-item brand surface and the
 * peer with a neutral surface; other rows only react to hover.
 */
function rowSurfaceClass(providerId: number): string {
  if (providerId === props.targetId) return 'bg-primary-50 dark:bg-primary-500/8'
  if (providerId === props.peerId) return 'bg-gray-50 dark:bg-dark-800'
  return 'hover:bg-gray-50 dark:hover:bg-dark-800'
}

/**
 * stickyCellClass gives the pinned provider cell an opaque background matching its row.
 * The dark target tint is translucent, so it is layered over the dialog color to keep
 * horizontally scrolled cells from showing through.
 */
function stickyCellClass(providerId: number): string {
  if (providerId === props.targetId) {
    return 'bg-primary-50 dark:bg-dark-900 dark:bg-gradient-to-r dark:from-primary-500/8 dark:to-primary-500/8'
  }
  if (providerId === props.peerId) return 'bg-gray-50 dark:bg-dark-800'
  return 'bg-white group-hover:bg-gray-50 dark:bg-dark-900 dark:group-hover:bg-dark-800'
}

/**
 * poolStateLabel returns a short tag for deferred or isolated rows and an empty string
 * for active rows.
 */
function poolStateLabel(state: string | undefined): string {
  if (state === 'standby_deferred' || state === 'degraded_probation') {
    return t(`${prefix}.poolStates.${state}`)
  }
  return ''
}

/**
 * metricLabel translates a scoring factor key for column headers and hover text.
 */
function metricLabel(key: string): string {
  return t(`admin.providers.advancedSchedulerScore.metricNames.${key}`)
}
</script>
