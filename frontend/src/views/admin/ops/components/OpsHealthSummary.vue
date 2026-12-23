<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { OpsDashboardOverview, OpsMetricThresholds } from '@/api/admin/ops.types'
import HelpTooltip from '@/components/common/HelpTooltip.vue'
import Icon from '@/components/icons/Icon.vue'
import { buildOpsDiagnosisReport } from '../utils/opsDiagnosis'

// OpsHealthSummary.vue separates the measured score from the diagnosis. A high
// score can coexist with an SLA miss, so show the most urgent findings first.
const props = defineProps<{
  overview: OpsDashboardOverview // Historical measurements for this scope.
  thresholds?: OpsMetricThresholds | null // Operator-defined limits.
  fullscreen?: boolean // Omit explanatory icons in wallboard mode.
}>()
const { t } = useI18n()

// A quiet last minute does not erase traffic earlier in the selected window.
const idle = computed(
  () =>
    !props.overview.request_count_total &&
    !props.overview.qps?.current &&
    !props.overview.error_rate,
)
const score = computed(() => {
  const value = props.overview.health_score
  return !idle.value && typeof value === 'number' && Number.isFinite(value)
    ? Math.max(0, Math.min(100, value))
    : null
})
const scoreTone = computed(() => {
  if (score.value == null) return 'text-ink-muted'
  if (score.value >= 90) return 'text-emerald-500'
  if (score.value >= 60) return 'text-amber-500'
  return 'text-red-500'
})

// Preserve the report's order within a severity band. The complete set of
// impacts and suggested actions stays accessible via the diagnosis button.
const diagnosisReport = computed(() => {
  const priority = { critical: 0, warning: 1, info: 2 }
  return buildOpsDiagnosisReport(props.overview, props.thresholds, idle.value, t).sort(
    (a, b) => priority[a.type] - priority[b.type],
  )
})
const findings = computed(() => diagnosisReport.value.filter((item) => item.type !== 'info'))
const status = computed(() => {
  if (findings.value.length)
    return t('admin.ops.diagnosis.issueCount', { count: findings.value.length })
  if (idle.value) return t('admin.ops.idleStatus')
  return score.value == null ? t('admin.ops.noData') : t('admin.ops.healthyStatus')
})
</script>

<template>
  <div class="health-summary">
    <div class="flex items-center gap-3">
      <div class="relative grid h-14 w-14 shrink-0 place-items-center">
        <svg
          viewBox="0 0 56 56"
          aria-hidden="true"
          class="absolute inset-0 -rotate-90"
          fill="none"
          stroke="currentColor"
          stroke-width="4"
        >
          <circle cx="28" cy="28" r="26" class="text-surface-strong" />
          <circle
            v-if="score"
            cx="28"
            cy="28"
            r="26"
            pathLength="100"
            stroke-linecap="round"
            :stroke-dasharray="score + ' 100'"
            :class="scoreTone"
          />
        </svg>
        <span class="text-xl font-bold text-ink">{{ score ?? '–' }}</span>
      </div>
      <div>
        <div class="flex items-center text-xs font-medium text-ink-secondary">
          {{ t('admin.ops.healthCondition') }}
          <HelpTooltip
            v-if="!fullscreen"
            trigger="both"
            :closable="false"
            :content="t('admin.ops.healthHelp')"
          />
        </div>
        <h3 class="mt-1 text-sm font-semibold text-ink">{{ status }}</h3>
      </div>
    </div>
    <ul v-if="findings.length" class="health-findings">
      <li
        v-for="finding in findings.slice(0, 2)"
        :key="finding.message"
        class="flex items-center gap-2 text-sm text-ink-ui"
      >
        <span
          class="h-2 w-2 shrink-0 rounded-full"
          :class="finding.type === 'critical' ? 'bg-red-500' : 'bg-amber-500'"
        ></span>
        {{ finding.message }}
      </li>
    </ul>
    <HelpTooltip
      interactive
      trigger="both"
      placement="bottom"
      width-class="w-80"
      :accessible-label="t('admin.ops.diagnosis.title')"
    >
      <template #trigger="{ open, panelId }">
        <button
          type="button"
          class="inline-flex min-h-9 items-center gap-1 text-sm font-medium text-ink-ui hover:text-ink"
          aria-haspopup="dialog"
          :aria-expanded="open"
          :aria-controls="panelId"
          >{{ t('admin.ops.diagnosis.title') }}<Icon name="chevronRight" size="sm"
        /></button>
      </template>
      <p class="mb-3 pr-6 font-semibold">{{ t('admin.ops.diagnosis.title') }}</p>
      <ul class="space-y-3">
        <li v-for="(item, index) in diagnosisReport" :key="index" class="flex items-start gap-2">
          <Icon
            v-if="item.type === 'critical'"
            name="xCircle"
            size="sm"
            class="shrink-0 text-red-400"
          />
          <Icon
            v-else-if="item.type === 'warning'"
            name="exclamationTriangle"
            size="sm"
            class="shrink-0 text-amber-400"
          />
          <Icon v-else name="infoCircle" size="sm" class="shrink-0 text-blue-400" />
          <div>
            <p class="font-semibold">{{ item.message }}</p>
            <p class="mt-1 opacity-80">{{ item.impact }}</p>
            <p v-if="item.action" class="mt-1">{{ item.action }}</p>
          </div>
        </li>
      </ul>
      <p class="mt-3 border-t border-white/10 pt-2 opacity-80">{{
        t('admin.ops.diagnosis.footer')
      }}</p>
    </HelpTooltip>
  </div>
</template>

<style scoped>
.health-summary {
  @apply grid items-center gap-2;
  grid-template-columns: 1fr auto;
}
.health-findings {
  @apply col-span-full row-start-2 flex flex-wrap gap-x-6 gap-y-1;
}
@container (min-width: 38rem) {
  .health-summary {
    @apply gap-6;
    grid-template-columns: auto 1fr auto;
  }
  .health-summary > :last-child {
    @apply col-start-3;
  }
  .health-findings {
    @apply col-span-1 row-start-1 col-start-2 border-l border-black/6 py-1 pl-6 dark:border-dark-700;
  }
}
</style>
