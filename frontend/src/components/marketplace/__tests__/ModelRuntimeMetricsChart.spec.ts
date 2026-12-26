import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import { CHART_SERIES_COLORS } from '@/composables/useChartTheme'
import ModelRuntimeMetricsChart from '../ModelRuntimeMetricsChart.vue'

// ModelRuntimeMetricsChart.spec.ts checks the Chart.js configuration produced
// for normal, sparse and absent measurements on the same time axis.
vi.mock('vue-chartjs', () => ({
  Line: { name: 'Line', props: ['data', 'options', 'plugins'], render: () => null },
}))

describe('ModelRuntimeMetricsChart', () => {
  // Exercise the scriptable options using the same indices supplied by Chart.js.
  it('marks both adjacent segments and the tooltip without changing measurements', async () => {
    const i18n = createI18n({
      legacy: false,
      locale: 'en',
      messages: {
        en: {
          marketplace: {
            runtimeMetrics: {
              shortLabels: { ttft: 'TTFT', cache_hit_rate: 'Cache hit' },
              lowSamplePoint: 'Limited data',
            },
          },
        },
      },
    })
    const wrapper = mount(ModelRuntimeMetricsChart, {
      global: { plugins: [i18n] },
      props: {
        metric: 'cache_hit_rate',
        enabledMetrics: ['ttft', 'cache_hit_rate'],
        average: 94.4,
        granularity: 'hour',
        points: [
          { bucket: '00', avg_cache_hit_rate: 90, avg_ttft_ms: 500 },
          {
            bucket: '01',
            avg_cache_hit_rate: 25,
            avg_ttft_ms: 520,
            low_sample_metrics: ['cache_hit_rate'],
          },
          { bucket: '02', avg_cache_hit_rate: 95, avg_ttft_ms: 540 },
          { bucket: '03', avg_cache_hit_rate: 0, avg_ttft_ms: 550 },
          { bucket: '04' },
          { bucket: '05', avg_cache_hit_rate: 0, low_sample_metrics: ['cache_hit_rate'] },
          { bucket: '06' },
          { bucket: '07', avg_cache_hit_rate: 0 },
        ],
      },
    })
    const line = wrapper.getComponent({ name: 'Line' })
    const { x, y } = line.props('options').scales
    expect(x.grid).toMatchObject({ display: true, drawTicks: false, color: y.grid.color })
    expect(x.border.dash).toEqual(y.border.dash)
    expect(y.ticks.count).toBe(5)
    expect(x.ticks.callback(5, 1)).toBe('05')
    expect(line.props('plugins').map((plugin) => plugin.id)).toEqual([
      'trendGuides',
      'marketplaceMetricsAverage',
    ])
    const dataset = line.props('data').datasets[0]
    expect(dataset.borderColor).toBe(CHART_SERIES_COLORS.cacheHitRate)
    expect(dataset.fill).toBe(true)
    expect(dataset.backgroundColor).toBe(`${dataset.borderColor}20`)
    expect(dataset.data).toEqual([90, 25, 95, 0, null, 0, null, 0])
    expect(dataset.spanGaps).toBe(false)
    expect(dataset.clip).toBeGreaterThanOrEqual(
      dataset.pointHoverRadius + dataset.pointHoverBorderWidth / 2,
    )
    expect(dataset.pointRadius).toEqual([0, 3, 0, 0, 0, 3, 0, 3])
    // No line connects either isolated zero. The marker fill must still identify
    // which one has enough samples, even while the pointer is over it.
    for (const fills of [dataset.pointBackgroundColor, dataset.pointHoverBackgroundColor]) {
      expect(fills[7]).toBe(dataset.borderColor)
      expect(fills[5]).not.toBe(dataset.borderColor)
      expect(fills[5]).toBe(fills[1])
    }
    const dash = dataset.segment.borderDash
    expect(dash({ p0DataIndex: 0, p1DataIndex: 1 })).toEqual([4, 4])
    expect(dash({ p0DataIndex: 1, p1DataIndex: 2 })).toEqual([4, 4])
    expect(dash({ p0DataIndex: 2, p1DataIndex: 3 })).toBeUndefined()
    const footer = line.props('options').plugins.tooltip.callbacks.footer
    expect(footer([{ dataIndex: 1 }])).toBe('Limited data')
    expect(footer([{ dataIndex: 3 }])).toBe('')
    await wrapper.setProps({ metric: 'ttft' })
    const ttft = wrapper.getComponent({ name: 'Line' }).props('data').datasets[0]
    expect(ttft.borderColor).not.toBe(dataset.borderColor)
    expect(ttft.backgroundColor).toBe(`${ttft.borderColor}20`)
    expect(
      wrapper
        .getComponent({ name: 'Line' })
        .props('options')
        .plugins.tooltip.callbacks.footer([{ dataIndex: 1 }]),
    ).toBe('')
    wrapper.unmount()
  })
})
