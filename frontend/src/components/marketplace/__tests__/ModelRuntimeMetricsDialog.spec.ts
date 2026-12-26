import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import ModelRuntimeMetricsDialog from '../ModelRuntimeMetricsDialog.vue'
import { clearRuntimeMetricsCache } from '../modelRuntimeMetrics'
import type { MarketplaceGroup, MarketplaceModel } from '@/api/marketplace.types'

// ModelRuntimeMetricsDialog.spec.ts tests on-demand loading, endpoint selection,
// enabled-metric filtering, preset switching, 90-day range validation, client
// cache reuse, low-sample notices, and sibling-group switching.

const getPublicMock = vi.fn()
const getAvailableMock = vi.fn()
const copyToClipboardMock = vi.fn()
const authState = {
  user: { id: 1 } as { id: number } | null,
}

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => authState,
}))

vi.mock('@/api/marketplace', () => ({
  getMarketplaceModelMetrics: (...args: unknown[]) => getPublicMock(...args),
  getAvailableMarketplaceModelMetrics: (...args: unknown[]) => getAvailableMock(...args),
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({ copied: { value: false }, copyToClipboard: copyToClipboardMock }),
}))

const i18n = createI18n({
  legacy: false,
  locale: 'en',
  messages: {
    en: {
      common: { refresh: 'Refresh', copy: 'Copy' },
      dates: { apply: 'Apply', cancel: 'Cancel', previousMonth: 'Prev', nextMonth: 'Next' },
      marketplace: {
        runtimeMetrics: {
          title: 'Runtime metrics',
          groupSwitchLabel: 'Group',
          preset24h: '24h',
          preset7d: '7d',
          preset30d: '30d',
          byHour: 'Hourly',
          byDay: 'Daily',
          average: 'Avg',
          trendLegend: 'Trend',
          averageLegend: 'Period average',
          noData: 'No recorded runtime metrics',
          expandTo7d: 'View last 7 days',
          expandTo30d: 'View last 30 days',
          loadFailed: 'Failed to load',
          lowSampleHint: 'Low sample warning',
          lowSampleLegend: 'Limited data',
          rangeTooLong: 'Range cannot exceed 90 days',
          footnote: 'Footnote',
          metrics: {
            ttft: 'TTFT',
            tps: 'TPS',
            cache_hit_rate: 'Cache hit rate',
            avg_duration: 'Average duration',
          },
          shortLabels: {
            ttft: 'TTFT',
            tps: 'TPS',
            cache_hit_rate: 'Cache hit',
            avg_duration: 'Duration',
          },
        },
      },
    },
  },
})

const sampleModel: MarketplaceModel = {
  id: 'claude-sonnet-4',
  display_name: 'Claude Sonnet 4',
  pricing: { price_status: 'unpriced' },
}

const sampleGroup: MarketplaceGroup = {
  id: 10,
  name: 'Standard Claude',
  description: '',
  display_brand: 'anthropic',
  sort_order: 1,
  rate_multiplier: 1,
  runtime_metrics: ['ttft', 'cache_hit_rate'],
  model_count: 1,
  models: [sampleModel],
}

const siblingGroup: MarketplaceGroup = {
  ...sampleGroup,
  id: 20,
  name: 'Premium Claude',
  runtime_metrics: ['tps'],
}

// mountDialog creates the dialog with stubbed modal shell and chart canvas so
// tests inspect request lifecycle and DOM states deterministically.
function mountDialog(overrides: Record<string, unknown> = {}) {
  return mount(ModelRuntimeMetricsDialog, {
    props: {
      show: true,
      isAuthenticated: false,
      group: sampleGroup,
      model: sampleModel,
      siblingGroups: [
        { group: sampleGroup, model: sampleModel },
        { group: siblingGroup, model: sampleModel },
      ],
      ...overrides,
    },
    global: {
      plugins: [i18n],
      stubs: {
        BaseDialog: {
          template:
            '<div v-if="show"><slot name="header-icon" /><slot name="subtitle" /><slot name="header-actions" /><slot /></div>',
          props: ['show', 'title', 'subtitle'],
        },
        DateRangePicker: {
          name: 'DateRangePicker',
          template: '<div data-testid="date-picker-stub" />',
          props: ['startDate', 'endDate'],
          emits: ['change'],
        },
        ModelRuntimeMetricsChart: {
          name: 'ModelRuntimeMetricsChart',
          template:
            '<div data-testid="chart-stub" :data-metric="metric" :data-average="average" />',
          props: ['metric', 'enabledMetrics', 'points', 'average', 'granularity'],
        },
        UsageSparkline: true,
        ModelIcon: true,
        ProviderIcon: true,
        IdBadge: true,
        Icon: true,
        Skeleton: true,
        ChartSkeleton: true,
      },
    },
  })
}

describe('ModelRuntimeMetricsDialog', () => {
  beforeEach(() => {
    clearRuntimeMetricsCache()
    getPublicMock.mockReset()
    getAvailableMock.mockReset()
    copyToClipboardMock.mockReset()
    authState.user = { id: 1 }
  })

  // Verifies closed dialogs trigger zero HTTP requests so opening the
  // marketplace never loads runtime metrics upfront.
  it('does not fetch when closed', async () => {
    mountDialog({ show: false })
    await flushPromises()
    expect(getPublicMock).not.toHaveBeenCalled()
    expect(getAvailableMock).not.toHaveBeenCalled()
  })

  // Verifies opening the dialog calls the public endpoint for guests, renders
  // only group-enabled metric cards, displays the low-sample notice, and reuses
  // the 60-second cache across reopenings until refresh is clicked.
  it('fetches enabled metrics on demand and reuses client cache', async () => {
    const today = new Date()
    const bucket = `${today.getFullYear()}-${String(today.getMonth() + 1).padStart(2, '0')}-${String(today.getDate()).padStart(2, '0')} ${String(today.getHours()).padStart(2, '0')}:00`
    getPublicMock.mockResolvedValue({
      group_id: 10,
      model: 'claude-sonnet-4',
      start_time: '2026-12-06T00:00:00Z',
      end_time: '2026-12-07T00:00:00Z',
      granularity: 'hour',
      timezone: 'UTC',
      enabled_metrics: ['ttft', 'cache_hit_rate'],
      low_sample: true,
      summary: { avg_ttft_ms: 520, avg_cache_hit_rate: 78.4 },
      points: [{ bucket, avg_ttft_ms: 520, avg_cache_hit_rate: 78.4 }],
    })

    const wrapper = mountDialog()
    await flushPromises()

    expect(getPublicMock).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-testid="runtime-metric-card-ttft"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="runtime-metric-card-cache_hit_rate"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="runtime-metric-card-tps"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="runtime-metrics-low-sample"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="model-id-copy"]').exists()).toBe(true)
    await wrapper.find('[data-testid="model-id-copy"]').trigger('click')
    expect(copyToClipboardMock).toHaveBeenCalledWith('claude-sonnet-4')
    expect(wrapper.find('[data-testid="runtime-metrics-group-switch"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="chart-stub"]').attributes('data-average')).toBe('520')

    // Clicking a sibling group pill emits selectGroup for in-place comparison.
    const activeGroup = wrapper.get('[data-testid="runtime-metrics-group-10"]')
    expect(activeGroup.classes()).toContain('choice-chip')
    expect(activeGroup.attributes('aria-pressed')).toBe('true')
    await wrapper.get('[data-testid="runtime-metrics-group-20"]').trigger('click')
    expect(wrapper.emitted('selectGroup')).toEqual([[20]])

    // Force refresh bypasses the client cache.
    await wrapper.find('[data-testid="runtime-metrics-refresh"]').trigger('click')
    await flushPromises()
    expect(getPublicMock).toHaveBeenCalledTimes(2)
  })

  // A single sparse cache bucket must not affect another metric or the
  // independently weighted summary. A measured zero remains selectable.
  it('scopes sample hints to the selected metric and range', async () => {
    getPublicMock.mockImplementation((_id, params) => ({
      enabled_metrics: ['ttft', 'cache_hit_rate'],
      low_sample: false,
      summary: { avg_ttft_ms: 520, avg_cache_hit_rate: 94.4, low_sample_metrics: ['ttft'] },
      points: [
        {
          bucket: params.start_time.slice(0, 13).replace('T', ' ') + ':00',
          avg_ttft_ms: 520,
          avg_cache_hit_rate: 0,
          low_sample_metrics: ['cache_hit_rate'],
        },
      ],
    }))
    const wrapper = mountDialog()
    await flushPromises()
    const legend = '[data-testid="runtime-metrics-low-sample-legend"]'
    const hint = '[data-testid="runtime-metrics-low-sample"]'
    expect(wrapper.find(legend).exists()).toBe(false)
    expect(wrapper.find(hint).exists()).toBe(true)
    const ttft = wrapper.get('[data-testid="runtime-metric-card-ttft"]')
    const cache = wrapper.get('[data-testid="runtime-metric-card-cache_hit_rate"]')
    expect(ttft.classes()).toContain('choice-card-selected')
    await cache.trigger('click')
    expect(ttft.classes()).not.toContain('choice-card-selected')
    expect(cache.classes()).toContain('choice-card-selected')
    expect(cache.get('.choice-sparkline').element.style.color).toBe('')
    expect(wrapper.get(legend).text()).toBe('Limited data')
    expect(wrapper.find(hint).exists()).toBe(false)
    expect(wrapper.get('[data-testid="chart-stub"]').attributes('data-average')).toBe('94.4')
  })

  // A failed manual refresh must not leave stale annotations on the error
  // panel or restore the failed snapshot from the cache on the next open.
  it('drops the chart legend and sample warning after refresh fails and reloads on reopen', async () => {
    getPublicMock.mockImplementation((_id, params) => ({
      enabled_metrics: ['ttft'],
      low_sample: true,
      summary: { avg_ttft_ms: 520, low_sample_metrics: ['ttft'] },
      points: [
        {
          bucket: params.start_time.slice(0, 13).replace('T', ' ') + ':00',
          avg_ttft_ms: 520,
          low_sample_metrics: ['ttft'],
        },
      ],
    }))
    const wrapper = mountDialog()
    await flushPromises()
    const legend = '[data-testid="runtime-metrics-low-sample-legend"]'
    const hint = '[data-testid="runtime-metrics-low-sample"]'
    expect(wrapper.find(legend).exists()).toBe(true)
    expect(wrapper.find(hint).exists()).toBe(true)
    getPublicMock.mockRejectedValueOnce(new Error('Unavailable'))
    await wrapper.get('[data-testid="runtime-metrics-refresh"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="runtime-metrics-error"]').text()).toContain('Unavailable')
    expect(wrapper.find(legend).exists()).toBe(false)
    expect(wrapper.find(hint).exists()).toBe(false)
    expect(wrapper.text()).not.toContain('Period average')
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect(getPublicMock).toHaveBeenCalledTimes(3)
    expect(wrapper.find(legend).exists()).toBe(true)
    expect(wrapper.find(hint).exists()).toBe(true)
  })

  // Verifies authenticated users query the personal available metrics endpoint
  // and custom ranges exceeding 90 days surface a warning without querying.
  it('uses personal endpoint for authenticated users and rejects >90d custom range', async () => {
    getAvailableMock.mockResolvedValue({
      group_id: 10,
      model: 'claude-sonnet-4',
      start_time: '2026-12-06T00:00:00Z',
      end_time: '2026-12-07T00:00:00Z',
      granularity: 'hour',
      timezone: 'UTC',
      enabled_metrics: ['ttft'],
      low_sample: false,
      summary: {},
      points: [],
    })

    const wrapper = mountDialog({ isAuthenticated: true })
    await flushPromises()

    expect(getAvailableMock).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-testid="runtime-metrics-empty"]').exists()).toBe(true)

    const picker = wrapper.findComponent({ name: 'DateRangePicker' })
    picker.vm.$emit('change', { startDate: '2026-01-01', endDate: '2026-06-01' })
    await flushPromises()

    expect(wrapper.find('[data-testid="runtime-metrics-range-warning"]').exists()).toBe(true)
    expect(getAvailableMock).toHaveBeenCalledTimes(1)
  })

  // Isolates authenticated runtime metrics cache entries by userId so switching
  // accounts after unmounting never serves user A's cached metrics to user B.
  it('isolates authenticated metrics cache entries per userId', async () => {
    getAvailableMock
      .mockResolvedValueOnce({
        group_id: 10,
        model: 'claude-sonnet-4',
        enabled_metrics: ['ttft'],
        low_sample: false,
        summary: { avg_ttft_ms: 111 },
        points: [],
      })
      .mockResolvedValueOnce({
        group_id: 10,
        model: 'claude-sonnet-4',
        enabled_metrics: ['ttft'],
        low_sample: false,
        summary: { avg_ttft_ms: 222 },
        points: [],
      })

    authState.user = { id: 10 }
    const first = mountDialog({ isAuthenticated: true })
    await flushPromises()
    expect(getAvailableMock).toHaveBeenCalledTimes(1)
    first.unmount()

    authState.user = { id: 20 }
    const second = mountDialog({ isAuthenticated: true })
    await flushPromises()
    expect(getAvailableMock).toHaveBeenCalledTimes(2)
    second.unmount()
  })
})
