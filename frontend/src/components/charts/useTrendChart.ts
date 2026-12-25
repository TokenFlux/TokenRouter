import type { Chart, Plugin, Scale, ScriptableScaleContext } from 'chart.js'
import { CHART_TICK_FONT_SIZE, useChartTheme } from '@/composables/useChartTheme'

// useTrendChart.ts keeps the time grid, scale divisions and interactive
// guides consistent across the console's Cartesian charts.

const VALUE_INTERVALS = 4
const GRID_DASH = [3, 3]
const GRID_WIDTH = 1

// The plot frame owns all four edges. Offset scales put their first and
// last ticks inside the frame at the bar centers, so keep those guides.
function gridWidth({ scale, tick }: ScriptableScaleContext) {
  if (!tick || ('offset' in scale.options && scale.options.offset)) return GRID_WIDTH
  return tick.value === scale.min || tick.value === scale.max ? 0 : GRID_WIDTH
}

interface AxisLabels {
  color?: string
  format?: (value: number) => string
}

interface ValueAxisOptions extends AxisLabels {
  position?: 'left' | 'right'
  integer?: boolean
}

// Rounding individual tick labels would repeat counts when the peak is
// smaller than the interval count. Round the upper bound instead, using
// a whole-number step with a short decimal representation for large counts.
function fitCountRange(scale: Scale) {
  const target = Math.max(1, scale.max / VALUE_INTERVALS)
  const unit = Math.max(1, 10 ** Math.floor(Math.log10(target)) / 2)
  scale.max = Math.ceil(target / unit) * unit * VALUE_INTERVALS
}

// @project-doc docs/architecture/frontend_ui_conventions.md#trend_chart_guides
export function useTrendChart() {
  const { colors, isDark } = useChartTheme()

  // Chart.js reads the grid's dash pattern from the axis border, even
  // when the solid axis border and the small tick marks are disabled.
  function guides(visible = true) {
    return {
      border: { display: false, dash: GRID_DASH },
      grid: {
        display: visible,
        drawOnChartArea: visible,
        drawTicks: false,
        offset: false,
        lineWidth: gridWidth,
        color: colors.value.grid,
      },
    }
  }

  // Auto-skip can drop the last date, and bars reserve half a bucket on
  // both sides. Stroke inside the plot so the canvas cannot clip an edge.
  function drawFrame({ ctx, chartArea }: Chart) {
    const left = Math.round(chartArea.left)
    const top = Math.round(chartArea.top)
    const width = Math.round(chartArea.right) - left - GRID_WIDTH
    const height = Math.round(chartArea.bottom) - top - GRID_WIDTH
    if (width <= 0 || height <= 0) return
    ctx.save()
    ctx.strokeStyle = colors.value.grid
    ctx.lineWidth = GRID_WIDTH
    ctx.setLineDash(GRID_DASH)
    ctx.strokeRect(left + GRID_WIDTH / 2, top + GRID_WIDTH / 2, width, height)
    ctx.restore()
  }

  function labels({ color, format }: AxisLabels) {
    return {
      color: color ?? colors.value.text,
      font: { size: CHART_TICK_FONT_SIZE },
      padding: 8,
      ...(format && { callback: (value: number | string) => format(Number(value)) }),
    }
  }

  // Let Chart.js skip labels and their grid lines together on narrow plots.
  // Bar scales retain their outer half-bucket padding; grid.offset stays
  // false so each vertical guide crosses the labelled bucket's center.
  function timeAxis(options: AxisLabels = {}) {
    return {
      type: 'category' as const,
      ...guides(),
      ticks: {
        ...labels(options),
        autoSkip: true,
        autoSkipPadding: 16,
        maxRotation: 0,
        maxTicksLimit: 8,
      },
    }
  }

  function valueAxis(options: ValueAxisOptions = {}) {
    const position = options.position ?? 'left'
    return {
      type: 'linear' as const,
      position,
      ...guides(position === 'left'),
      ...(options.integer && {
        beginAtZero: true,
        bounds: 'data' as const,
        afterDataLimits: fitCountRange,
      }),
      ticks: { ...labels(options), count: VALUE_INTERVALS + 1 },
    }
  }

  function drawGuide(chart: Chart, direction: 'vertical' | 'horizontal', pixel: number) {
    const {
      ctx,
      chartArea: { left, top, right, bottom },
    } = chart
    const vertical = direction === 'vertical'
    if (
      !Number.isFinite(pixel) ||
      pixel < (vertical ? left : top) ||
      pixel > (vertical ? right : bottom)
    )
      return
    ctx.save()
    ctx.strokeStyle = colors.value.muted
    ctx.globalAlpha = 0.7
    ctx.lineWidth = 1
    ctx.setLineDash(vertical ? GRID_DASH : [6, 4])
    ctx.beginPath()
    ctx.moveTo(vertical ? pixel : left, vertical ? top : pixel)
    ctx.lineTo(vertical ? pixel : right, vertical ? bottom : pixel)
    ctx.stroke()
    ctx.restore()
  }

  function drawCrosshair(chart: Chart) {
    const active = chart.getActiveElements()[0]
    if (active) drawGuide(chart, 'vertical', active.element.x)
  }

  function drawAverageLine(chart: Chart, y: number) {
    drawGuide(chart, 'horizontal', y)
  }

  // Keep line markers unobstructed but draw over opaque stacked bars.
  const guidesPlugin = { id: 'trendGuides', beforeDraw: drawFrame }
  const linePlugins: Plugin<'line'>[] = [{ ...guidesPlugin, beforeDatasetsDraw: drawCrosshair }]
  const barPlugins: Plugin<'bar'>[] = [{ ...guidesPlugin, afterDatasetsDraw: drawCrosshair }]

  return { colors, isDark, timeAxis, valueAxis, linePlugins, barPlugins, drawAverageLine }
}
