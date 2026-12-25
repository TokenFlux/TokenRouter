import { CHART_OTHER_COLOR } from '@/composables/useChartTheme'

// metricTones.ts defines the user dashboard's metric icons and chart fills.

// OpenRouter's first five categorical colors, in stack order.
export const MODEL_STACK_COLORS = ['#0088FE', '#00C49F', '#FFBB28', '#FF8042', '#FF6347'] as const
export const OTHER_MODEL_STRIPE = {
  light: 'rgba(255, 255, 255, 0.3)',
  dark: 'rgba(3, 8, 10, 0.15)',
} as const

// Rotate the repeating tile, not individual bars, so the stripes stay
// aligned as columns grow, resize, or move after a legend toggle.
export function otherModelFill(stripe: string): CanvasPattern | string {
  const tile = document.createElement('canvas')
  tile.width = 6
  tile.height = 6
  const ctx = tile.getContext('2d')
  if (!ctx) return CHART_OTHER_COLOR
  ctx.fillStyle = CHART_OTHER_COLOR
  ctx.fillRect(0, 0, tile.width, tile.height)
  ctx.fillStyle = stripe
  ctx.fillRect(0, 0, tile.width / 2, tile.height)
  const pattern = ctx.createPattern(tile, 'repeat')
  pattern?.setTransform(new DOMMatrix().rotate(45))
  return pattern ?? CHART_OTHER_COLOR
}

// Keep the card and live-stat icon classes visible to the Tailwind scanner.
export const METRIC_TONES = {
  // Requests and RPM use the brand color.
  requests: { icon: 'text-primary-600 dark:text-primary-500', tile: 'bg-primary-500/10' },
  // Token volume and TPM.
  tokens: { icon: 'text-blue-500 dark:text-blue-400', tile: 'bg-blue-500/10' },
  // Period and daily spending.
  cost: { icon: 'text-amber-500 dark:text-amber-400', tile: 'bg-amber-500/10' },
  // Cache-hit rate.
  cacheHitRate: { icon: 'text-violet-500 dark:text-violet-400', tile: 'bg-violet-500/10' },
  // Average request latency.
  latency: { icon: 'text-rose-500 dark:text-rose-400', tile: 'bg-rose-500/10' },
} as const

// MetricTone identifies a metric with matching dashboard icon and tile colors.
export type MetricTone = keyof typeof METRIC_TONES
