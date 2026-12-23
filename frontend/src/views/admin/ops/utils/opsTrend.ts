import { CHART_LEGEND_FONT_SIZE } from '@/composables/useChartTheme'

// opsTrend.ts keeps the three operational line charts and their legend keys
// consistent. Solid, unfilled series retain their own colors at crossings.
export function trendSeries(label: string, data: number[], color: string) {
  return {
    label,
    data,
    borderColor: color,
    backgroundColor: color,
    borderWidth: 1.5,
    fill: false,
    cubicInterpolationMode: 'monotone' as const,
    pointRadius: data.length === 1 ? 2 : 0,
    pointHoverRadius: 3,
    pointHitRadius: 10,
  }
}

// The native legend retains Chart.js series toggling and uses a short sample
// of the actual stroke rather than a large hollow point.
export function trendLegend(color: string) {
  return {
    position: 'top' as const,
    align: 'end' as const,
    labels: {
      color,
      usePointStyle: true,
      pointStyle: 'line' as const,
      pointStyleWidth: 14,
      padding: 12,
      font: { size: CHART_LEGEND_FONT_SIZE },
    },
  }
}
