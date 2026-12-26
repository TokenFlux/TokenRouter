import { shallowRef } from 'vue'
import { useEventListener } from '@vueuse/core'
import { BarElement, type Chart, type Plugin } from 'chart.js'

// useUsageBarHover.ts links the active time bucket to the individual model
// under the pointer, keeping the breakdown stationary as the selection changes.

const PANEL_WIDTH = 320
const BAR_GAP = 12

// Prefer the right until the full panel no longer fits. A compact panel
// can use BAR_GAP pixels of the card's padding at the outer edge.
function panelPosition(chart: Chart<'bar'>, bar: BarElement) {
  const { width } = bar.getProps(['width'], true)
  const left = bar.x - width / 2
  const right = chart.width - bar.x - width / 2
  const openRight = right >= left || right >= PANEL_WIDTH + BAR_GAP
  const space = openRight ? right : left
  // Leave the adjacent bucket visible when space permits.
  const bucket = chart.chartArea.width / (chart.data.labels?.length || 1)
  const extra = Math.min(bucket, width * 2, Math.max(0, space - PANEL_WIDTH - BAR_GAP))
  const offset = chart.width - space + BAR_GAP + extra
  const canvasTop = chart.canvas.getBoundingClientRect().top
  const plotTop = canvasTop + chart.chartArea.top
  return {
    [openRight ? 'left' : 'right']: `${offset}px`,
    width: `${Math.min(PANEL_WIDTH, space)}px`,
    // Keep 8px clear of the sticky header and the bottom of the viewport.
    top: `max(${chart.chartArea.top}px, calc(var(--header-h) + 8px - ${canvasTop}px))`,
    transform: `translateY(min(0px, calc(100dvh - ${plotTop + 8}px - 100%)))`,
  }
}

interface BarHover {
  chart: Chart<'bar'>
  index: number
  datasetIndex?: number
  style: ReturnType<typeof panelPosition>
}

export function useUsageBarHover() {
  const hover = shallowRef<BarHover | null>(null)

  function clear(chart: Chart<'bar'>) {
    if (hover.value?.chart !== chart) return
    hover.value = null
    chart.setActiveElements([])
  }

  // Touch selections can outlive the pointer. Clear the shared time guide too.
  useEventListener(
    document,
    ['pointerdown', 'touchmove', 'scroll'],
    (event) => {
      const chart = hover.value?.chart
      if (!chart || event.target === chart.canvas) return
      clear(chart)
      chart.draw()
    },
    { capture: true, passive: true },
  )

  const plugin: Plugin<'bar'> = {
    id: 'usageBarHover',
    beforeUpdate: clear,
    afterDestroy(chart) {
      if (hover.value?.chart === chart) hover.value = null
    },
    afterEvent(chart, args) {
      const { x, y } = args.event
      const active = chart.getActiveElements()
      const first = active[0]
      if (
        !args.inChartArea ||
        x === null ||
        y === null ||
        !(first?.element instanceof BarElement)
      ) {
        if (hover.value) {
          clear(chart)
          args.changed = true
        }
        return
      }

      // Index mode keeps tiny columns discoverable from above the stack.
      // Only a hit on a painted segment should emphasize a particular model.
      const { index, element } = first
      const hit = active.find(
        ({ element, datasetIndex }) =>
          chart.data.datasets[datasetIndex].data[index] &&
          element instanceof BarElement &&
          element.inRange(x, y),
      )
      const previous = hover.value
      const sameBucket = previous?.chart === chart && previous.index === index
      if (sameBucket && previous.datasetIndex === hit?.datasetIndex) return
      hover.value = {
        chart,
        index,
        datasetIndex: hit?.datasetIndex,
        style: sameBucket ? previous.style : panelPosition(chart, element),
      }
      args.changed = true
    },
    // Keep the selected model at its original color across all time buckets.
    beforeDatasetDraw(chart, { index }) {
      const selected = hover.value?.datasetIndex
      chart.ctx.save()
      if (selected !== undefined && selected !== index) chart.ctx.globalAlpha = 0.5
    },
    afterDatasetDraw(chart) {
      chart.ctx.restore()
    },
  }

  return { hover, plugin }
}
