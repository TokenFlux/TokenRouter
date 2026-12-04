<template>
  <section data-testid="advanced-scheduler-gap">
    <div class="flex flex-wrap items-end justify-between gap-2">
      <div class="min-w-0">
        <h5 class="text-sm font-semibold text-gray-900 dark:text-gray-100">
          {{ t(`${prefix}.title`) }}
        </h5>
        <p v-if="peer && gap" class="mt-0.5 truncate text-xs text-gray-500 dark:text-dark-400">
          {{ t(`${prefix}.versus`, { rank: peer.rank, name: peer.name }) }}
        </p>
      </div>
      <p
        v-if="gap"
        :class="['font-mono text-sm font-semibold', deltaTextClass(gap.total)]"
        data-testid="advanced-scheduler-gap-total"
      >
        {{ t(`${prefix}.total`, { value: formatSignedScore(gap.total) }) }}
      </p>
    </div>

    <p v-if="emptyMessage" class="mt-3 text-xs text-gray-500 dark:text-dark-400">
      {{ emptyMessage }}
    </p>

    <template v-else-if="gap">
      <p v-if="shownItems.length === 0" class="mt-3 text-xs text-gray-500 dark:text-dark-400">
        {{ t(`${prefix}.noDifference`) }}
      </p>
      <div
        v-else
        class="mt-3 hidden grid-cols-[minmax(0,9rem)_minmax(0,1fr)_minmax(0,1fr)_10rem_4.5rem] gap-3 border-b border-gray-200 pb-1.5 text-xs text-gray-500 dark:border-dark-600 dark:text-dark-400 md:grid"
      >
        <span></span>
        <span>{{ t(`${prefix}.targetColumn`) }}</span>
        <span>{{ t(`${prefix}.peerColumn`) }}</span>
        <span></span>
        <span class="text-right">{{ t(`${prefix}.deltaColumn`) }}</span>
      </div>
      <ul>
        <li
          v-for="item in shownItems"
          :key="item.key"
          :data-testid="`advanced-scheduler-gap-item-${item.key}`"
          class="border-b border-gray-100 py-2 dark:border-dark-700"
        >
          <div
            class="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 text-xs md:grid-cols-[minmax(0,9rem)_minmax(0,1fr)_minmax(0,1fr)_10rem_4.5rem]"
          >
            <div class="flex min-w-0 items-center gap-1.5">
              <span class="truncate font-medium text-gray-900 dark:text-gray-100">
                {{ itemLabel(item) }}
              </span>
              <button
                v-if="hasDetail(item)"
                type="button"
                class="shrink-0 text-gray-400 underline-offset-2 hover:text-gray-900 hover:underline dark:text-dark-500 dark:hover:text-gray-100"
                :aria-expanded="expandedKey === item.key"
                @click="toggleDetail(item.key)"
              >
                {{
                  expandedKey === item.key ? t(`${prefix}.hideDetail`) : t(`${prefix}.showDetail`)
                }}
              </button>
            </div>
            <span :class="['text-right font-mono md:order-last', deltaTextClass(item.delta)]">
              {{ formatSignedScore(item.delta) }}
            </span>
            <span
              class="col-span-2 min-w-0 truncate text-gray-700 dark:text-dark-200 md:col-span-1"
              :title="item.targetValue"
            >
              <span class="text-gray-400 dark:text-dark-500 md:hidden"
                >{{ t(`${prefix}.targetColumn`) }}:
              </span>
              {{ item.targetValue }}
            </span>
            <span
              class="col-span-2 min-w-0 truncate text-gray-500 dark:text-dark-400 md:col-span-1"
              :title="item.peerValue"
            >
              <span class="text-gray-400 dark:text-dark-500 md:hidden"
                >{{ t(`${prefix}.peerColumn`) }}:
              </span>
              {{ item.peerValue }}
            </span>
            <span class="relative col-span-2 h-2 md:col-span-1" aria-hidden="true">
              <span class="absolute inset-y-0 left-1/2 w-px bg-gray-300 dark:bg-dark-500"></span>
              <span
                v-if="item.delta < 0"
                class="absolute inset-y-0 right-1/2 rounded-l-full bg-red-400 dark:bg-red-500/70"
                :style="{ width: barWidth(item.delta) }"
              ></span>
              <span
                v-else
                class="absolute inset-y-0 left-1/2 rounded-r-full bg-emerald-500 dark:bg-emerald-500/70"
                :style="{ width: barWidth(item.delta) }"
              ></span>
            </span>
          </div>
          <div
            v-if="expandedKey === item.key"
            class="mt-2 rounded-control bg-gray-50 px-3 py-2 text-xs leading-5 text-gray-600 dark:bg-dark-800 dark:text-dark-300"
          >
            <template v-if="item.kind === 'factor'">
              <p class="break-words font-mono">{{ metricFor(item.key)?.normalization }}</p>
              <p
                v-if="metricFor(item.key)?.observed_at"
                class="mt-1 text-gray-500 dark:text-dark-400"
              >
                {{ t(`${prefix}.observedAt`) }}:
                {{ formatDateTime(metricFor(item.key)?.observed_at ?? '') }}
              </p>
            </template>
            <p v-else-if="item.kind === 'health'">{{ t(`${prefix}.healthExplain`) }}</p>
            <p v-else>{{ t(`${prefix}.stickyExplain`) }}</p>
          </div>
        </li>
      </ul>
      <button
        v-if="zeroCount > 0"
        type="button"
        class="mt-2 text-xs text-gray-500 underline-offset-2 hover:text-gray-900 hover:underline dark:text-dark-400 dark:hover:text-gray-100"
        @click="showZero = !showZero"
      >
        {{
          showZero ? t(`${prefix}.hideZeroItems`) : t(`${prefix}.zeroItems`, { count: zeroCount })
        }}
      </button>
    </template>
  </section>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { AdvancedSchedulerScoreDiagnosticDetail } from '@/api/admin/providers.types'
import { formatDateTime } from '@/utils/format'
import {
  SCORE_EPSILON,
  formatSignedScore,
  type ScoreGapItem,
  type ScoreVerdict,
} from './scoreComparison'

/**
 * ScoreGapBreakdown.vue lists the additive terms of the score difference between the
 * diagnosed provider and the comparison peer. Each row pairs both raw observations
 * with a diverging bar, largest gaps first, and terms without a gap collapse behind one
 * toggle. Factor rows can expand into the target's normalization formula, which keeps
 * the detailed explanation available without a separate metrics table.
 */

/**
 * props supplies the detail for target metrics and eligibility, and the verdict that
 * carries the resolved peer and the precomputed gap, absent when no comparison exists.
 */
const props = defineProps<{
  detail: AdvancedSchedulerScoreDiagnosticDetail // selected group's diagnostic detail
  verdict: ScoreVerdict // verdict derived by buildVerdict
}>()

/**
 * Translation helpers, the breakdown message prefix, and local display state for the
 * zero-term toggle and the single expanded calculation row.
 */
const { t } = useI18n()
const prefix = 'admin.providers.advancedSchedulerScore.gap'
const showZero = ref(false)
const expandedKey = ref<string | null>(null)

/**
 * Derived rows: the verdict's peer and gap, nonzero and zero term counts, the largest
 * absolute delta that scales every bar, and the message shown instead of rows when no
 * gap exists.
 */
const peer = computed(() => props.verdict.peer)
const gap = computed(() => props.verdict.gap)
const nonzeroItems = computed(() =>
  (gap.value?.items ?? []).filter((item) => Math.abs(item.delta) >= SCORE_EPSILON),
)
const zeroCount = computed(() => (gap.value?.items.length ?? 0) - nonzeroItems.value.length)
const shownItems = computed(() => (showZero.value ? (gap.value?.items ?? []) : nonzeroItems.value))
const maxAbsDelta = computed(() =>
  Math.max(SCORE_EPSILON, ...nonzeroItems.value.map((item) => Math.abs(item.delta))),
)
const emptyMessage = computed(() => {
  if (!props.detail.eligible) return t(`${prefix}.ineligible`)
  if (!peer.value) return t(`${prefix}.noPeer`)
  if (!gap.value) return t(`${prefix}.unavailable`)
  return ''
})

/**
 * itemLabel translates a gap term using metric names for factors and the matrix column
 * labels for the health and sticky terms.
 */
function itemLabel(item: ScoreGapItem): string {
  if (item.kind === 'factor') {
    return t(`admin.providers.advancedSchedulerScore.metricNames.${item.key}`)
  }
  return t(`admin.providers.advancedSchedulerScore.matrix.${item.kind}`)
}

/**
 * metricFor returns the target's detailed metric for a factor key, which carries the
 * normalization text and observation time.
 */
function metricFor(key: string) {
  return props.detail.metrics.find((metric) => metric.key === key)
}

/**
 * hasDetail reports whether a term has an expandable explanation: factor terms need a
 * target metric, while health and sticky terms always have one.
 */
function hasDetail(item: ScoreGapItem): boolean {
  return item.kind !== 'factor' || metricFor(item.key) !== undefined
}

/**
 * toggleDetail expands one calculation row and collapses any previously expanded row.
 */
function toggleDetail(key: string) {
  expandedKey.value = expandedKey.value === key ? null : key
}

/**
 * barWidth scales a delta against the largest delta so the biggest gap fills half the
 * track, which is one side of the diverging axis.
 */
function barWidth(delta: number): string {
  return `${((Math.abs(delta) / maxAbsDelta.value) * 50).toFixed(1)}%`
}

/**
 * deltaTextClass colors losses red and gains green, leaving differences within
 * SCORE_EPSILON neutral.
 */
function deltaTextClass(delta: number): string {
  if (delta <= -SCORE_EPSILON) return 'text-red-600 dark:text-red-400'
  if (delta >= SCORE_EPSILON) return 'text-emerald-600 dark:text-emerald-400'
  return 'text-gray-500 dark:text-dark-400'
}
</script>
