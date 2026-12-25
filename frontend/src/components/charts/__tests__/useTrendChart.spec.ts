import { BasicPlatform, Chart, registerables } from 'chart.js'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { useTrendChart } from '../useTrendChart'

// useTrendChart.spec.ts exercises Chart.js scale layout and the shared
// guide hooks without requiring a browser canvas in jsdom.

Chart.register(...registerables)
const charts: Chart<'bar' | 'line'>[] = []
afterEach(() => {
  for (const chart of charts.splice(0)) chart.destroy()
})

// Stop after the frame is painted. Chart.js resolves the bar offsets,
// visible stack totals, tick values and label skipping using the real scales.
function layout(width: number, peak: number, type: 'line' | 'bar' = 'bar') {
  const canvas = document.createElement('canvas')
  canvas.width = width
  canvas.height = 240
  const ctx = {
    canvas,
    measureText: (label: string) => ({ width: label.length * 6 }),
    save: vi.fn(),
    restore: vi.fn(),
    clearRect: vi.fn(),
    setTransform: vi.fn(),
    resetTransform: vi.fn(),
    setLineDash: vi.fn(),
    strokeRect: vi.fn(),
  }
  vi.spyOn(canvas, 'getContext').mockReturnValue(ctx as unknown as CanvasRenderingContext2D)
  const { timeAxis, valueAxis, linePlugins, barPlugins } = useTrendChart()
  const labels = Array.from({ length: 30 }, (_, i) => `12-${String(i + 1).padStart(2, '0')}`)
  const chart = new Chart(canvas, {
    type,
    platform: BasicPlatform,
    data: {
      labels,
      datasets: [{ data: [peak] }, { data: [1] }],
    },
    options: {
      responsive: false,
      plugins: { legend: { display: false } },
      scales: {
        x: { ...timeAxis(), stacked: true },
        y: { ...valueAxis({ integer: true }), stacked: true },
        y1: { ...valueAxis({ position: 'right' }), min: 0, max: 100 },
      },
    },
    plugins: [
      ...(type === 'line' ? linePlugins : barPlugins),
      { id: 'layoutOnly', beforeDraw: () => false },
    ],
  })
  charts.push(chart)
  return chart
}

describe('useTrendChart', () => {
  it.each(['line', 'bar'] as const)(
    'closes the %s frame even when the last date is skipped',
    (type) => {
      const { timeAxis, colors } = useTrendChart()
      const {
        ctx,
        chartArea,
        scales: { x },
      } = layout(720, 12, type)
      expect(x.ticks.at(-1)!.value).toBeLessThan(x.max)
      expect(ctx.strokeStyle).toBe(colors.value.grid)
      expect(ctx.setLineDash).toHaveBeenCalledWith(timeAxis().border.dash)
      expect(ctx.strokeRect).toHaveBeenCalledTimes(1)
      const [left, top, width, height] = vi.mocked(ctx.strokeRect).mock.calls[0]
      expect(left - 0.5).toBe(Math.round(chartArea.left))
      expect(top - 0.5).toBe(Math.round(chartArea.top))
      expect(left + width + 0.5).toBe(Math.round(chartArea.right))
      expect(top + height + 0.5).toBe(Math.round(chartArea.bottom))
      const lineWidth = (index: number) =>
        timeAxis().grid.lineWidth({
          chart: x.chart,
          scale: x,
          tick: x.ticks[index],
          index,
        })
      expect(lineWidth(0)).toBe(type === 'bar' ? 1 : 0)
      expect(lineWidth(x.ticks.length - 1)).toBe(1)
    },
  )

  it('uses four aligned intervals on both axes, including small counts and stacked peaks', () => {
    for (const peak of [1, 4, 164299]) {
      const { y, y1 } = layout(720, peak).scales
      expect(y.min).toBe(0)
      expect(y.max).toBeGreaterThanOrEqual(peak + 1)
      expect(y.ticks.map((tick) => tick.value)).toEqual([
        0,
        y.max / 4,
        y.max / 2,
        (3 * y.max) / 4,
        y.max,
      ])
      expect(y.ticks.every((tick) => Number.isInteger(tick.value))).toBe(true)
      expect(y1.ticks.map((tick) => tick.value)).toEqual([0, 25, 50, 75, 100])
      expect(y1.options.grid.display).toBe(false)
      for (const index of y.ticks.keys()) {
        expect(y1.getPixelForTick(index)).toBeCloseTo(y.getPixelForTick(index))
      }
    }
  })

  it('skips crowded dates but keeps the remaining grid lines on bucket centers', () => {
    const wide = layout(720, 5)
    const narrow = layout(250, 5)
    expect(wide.scales.x.ticks).toHaveLength(8)
    expect(narrow.scales.x.ticks.length).toBeLessThan(wide.scales.x.ticks.length)
    for (const {
      chartArea,
      scales: { x },
    } of [wide, narrow]) {
      expect(x.options.grid.offset).toBe(false)
      x.ticks.forEach((tick, index) => {
        const center = chartArea.left + (chartArea.width * (tick.value + 0.5)) / 30
        expect(x.getPixelForTick(index)).toBeCloseTo(center)
      })
    }
  })

  it('draws a single active guide and a distinct average, skipping invalid positions', () => {
    const { linePlugins, barPlugins, drawAverageLine } = useTrendChart()
    const ctx = {
      save: vi.fn(),
      restore: vi.fn(),
      beginPath: vi.fn(),
      setLineDash: vi.fn(),
      moveTo: vi.fn(),
      lineTo: vi.fn(),
      stroke: vi.fn(),
    }
    const active: { element: { x: number } }[] = []
    const chart = {
      chartArea: { left: 20, top: 10, right: 280, bottom: 150 },
      getActiveElements: () => active,
      ctx,
    } as unknown as Chart
    const hoverBar = () => barPlugins[0].afterDatasetsDraw!(chart as Chart<'bar'>, {}, {}, false)
    const hoverLine = () =>
      linePlugins[0].beforeDatasetsDraw!(chart as Chart<'line'>, { cancelable: true }, {})
    hoverBar()
    drawAverageLine(chart, NaN)
    drawAverageLine(chart, 151)
    expect(ctx.stroke).not.toHaveBeenCalled()
    active.push({ element: { x: 72 } }, { element: { x: 72 } })
    hoverBar()
    active[0].element.x = 125
    hoverLine()
    drawAverageLine(chart, 84)
    expect(ctx.moveTo.mock.calls).toEqual([
      [72, 10],
      [125, 10],
      [20, 84],
    ])
    expect(ctx.lineTo.mock.calls).toEqual([
      [72, 150],
      [125, 150],
      [280, 84],
    ])
    expect(ctx.setLineDash.mock.calls).toEqual([[[3, 3]], [[3, 3]], [[6, 4]]])
    expect(ctx.restore).toHaveBeenCalledTimes(3)
  })
})
