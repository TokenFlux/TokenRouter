import { mount, flushPromises } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import type { OpsDashboardOverview } from '@/api/admin/ops.types'
import zh from '@/i18n/locales/zh'
import OpsDashboardHeader from '../OpsDashboardHeader.vue'
import OpsDashboardSkeleton from '../OpsDashboardSkeleton.vue'
import OpsOverviewGrid from '../OpsOverviewGrid.vue'

// OpsDashboardHeader.spec.ts verifies the overview layout during loading and
// after data arrives, plus rate units, latency values and drilldown actions.
vi.mock('@/stores/adminSettings', () => ({
  useAdminSettingsStore: () => ({ opsRealtimeMonitoringEnabled: true }),
}))
vi.mock('@/api/admin/ops', () => ({
  opsAPI: {
    getRealtimeTrafficSummary: async () => ({
      summary: {
        qps: { current: 1, peak: 2, avg: 0.5 },
        tps: { current: 10, peak: null, avg: 0 },
      },
    }),
  },
}))

// Distinct percentile values catch swapped, missing and zeroed measurements.
const overview = {
  qps: { current: 1 },
  health_score: 95,
  duration: {
    p99_ms: 12345,
    p95_ms: 10345,
    p90_ms: 5720,
    p50_ms: 3520,
    avg_ms: 3924,
    max_ms: 120000,
  },
  ttft: { p99_ms: 841, p95_ms: 512, p90_ms: 450, p50_ms: 0, avg_ms: 224, max_ms: null },
} as OpsDashboardOverview

const global = {
  plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh } })],
  stubs: { Icon: true, HelpTooltip: true, BaseDialog: true, FilterDropdown: true },
}

describe('OpsDashboardHeader', () => {
  it('keeps the automatic refresh indicator independent of a pending request', async () => {
    const wrapper = mount(OpsDashboardHeader, {
      global,
      props: {
        overview,
        platform: '',
        groupId: null,
        timeRange: '1h',
        loading: false,
        lastUpdated: null,
      },
    })
    const refresh = wrapper.get(`button[aria-label="${zh.common.refresh}"]`)
    expect(refresh.classes()).not.toContain('btn-auto-refresh-active')
    await wrapper.setProps({ autoRefreshEnabled: true, autoRefreshCountdown: 10, loading: true })
    expect(refresh.classes()).toContain('btn-auto-refresh-active')
    await wrapper.setProps({ autoRefreshEnabled: false })
    expect(refresh.classes()).not.toContain('btn-auto-refresh-active')
    wrapper.unmount()
  })

  // Both states share one layout, independent of the current traffic level.
  it('keeps four metric slots and seven resource slots from loading to idle', () => {
    const skeleton = mount(OpsDashboardSkeleton, { global })
    const header = mount(OpsDashboardHeader, {
      global,
      props: {
        overview: { ...overview, qps: { current: 0, avg: 0, peak: 0 } },
        platform: '',
        groupId: null,
        timeRange: '1h',
        loading: false,
        lastUpdated: null,
      },
    })
    for (const wrapper of [skeleton, header]) {
      const grid = wrapper.getComponent(OpsOverviewGrid)
      expect(grid.findAll('.overview-metrics > div')).toHaveLength(4)
      expect(grid.findAll('.overview-resources > div')).toHaveLength(7)
    }
    expect(header.get('.overview-health').text()).toContain('待机')
    skeleton.unmount()
    header.unmount()
  })

  // Traffic and timings use distinct axes. Both timing rows must
  // preserve their own details action even when a value is unavailable.
  it('keeps rate columns, latency values and details paired with their labels', async () => {
    const wrapper = mount(OpsDashboardHeader, {
      global,
      props: {
        overview,
        platform: '',
        groupId: null,
        timeRange: '1h',
        loading: false,
        lastUpdated: null,
      },
    })
    await flushPromises()
    const rows = wrapper
      .findAll('.overview-live tr')
      .map((row) => row.findAll('th,td').map((cell) => cell.text()))
    expect(wrapper.get('.overview-health').text()).toContain('95')
    expect(wrapper.get('.overview-live').text()).not.toContain('健康状况')
    const windows = wrapper.findAll('.overview-live button')
    expect(windows.map((button) => button.text())).toEqual(['1m', '5m', '30m', '1h'])
    expect(windows[1].attributes('aria-pressed')).toBe('true')
    await windows[2].trigger('click')
    expect(windows[2].attributes('aria-pressed')).toBe('true')
    await wrapper.setProps({ timeRange: '5m' })
    expect(wrapper.findAll('.overview-live button')).toHaveLength(2)
    expect(windows[1].attributes('aria-pressed')).toBe('true')
    expect(rows[0].slice(1)).toEqual(['当前', '峰值', '平均'])
    expect(rows.slice(1)).toEqual([
      ['QPS', '1.0', '2.0', '0.5'],
      ['TPS', '10.0', '-', '0.0'],
    ])
    const timings = wrapper.findAll('.overview-latency tr')
    expect(timings.map((row) => row.findAll('th,td').map((cell) => cell.text()))).toEqual([
      [zh.admin.ops.timing, 'P99', 'P95', 'P90', 'P50', '平均', '最大'],
      ['请求时长', '12345', '10345', '5720', '3520', '3924', '120000'],
      ['TTFT', '841', '512', '450', '0', '224', '–'],
    ])
    await timings[1].get('button').trigger('click')
    await timings[2].get('button').trigger('click')
    expect(wrapper.emitted('openRequestDetails')).toEqual([
      [{ title: zh.admin.ops.latencyDuration, sort: 'duration_desc' }],
      [{ title: zh.admin.ops.ttftLabel, sort: 'duration_desc' }],
    ])
    wrapper.unmount()
  })

  // The final minute may be quiet even when the selected period contains
  // traffic. Surface breaches ahead of warnings and keep drilldowns separate.
  it('prioritizes actionable findings and routes each headline to its own records', async () => {
    const wrapper = mount(OpsDashboardHeader, {
      global,
      props: {
        overview: {
          ...overview,
          request_count_total: 100,
          request_count_sla: 100,
          sla: 0.99,
          qps: { current: 0, avg: 1, peak: 3 },
        },
        thresholds: { sla_percent_min: 99.5, ttft_p99_ms_max: 1000 },
        platform: '',
        groupId: null,
        timeRange: '1h',
        loading: false,
        lastUpdated: null,
      },
    })
    await flushPromises()
    const status = wrapper.get('.overview-health')
    expect(status.text()).toContain('2 项指标需关注')
    expect(status.text()).not.toContain('待机')
    const findings = status.findAll('li')
    expect(findings[0].text()).toContain('SLA')
    expect(findings[1].text()).toContain('841 ms')
    const metrics = wrapper.get('.overview-metrics')
    expect(metrics.text()).toContain('99.5%')
    for (const metric of ['请求数', 'SLA', '请求错误率', '上游错误率']) {
      await metrics.get(`button[aria-label="查看${metric}明细"]`).trigger('click')
    }
    expect(wrapper.emitted('openRequestDetails')).toEqual([
      [{ title: zh.admin.ops.requestDetails.title }],
      [{ title: zh.admin.ops.requestDetails.title, kind: 'error', sla_only: true }],
    ])
    expect(wrapper.emitted('openErrorDetails')).toEqual([['request'], ['upstream']])
    await wrapper.setProps({ fullscreen: true })
    expect(metrics.find('button').exists()).toBe(false)
    wrapper.unmount()
  })
})
