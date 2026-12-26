import { CHART_LEGEND_FONT_SIZE } from '@/composables/useChartTheme'

// usageTrendStyle.ts shares area, line, legend and date-label styling across
// the usage and runtime charts.

// Match the alpha channel of the Chart.js fill in currentColor SVG previews.
const AREA_ALPHA = '20'
export const USAGE_AREA_OPACITY = Number.parseInt(AREA_ALPHA, 16) / 255

export function usageTrendArea(color: string, fill = true) {
  return { borderColor: color, backgroundColor: `${color}${AREA_ALPHA}`, fill }
}

// usageTrendLine uses the translucent area color for the point and legend
// interiors. Chart.js draws their outlines with the solid series color.
export function usageTrendLine(color: string, fill = true) {
  return {
    ...usageTrendArea(color, fill),
    tension: 0.3,
    pointRadius: 3,
    spanGaps: false,
  }
}

// usageTrendLegend positions series controls above the plot.
export function usageTrendLegend(text: string) {
  return {
    position: 'top' as const,
    labels: {
      color: text,
      usePointStyle: true,
      pointStyle: 'circle' as const,
      padding: 15,
      font: { size: CHART_LEGEND_FONT_SIZE },
    },
  }
}

// usageTrendLabel abbreviates calendar keys only for the horizontal axis.
// The original bucket remains available to the tooltip.
export function usageTrendLabel(value: string, granularity: 'hour' | 'day') {
  if (granularity === 'hour') {
    return value.match(/(?:T|\s)(\d{2}:\d{2})/)?.[1] || value
  }
  const match = value.match(/^(?:\d{4}[-/])?(\d{1,2})[-/](\d{1,2})/)
  if (!match) return value
  return `${match[1].padStart(2, '0')}-${match[2].padStart(2, '0')}`
}
