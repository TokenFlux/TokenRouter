<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { OpsJobHeartbeat, OpsSystemMetricsSnapshot } from '@/api/admin/ops.types'
import BaseDialog from '@/components/common/BaseDialog.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import HelpTooltip from '@/components/common/HelpTooltip.vue'
import Icon from '@/components/icons/Icon.vue'
import { resourceLimits, resourceSeverity } from '../utils/opsDiagnosis'
import { formatMemorySizeMB } from '../utils/opsFormatters'

// OpsResources.vue summarizes capacity and service status. Pool percentages
// represent open connections, while a failed connectivity check takes priority
// even when the snapshot still contains connection counts.
const props = defineProps<{
  metrics?: OpsSystemMetricsSnapshot | null // Latest host and runtime sample.
  heartbeats?: OpsJobHeartbeat[] | null // Last observations per background job.
  fullscreen?: boolean // Hide drilldowns and help on the wallboard.
}>()
const { t } = useI18n()
const showJobsDetails = ref(false)
const jobHeartbeats = computed(() => props.heartbeats ?? [])
const jobsWarnCount = computed(
  () =>
    jobHeartbeats.value.filter(
      (hb) => hb.last_error_at && (!hb.last_success_at || hb.last_error_at > hb.last_success_at),
    ).length,
)

// Resource thresholds use percentages except for the absolute goroutine count.
const tones = {
  normal: 'text-ink',
  warning: 'text-amber-600 dark:text-amber-400',
  critical: 'text-rose-600 dark:text-rose-400',
  unknown: 'text-ink-secondary',
}

function level(value: number | null | undefined, warn: number, critical: number) {
  if (value == null || !Number.isFinite(value)) return 'unknown'
  if (value >= critical) return 'critical'
  if (value >= warn) return 'warning'
  return 'normal'
}

// Resource capacities use binary megabytes, including disk sizes.
function capacity(used?: number | null, total?: number | null) {
  return used == null || total == null
    ? '–'
    : `${formatMemorySizeMB(used)} / ${formatMemorySizeMB(total)}`
}

// Keep zero separate from unavailable observations on every meter.
function usage(key: keyof typeof resourceLimits, value: number | null | undefined, detail: string) {
  return {
    name: key === 'cpu' ? 'CPU' : t('admin.ops.' + key),
    detail,
    hint: t('admin.ops.tooltips.' + key, { critical: resourceLimits[key].critical }),
    value: value != null && Number.isFinite(value) ? value.toFixed(1) + '%' : '–',
    tone:
      value == null || !Number.isFinite(value)
        ? tones.unknown
        : tones[resourceSeverity(key, value)],
  }
}

function pool(
  name: string,
  hint: string,
  ok: boolean | null | undefined,
  total: number | null | undefined,
  max: number | null | undefined,
) {
  const percent =
    total != null && max != null && max > 0 ? Math.min(100, Math.max(0, (total / max) * 100)) : null
  const connected = ok === true ? t('admin.ops.ok') : t('admin.ops.noData')
  return {
    name,
    hint,
    value:
      ok === false
        ? t('admin.ops.disconnected')
        : percent == null
          ? connected
          : percent.toFixed(0) + '%',
    detail: `${t('admin.ops.conns')} ${total ?? '–'}/${max ?? '–'}`,
    tone:
      ok === false
        ? tones.critical
        : tones[percent == null && ok ? 'normal' : level(percent, 70, 90)],
  }
}

// Primary readings share a baseline. Secondary text shows a single useful
// quantity and each tooltip retains the full set of connection counts.
const resources = computed(() => {
  const sm = props.metrics
  const active = sm?.db_conn_active
  const idle = sm?.db_conn_idle
  const dbTotal = active != null && idle != null ? active + idle : null
  const redisTotal = sm?.redis_conn_total
  const redisIdle = sm?.redis_conn_idle
  const redisActive =
    redisTotal != null && redisIdle != null ? Math.max(0, redisTotal - redisIdle) : null
  const goroutines = level(sm?.goroutine_count, 8000, 15000)
  const jobs = !jobHeartbeats.value.length ? 'unknown' : jobsWarnCount.value ? 'warning' : 'normal'
  const statuses = {
    normal: t('admin.ops.ok'),
    warning: t('common.warning'),
    critical: t('common.critical'),
    unknown: t('admin.ops.noData'),
  }
  return [
    usage(
      'cpu',
      sm?.cpu_usage_percent,
      t('admin.ops.warningAt', { percent: resourceLimits.cpu.warn }),
    ),
    usage('memory', sm?.memory_usage_percent, capacity(sm?.memory_used_mb, sm?.memory_total_mb)),
    usage('disk', sm?.disk_usage_percent, capacity(sm?.disk_used_mb, sm?.disk_total_mb)),
    pool(
      t('admin.ops.db'),
      t('admin.ops.tooltips.db', {
        active: active ?? '–',
        idle: idle ?? '–',
        waiting: sm?.db_conn_waiting ?? '–',
      }),
      sm?.db_ok,
      dbTotal,
      sm?.db_max_open_conns,
    ),
    pool(
      'Redis',
      t('admin.ops.tooltips.redis', { active: redisActive ?? '–', idle: redisIdle ?? '–' }),
      sm?.redis_ok,
      redisTotal,
      sm?.redis_pool_size,
    ),
    {
      name: t('admin.ops.goroutines'),
      value: statuses[goroutines],
      tone: goroutines === 'normal' ? 'text-emerald-600 dark:text-emerald-400' : tones[goroutines],
      detail: `${t('admin.ops.current')} ${sm?.goroutine_count ?? '–'} · ${t('admin.ops.queue')} ${sm?.concurrency_queue_depth ?? '–'}`,
      hint: t('admin.ops.tooltips.goroutines'),
    },
    {
      name: t('admin.ops.jobs'),
      value: statuses[jobs],
      tone: jobs === 'normal' ? 'text-emerald-600 dark:text-emerald-400' : tones[jobs],
      jobs: true,
      detail: `${t('common.total')} ${jobHeartbeats.value.length} · ${t('common.warning')} ${jobsWarnCount.value}`,
      hint: t('admin.ops.tooltips.jobs'),
    },
  ]
})

// formatTimeShort renders valid heartbeat timestamps in the browser local time
// format. Missing or invalid timestamps return a dash so the job details can
// distinguish unavailable observations from actual times.
function formatTimeShort(ts?: string | null): string {
  if (!ts) return '-'
  const d = new Date(ts)
  if (Number.isNaN(d.getTime())) return '-'
  return d.toLocaleTimeString()
}
</script>
<template>
  <div v-for="resource in resources" :key="resource.name" class="resource">
    <div class="flex items-center text-xs font-medium text-ink-secondary">
      <button
        v-if="'jobs' in resource && !fullscreen"
        type="button"
        class="inline-flex items-center gap-1 hover:text-ink"
        :aria-label="t('admin.ops.metricDetails', { metric: resource.name })"
        @click="showJobsDetails = true"
      >
        {{ resource.name }}<Icon name="chevronRight" size="xs" />
      </button>
      <span v-else>{{ resource.name }}</span>
      <HelpTooltip v-if="!fullscreen" trigger="both" :closable="false" :content="resource.hint" />
    </div>
    <div class="reading font-semibold" :class="resource.tone">{{ resource.value }}</div>
    <div v-if="!fullscreen" class="detail text-xs text-ink-secondary">{{ resource.detail }}</div>
  </div>
  <BaseDialog
    :show="showJobsDetails"
    :title="t('admin.ops.jobs')"
    width="wide"
    @close="showJobsDetails = false"
  >
    <EmptyState v-if="!jobHeartbeats.length" compact :title="t('admin.ops.noData')" />
    <div v-else class="space-y-3">
      <div
        v-for="hb in jobHeartbeats"
        :key="hb.job_name"
        class="rounded-surface border border-gray-100 bg-surface p-4 dark:border-dark-700"
      >
        <div class="flex items-center justify-between gap-3">
          <div class="truncate text-sm font-semibold text-gray-900 dark:text-white">
            {{ hb.job_name }}
          </div>
          <div class="flex items-center gap-3 text-xs text-gray-500 dark:text-gray-400">
            <span v-if="hb.last_duration_ms != null" class="font-mono"
              >{{ hb.last_duration_ms }}ms</span
            >
            <span>{{ formatTimeShort(hb.updated_at) }}</span>
          </div>
        </div>

        <div
          class="mt-2 grid grid-cols-1 gap-2 text-xs text-gray-600 dark:text-gray-300 sm:grid-cols-2"
        >
          <div>
            {{ t('admin.ops.lastSuccess') }}
            <span class="font-mono">{{ formatTimeShort(hb.last_success_at) }}</span>
          </div>
          <div>
            {{ t('admin.ops.lastError') }}
            <span class="font-mono">{{ formatTimeShort(hb.last_error_at) }}</span>
          </div>
          <div>
            {{ t('admin.ops.result') }} <span class="font-mono">{{ hb.last_result || '-' }}</span>
          </div>
        </div>

        <div
          v-if="hb.last_error"
          class="mt-3 rounded-control bg-rose-50 p-2 text-xs text-rose-700 dark:bg-rose-900/20 dark:text-rose-300"
        >
          {{ hb.last_error }}
        </div>
      </div>
    </div>
  </BaseDialog>
</template>

<style scoped>
.resource {
  @apply grid min-w-0 grid-cols-[auto_1fr_auto] items-center gap-2 py-1;
}
.reading {
  @apply col-start-3 row-start-1 min-w-14 text-right text-sm;
}
.detail {
  @apply text-right;
}

@container (min-width: 54rem) {
  .resource {
    @apply flex flex-col items-start gap-1 py-0;
  }
  .reading {
    @apply text-left text-lg;
  }
  .detail {
    @apply text-left;
  }
}
</style>
