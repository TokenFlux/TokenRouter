import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import UsagePerformanceCharts from '../UsagePerformanceCharts.vue'
import { setThemeMode } from '@/composables/useTheme'
import type { PerformanceTrendPoint } from '@/api/admin/usage'

// UsagePerformanceCharts.spec.ts verifies sparse local buckets, sample labels,
// independent empty states and responsive chart settings without a canvas.
vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, args?: { count: number }) => (args ? String(args.count) : key),
  }),
}))

vi.mock('vue-chartjs', () => ({
  Line: { name: 'Line', props: ['data', 'options'], template: '<div />' },
}))

const first: PerformanceTrendPoint = {
  bucket: '2026-01-01 23:00',
  avg_ttft_ms: 0,
  ttft_sample_count: 3,
  avg_duration_ms: 2300,
  duration_sample_count: 5,
  avg_tps: 21,
  tps_sample_count: 2,
}

const mountCharts = (points: PerformanceTrendPoint[]) =>
  mount(UsagePerformanceCharts, {
    props: {
      points,
      loading: false,
      failed: false,
      startDate: '2026-01-01T23:20:00',
      endDate: '2026-01-02T02:00:00',
      granularity: 'hour',
    },
    global: { stubs: { ChartSkeleton: true, EmptyState: true } },
  })

describe('UsagePerformanceCharts', () => {
  it('aligns both cards, preserves measured zero and reports the correct denominators', async () => {
    setThemeMode('light')
    const wrapper = mountCharts([first, { ...first, bucket: '2026-01-02 01:00' }])
    const [latency, speed] = wrapper.findAllComponents({ name: 'Line' })
    const data = latency.props('data')
    expect(data.labels).toEqual(['23:00', '00:00', '01:00'])
    expect(data.datasets[0].data).toEqual([0, null, 0])
    expect(data.datasets[1].data).toEqual([2300, null, 2300])
    expect(speed.props('data').datasets[0].data).toEqual([21, null, 21])
    for (const series of [...data.datasets, ...speed.props('data').datasets]) {
      expect(series).toMatchObject({
        spanGaps: false,
        pointRadius: 3,
        tension: 0.3,
        fill: true,
        backgroundColor: `${series.borderColor}20`,
      })
    }
    expect(latency.props('options').scales.x.ticks.maxRotation).toBe(0)
    expect(latency.get('div').element.parentElement?.classList.contains('h-52')).toBe(true)
    const options = latency.props('options')
    expect(Object.keys(options.scales)).toEqual(['x', 'y'])
    const tooltip = options.plugins.tooltip.callbacks
    expect(tooltip.title([{ dataIndex: 2 }])).toBe('2026-01-02 01:00')
    expect(tooltip.label({ dataIndex: 0, datasetIndex: 0, raw: 0 })).toContain('0 ms · 3')
    expect(tooltip.label({ dataIndex: 0, datasetIndex: 1, raw: 2300 })).toContain('2.30 s · 5')
    expect(
      speed
        .props('options')
        .plugins.tooltip.callbacks.label({ dataIndex: 0, datasetIndex: 0, raw: 21 }),
    ).toContain('21.0 tok/s · 2')
    setThemeMode('dark')
    await nextTick()
    expect(latency.props('options').scales.y.grid.color).not.toBe(options.scales.y.grid.color)
    setThemeMode('light')
    wrapper.unmount()
  })

  it('keeps an isolated daily duration visible without streaming samples', async () => {
    const wrapper = mountCharts([])
    await wrapper.setProps({ loading: true })
    expect(wrapper.findAllComponents({ name: 'ChartSkeleton' })).toHaveLength(2)
    await wrapper.setProps({
      loading: false,
      startDate: '2026-01-01',
      endDate: '2026-01-02',
      granularity: 'day',
      points: [
        {
          ...first,
          bucket: '2026-01-02',
          avg_ttft_ms: null,
          avg_tps: null,
          ttft_sample_count: 0,
          tps_sample_count: 0,
        },
      ],
    })
    const lines = wrapper.findAllComponents({ name: 'Line' })
    expect(lines).toHaveLength(1)
    expect(lines[0].props('options').scales.x.ticks).toMatchObject({
      maxRotation: 0,
      autoSkip: true,
      maxTicksLimit: 8,
    })
    expect(lines[0].props('data').datasets[1].data).toEqual([null, 2300])
    expect(wrapper.getComponent({ name: 'EmptyState' }).props('title')).toBe(
      'admin.dashboard.noDataAvailable',
    )
    await wrapper.setProps({ failed: true })
    expect(
      wrapper.findAllComponents({ name: 'EmptyState' }).map((state) => state.props('title')),
    ).toEqual(['usage.performanceTrendFailed', 'usage.performanceTrendFailed'])
    wrapper.unmount()
  })
})
