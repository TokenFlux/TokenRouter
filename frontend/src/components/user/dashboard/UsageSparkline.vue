<template>
  <div class="usage-sparkline relative" aria-hidden="true">
    <!-- Recreate the wrapper when its path changes to replay the horizontal reveal. Keep clipping on the wrapper so percentages follow the container rather than SVG coordinates. -->
    <div :key="`${paths.lines.normal}-${paths.lines.low}`" class="sparkline-wipe h-full w-full">
      <svg
        class="h-full w-full overflow-visible"
        viewBox="0 0 100 32"
        preserveAspectRatio="none"
        focusable="false"
      >
        <path
          v-if="paths.area"
          :d="paths.area"
          fill="currentColor"
          :fill-opacity="USAGE_AREA_OPACITY"
        />
        <path
          v-for="(d, kind) in paths.lines"
          :key="kind"
          :d="d"
          :stroke-dasharray="kind === 'low' ? '2 2' : undefined"
          :opacity="kind === 'low' ? 0.5 : 1"
          fill="none"
          stroke="currentColor"
          stroke-width="1.5"
          stroke-linecap="round"
          stroke-linejoin="round"
          vector-effect="non-scaling-stroke"
        />
      </svg>
    </div>
    <!-- Render the endpoint as HTML so stretching the SVG keeps the marker circular. -->
    <span
      v-if="endPoint"
      :key="`end-${paths.lines.normal}-${paths.lines.low}`"
      data-testid="sparkline-end"
      class="sparkline-end absolute h-1.5 w-1.5 rounded-full"
      :class="endPoint.low ? 'border border-current bg-surface' : 'bg-current'"
      :style="{ left: `${endPoint.x}%`, top: `${endPoint.y}%` }"
    ></span>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { USAGE_AREA_OPACITY } from '@/components/charts/usageTrendStyle'

// UsageSparkline.vue draws a compact usage trend. Dashboard charts span idle buckets by
// default. Marketplace cards break the line at gaps and dim low-sample segments.
//
// Vertical positions use the largest available value and a zero baseline with room for the
// line stroke. A single supplied bucket becomes a horizontal segment so its value remains
// visible, while entirely absent data yields no path or endpoint. The endpoint uses
// percentage coordinates to follow the SVG when its container resizes.

// The metric card supplies chronological values, and the sparkline retains their original
// positions when omitting unavailable observations.
const props = withDefaults(
  defineProps<{
    values: Array<number | null> // Chronological measurements.
    lowSamples?: boolean[] // Aligned low-sample flags.
    spanGaps?: boolean // Connect observations across null values.
  }>(),
  { spanGaps: true },
)

// WIDTH, HEIGHT, and PADDING define the SVG coordinate space and reserve vertical room for
// its stroked line.
const WIDTH = 100
const HEIGHT = 32
// PADDING keeps the line stroke inside the vertical viewport at zero and maximum values.
const PADDING = 2
const BASELINE = HEIGHT - PADDING

// coordinates retains each bucket index on the horizontal axis while scaling present values
// against their maximum and a zero baseline.
const coordinates = computed(() => {
  const values = props.values
  const max = Math.max(0, ...values.filter((value): value is number => value !== null))
  // toY converts a present metric value into its vertically padded SVG coordinate.
  const toY = (value: number) => {
    const ratio = max > 0 ? value / max : 0
    return BASELINE - ratio * (HEIGHT - PADDING * 2)
  }
  const step = values.length > 1 ? WIDTH / (values.length - 1) : 0
  return values.flatMap((value, index) =>
    value === null
      ? []
      : [
          {
            index,
            x: index * step,
            y: toY(value),
            low: props.lowSamples?.[index] === true,
          },
        ],
  )
})

// Close the fill at each gap, but keep it continuous when only the stroke
// switches to dashes. Isolated observations have no area.
const paths = computed(() => {
  const points = coordinates.value
  const lines: Partial<Record<'normal' | 'low', string>> = {}
  const result = { lines, area: '' }
  if (!points.length) return result
  if (props.values.length === 1) {
    const y = points[0].y.toFixed(2)
    lines[points[0].low ? 'low' : 'normal'] = `M0 ${y} L${WIDTH} ${y}`
    return result
  }

  let lastKind: 'normal' | 'low' | undefined
  let lastPosition = ''
  points.forEach((point, i) => {
    const position = `${point.x.toFixed(2)} ${point.y.toFixed(2)}`
    const prev = points[i - 1]
    const next = points[i + 1]
    const endsHere = !next || (!props.spanGaps && next.index !== point.index + 1)
    if (!prev || (!props.spanGaps && point.index !== prev.index + 1)) {
      lastKind = undefined
      if (!props.spanGaps && endsHere) {
        const kind = point.low ? 'low' : 'normal'
        lines[kind] = (lines[kind] ?? '') + `M${position}l0 0`
      }
    } else {
      if (!lastKind) result.area += `M${prev.x.toFixed(2)} ${BASELINE} L${lastPosition}`
      result.area += ` L${position}`
      if (endsHere) result.area += ` V${BASELINE} Z`
      const kind = prev.low || point.low ? 'low' : 'normal'
      const start = lastKind === kind ? '' : `M${lastPosition}`
      lines[kind] = (lines[kind] ?? '') + `${start} L${position}`
      lastKind = kind
    }
    lastPosition = position
  })
  return result
})

// endPoint converts the last visible observation into container percentages.
const endPoint = computed(() => {
  const points = coordinates.value
  const last = points[points.length - 1]
  if (!last) return null
  const x = props.values.length === 1 ? WIDTH : last.x
  return { x: (x / WIDTH) * 100, y: (last.y / HEIGHT) * 100, low: last.low }
})
</script>

<style scoped>
/* Reveal with a horizontal clip around the non-scaling stroke. Extra vertical space keeps rounded line caps visible while the container grows or shrinks. */
.sparkline-wipe {
  animation: sparkline-wipe var(--dash-sparkline-ms, 700ms) var(--motion-ease) both;
}

.sparkline-end {
  transform: translate(-50%, -50%);
  animation: sparkline-end var(--motion-normal) var(--motion-ease) var(--dash-sparkline-ms, 700ms)
    both;
}

@keyframes sparkline-wipe {
  from {
    clip-path: inset(-20% 100% -20% 0);
  }
  to {
    clip-path: inset(-20% 0 -20% 0);
  }
}

@keyframes sparkline-end {
  from {
    opacity: 0;
    transform: translate(-50%, -50%) scale(0);
  }
  to {
    opacity: 1;
    transform: translate(-50%, -50%) scale(1);
  }
}

@media (prefers-reduced-motion: reduce) {
  .sparkline-wipe,
  .sparkline-end {
    animation: none;
  }
}
</style>
