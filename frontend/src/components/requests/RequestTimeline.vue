<script setup lang="ts">
import { computed, ref, useId, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { CHART_OTHER_COLOR, CHART_PALETTE } from '@/composables/useChartTheme'
import {
  formatRequestSize,
  formatTimingMs,
  requestTimeline,
  type RequestTiming,
  type TimingPhase,
  type TimingSegment,
} from '@/utils/requestTiming'

// RequestTimeline.vue links a proportional time bar to an accessible legend and
// the selected interval's measurements. Only request lookup supplies the full
// lifetime. A compact usage inspector ends at the recorded upstream endpoint.
const props = withDefaults(
  defineProps<{
    timing: RequestTiming
    duration?: number | null
    stream?: boolean
    compact?: boolean
  }>(),
  { stream: undefined },
)
const { t } = useI18n()
const detailsId = useId()
const view = computed(() => requestTimeline(props.timing, props.duration, props.stream))

// Pair each fill with ink from the same hue family. The bar uses the same
// opaque backgrounds in either theme, including inside the dark tooltip.
const gateway = {
  fill: `color-mix(in srgb, ${CHART_PALETTE[4]} 55%, white)`,
  ink: 'text-violet-900',
}
const send = { fill: `color-mix(in srgb, ${CHART_PALETTE[8]} 73%, white)`, ink: 'text-indigo-950' }
const waitByte = {
  fill: `color-mix(in srgb, ${CHART_PALETTE[0]} 55%, white)`,
  ink: 'text-blue-900',
}
const waitContent = {
  fill: `color-mix(in srgb, ${CHART_PALETTE[10]} 55%, white)`,
  ink: 'text-cyan-900',
}
const output = {
  fill: `color-mix(in srgb, ${CHART_PALETTE[1]} 65%, white)`,
  ink: 'text-emerald-900',
}
const neutral = { fill: CHART_OTHER_COLOR, ink: 'text-primary-950' }

// Combined phases retain the color of the milestone that ends the interval.
const colors: Record<TimingPhase, { fill: string; ink: string }> = {
  gateway,
  beforeRetry: gateway,
  send,
  waitByte,
  waitContent,
  output,
  finish: neutral,
  toByte: waitByte,
  toContent: waitContent,
  receive: output,
  response: waitContent,
  exchange: waitContent,
  unknown: neutral,
}

const selected = ref<number | null>(null)
const hovered = ref<number | null>(null)
const active = computed(() => hovered.value ?? selected.value)
const detail = computed(() => (selected.value == null ? null : view.value.segments[selected.value]))
const measurements = computed(() => (view.value.segments.length ? detail.value : view.value))
const muted = computed(() => (props.compact ? 'text-gray-400' : 'text-gray-500 dark:text-dark-400'))
const divider = computed(() =>
  props.compact ? 'border-white/10 dark:border-dark-600' : 'border-black/6 dark:border-dark-600',
)
const payload = computed(() =>
  view.value.sizes.map(({ labels, bytes }) => {
    const [label, ...same] = labels.map((key) => t(`requests.${key}`))
    const suffix = same.length
      ? t('requests.timing.sameSize', { labels: same.join(t('requests.timing.separator')) })
      : ''
    return { label, value: formatRequestSize(bytes), suffix }
  }),
)
const hasMeta = computed(
  () =>
    payload.value.length ||
    view.value.compressed != null ||
    view.value.upstreamCompressed != null ||
    view.value.attempts != null ||
    view.value.reused ||
    view.value.writeError,
)

watch(view, () => {
  selected.value = null
  hovered.value = null
})

function toggle(index: number) {
  selected.value = selected.value === index ? null : index
}

function phaseName(segment: TimingSegment) {
  return t(`requests.timing.phases.${segment.phase}`)
}

// Small but nonzero shares should never read as zero in the detail panel.
function share(percent: number, precision = 1) {
  if (percent > 0 && percent < 10 ** -precision) return `<${10 ** -precision}%`
  return `${Number(percent.toFixed(precision))}%`
}
</script>

<template>
  <div
    class="request-timeline min-w-0 space-y-3 text-xs leading-4 whitespace-normal"
    :class="compact ? 'text-gray-100' : 'text-ink'"
    :data-testid="compact ? 'timing-detail-tooltip' : 'request-timeline'"
  >
    <div
      v-if="view.total != null || view.admitted === false"
      class="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1"
      :class="{ 'pr-6': compact }"
    >
      <span v-if="view.total != null" class="inline-flex items-baseline gap-2">
        <span :class="muted">{{ t(`requests.${view.endpoint}`) }}</span>
        <strong class="text-sm font-semibold tabular-nums">{{ formatTimingMs(view.total) }}</strong>
      </span>
      <span v-if="view.admitted === false" class="font-medium" :class="muted">
        {{ t('requests.timing.notAdmitted') }}
      </span>
      <span v-else-if="view.longest" class="inline-flex flex-wrap items-baseline gap-x-1.5">
        <span :class="muted">{{ t('requests.timing.longest') }}</span>
        <span class="font-medium">{{ phaseName(view.longest) }}</span>
        <span class="font-semibold tabular-nums"
          >{{ formatTimingMs(view.longest.duration) }} · {{ share(view.longest.percent, 0) }}</span
        >
      </span>
    </div>

    <template v-if="view.segments.length">
      <!-- The keyboard targets are the larger legend buttons. Inline labels only
           appear in segments wide enough to contain both the name and duration. -->
      <div>
        <div
          class="flex w-full overflow-hidden rounded-control bg-surface-strong"
          :class="compact ? 'h-7' : 'h-8'"
        >
          <button
            v-for="(segment, index) in view.segments"
            :key="index"
            type="button"
            tabindex="-1"
            class="timing-segment relative flex min-w-0 shrink-0 flex-wrap content-start items-center justify-center overflow-hidden transition-opacity"
            :class="{ 'opacity-90': active != null && active !== index }"
            :style="{ width: `${segment.percent}%`, backgroundColor: colors[segment.phase].fill }"
            :data-segment="segment.phase"
            :aria-label="`${phaseName(segment)} · ${formatTimingMs(segment.duration)}`"
            :aria-expanded="selected === index"
            :aria-controls="selected === index ? detailsId : undefined"
            @mouseenter="hovered = index"
            @mouseleave="hovered = null"
            @click="toggle(index)"
          >
            <span
              class="shrink-0 whitespace-nowrap px-2 font-semibold tabular-nums"
              :class="colors[segment.phase].ink"
            >
              {{ phaseName(segment) }} · {{ formatTimingMs(segment.duration) }}
            </span>
          </button>
        </div>
        <div
          class="mt-1 flex justify-between font-mono tabular-nums"
          :class="muted"
          aria-hidden="true"
        >
          <span>{{ formatTimingMs(0) }}</span>
          <span>{{ formatTimingMs(view.total) }}</span>
        </div>
      </div>

      <div class="timing-legend grid gap-x-2 gap-y-1" :class="{ 'timing-compact': compact }">
        <button
          v-for="(segment, index) in view.segments"
          :key="index"
          type="button"
          :data-phase="segment.phase"
          :aria-controls="selected === index ? detailsId : undefined"
          :aria-expanded="selected === index"
          class="flex min-w-0 items-center gap-1.5 rounded-compact px-1.5 py-1.5 text-left focus-visible:outline focus-visible:outline-2 focus-visible:outline-primary-500"
          :class="[
            active === index && (compact ? 'bg-white/10' : 'bg-surface-hover'),
            selected === index && 'ring-1 ring-inset',
            compact ? 'ring-white/20' : 'ring-black/10 dark:ring-white/20',
            segment === view.longest && 'font-semibold',
          ]"
          @mouseenter="hovered = index"
          @mouseleave="hovered = null"
          @focus="hovered = index"
          @blur="hovered = null"
          @click="toggle(index)"
        >
          <span
            class="h-2.5 w-2.5 shrink-0 rounded-full"
            :style="{ backgroundColor: colors[segment.phase].fill }"
          />
          <span class="min-w-0 flex-1">{{ phaseName(segment) }}</span>
          <span class="shrink-0 tabular-nums">{{ formatTimingMs(segment.duration) }}</span>
          <Icon
            name="chevronDown"
            size="xs"
            class="shrink-0"
            :class="[muted, selected === index && 'rotate-180']"
            :animate-on-hover="false"
          />
        </button>
      </div>
    </template>

    <div
      v-if="measurements && (detail || measurements.steps.length || measurements.events.length)"
      :id="detailsId"
      class="space-y-2 rounded-control border p-3"
      :class="[divider, !compact && 'bg-surface-subtle']"
      data-testid="timing-measurements"
    >
      <div v-if="detail" class="flex flex-wrap items-baseline justify-between gap-2">
        <span class="flex items-center gap-1.5 font-semibold">
          <span
            class="h-2.5 w-2.5 rounded-full"
            :style="{ backgroundColor: colors[detail.phase].fill }"
          />
          {{ phaseName(detail) }}
        </span>
        <span class="font-semibold tabular-nums"
          >{{ formatTimingMs(detail.duration) }} · {{ share(detail.percent) }}</span
        >
      </div>
      <div class="timing-readings grid gap-y-2">
        <div v-if="measurements.steps.length" class="space-y-1.5">
          <p v-if="measurements.events.length" class="font-medium">{{
            t('requests.timing.steps')
          }}</p>
          <dl class="space-y-1.5">
            <div
              v-for="step in measurements.steps"
              :key="step.key"
              class="flex justify-between gap-3"
              :class="[step.nested && 'ml-2 border-l-2 pl-2', divider]"
            >
              <dt :class="muted">{{ t(`requests.timingNames.${step.key}`) }}</dt>
              <dd class="font-mono tabular-nums">{{ formatTimingMs(step.value) }}</dd>
            </div>
          </dl>
        </div>
        <div
          v-if="measurements.events.length"
          class="space-y-1.5"
          :class="[divider, measurements.steps.length && 'timing-events border-t pt-2']"
        >
          <p class="font-medium">{{ t('requests.timing.events') }}</p>
          <dl class="space-y-1.5">
            <div
              v-for="event in measurements.events"
              :key="event.key"
              class="flex justify-between gap-3"
            >
              <dt :class="muted">
                {{ t(`requests.timingNames.${event.key}`) }}
                <span
                  v-if="event.outside"
                  :class="compact ? 'text-amber-300' : 'text-amber-700 dark:text-amber-300'"
                >
                  {{ t('requests.timing.outside') }}
                </span>
              </dt>
              <dd class="font-mono tabular-nums">{{ formatTimingMs(event.value) }}</dd>
            </div>
          </dl>
        </div>
      </div>
      <p v-if="detail" class="border-t pt-2 tabular-nums" :class="[divider, muted]">
        {{
          t('requests.timing.interval', {
            start: formatTimingMs(detail.start),
            end: formatTimingMs(detail.end),
          })
        }}
      </p>
    </div>
    <p v-else-if="!view.segments.length && view.admitted !== false" :class="muted">
      {{ t('requests.timing.noTiming') }}
    </p>

    <div
      v-if="hasMeta"
      class="flex flex-wrap items-baseline gap-x-3 gap-y-1 border-t pt-2"
      :class="[muted, divider]"
    >
      <div v-if="payload.length" class="flex flex-wrap items-baseline gap-x-1.5 gap-y-1">
        <span v-for="(size, index) in payload" :key="size.label">
          <span v-if="index" class="mr-1.5" aria-hidden="true">→</span>
          {{ size.label }}
          <span class="font-medium tabular-nums" :class="compact ? 'text-gray-200' : 'text-ink'">{{
            size.value
          }}</span
          >{{ size.suffix }}
        </span>
      </div>
      <span v-if="view.compressed != null">{{
        t(view.compressed ? 'requests.timing.compressedYes' : 'requests.timing.compressedNo')
      }}</span>
      <span v-if="view.upstreamCompressed != null">
        {{
          t(
            view.upstreamCompressed
              ? 'requests.timing.upstreamCompressed'
              : 'requests.timing.upstreamIdentity',
          )
        }}
        <template v-if="view.zstdLevel != null">
          {{ t('requests.timing.zstdLevel', { level: view.zstdLevel }) }}
        </template>
      </span>
      <span v-if="view.attempts != null">{{ t('requests.timing.attempts', view.attempts) }}</span>
      <span
        v-if="view.reused"
        :class="compact ? 'text-emerald-400' : 'text-emerald-700 dark:text-emerald-400'"
        >{{ t('usage.timingReused') }}</span
      >
      <span
        v-if="view.writeError"
        :class="compact ? 'text-rose-400' : 'text-rose-700 dark:text-rose-400'"
        >{{ t('usage.timingWriteError') }}</span
      >
    </div>
  </div>
</template>

<style scoped>
.request-timeline {
  container-type: inline-size;
}

/* A full-height, zero-width first item lets the unbroken label wrap below the
   clipped bar when it cannot fit, including after a font or locale change. */
.timing-segment::after {
  order: -1;
  height: 100%;
  content: '';
}

.timing-segment + .timing-segment::before {
  position: absolute;
  inset: 0 auto 0 0;
  width: 1px;
  background: currentColor;
  opacity: 0.4;
  content: '';
}

.timing-legend {
  grid-template-columns: repeat(auto-fit, minmax(min(100%, 11rem), 1fr));
}

@container (min-width: 35rem) {
  .timing-readings:has(.timing-events) {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    @apply gap-x-6;
  }

  .timing-events {
    @apply border-l border-t-0 pl-6 pt-0;
  }
}

/* Keep six stages balanced on tablet widths. */
@container (min-width: 35rem) and (max-width: 68rem) {
  .timing-legend:has(:nth-child(6)) {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }
}

@container (min-width: 20rem) {
  .timing-compact {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
</style>
