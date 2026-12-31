import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'

import { defineComponent, h, onMounted } from 'vue'
import { BarElement } from 'chart.js'
import { mockMotionEnvironment } from '@/__tests__/helpers/motion'
import UserDashboardUsageChart from '../UserDashboardUsageChart.vue'
import UserDashboardUsageToolbar from '../UserDashboardUsageToolbar.vue'
import { provideUsageChartState } from '../usageChartState'
import FilterOptions from '@/components/common/FilterOptions.vue'
import DateRangePicker from '@/components/common/DateRangePicker.vue'
import { Bar, Line } from 'vue-chartjs'
import type { TrendDataPoint } from '@/api/usage.types'
import { keysAPI } from '@/api/keys'
import { userGroupsAPI } from '@/api/groups'
import { teamAPI } from '@/api/team'
import { usageAPI } from '@/api/usage'
import { formatDayKey } from '../usageChartData'
import { setThemeMode } from '@/composables/useTheme'
import { CHART_OTHER_COLOR, CHART_SERIES_COLORS } from '@/composables/useChartTheme'
import { MODEL_STACK_COLORS } from '../metricTones'

// UserDashboardUsageChart.spec.ts mounts the production usage toolbar, chart, and model
// ranking inside a shared dashboard-state provider. API responses and chart drawing are
// controlled while selection, filtering, persistence, metric formatting, and emitted refresh
// actions run through the actual components.

// The chart stub accepts the produced data and options so assertions inspect configuration passed by the actual component.
vi.mock('vue-chartjs', () => ({
  Bar: {
    name: 'Bar',
    props: ['data', 'options', 'plugins'],
    render: () => null,
  },
  Line: {
    name: 'Line',
    props: ['data', 'options', 'plugins'],
    render: () => null,
  },
}))

enableAutoUnmount(afterEach)

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
      locale: { value: 'en' },
    }),
  }
})

vi.mock('@/composables/useBalanceDisplay', () => ({
  useBalanceDisplay: () => ({
    formatBalanceAmount: (value: number) => String(value),
  }),
}))

vi.mock('@/api/usage', () => ({
  usageAPI: {
    getDashboardTrend: vi.fn(),
    getDashboardModels: vi.fn(),
  },
}))

vi.mock('@/api/keys', () => ({
  keysAPI: {
    list: vi.fn().mockResolvedValue({ items: [{ id: 7, name: 'personal-key' }] }),
  },
}))

vi.mock('@/api/groups', () => ({
  userGroupsAPI: {
    getAvailable: vi.fn().mockResolvedValue([{ id: 3, name: 'Claude' }]),
  },
}))

vi.mock('@/api/team', () => ({
  teamAPI: {
    current: vi.fn().mockRejectedValue({ reason: 'TEAM_NOT_FOUND' }),
    keys: vi.fn(),
  },
}))

// trendOf expands abbreviated request observations into complete zero-default trend records
// for chart scenarios. Callers override date, request count, and optional charged cost while
// the remaining token categories stay deterministic.
const trendOf = (
  points: Array<Pick<TrendDataPoint, 'date' | 'requests'> & Partial<TrendDataPoint>>,
) => ({
  trend: points.map((item) => ({
    input_tokens: 0,
    output_tokens: 0,
    cache_creation_tokens: 0,
    cache_read_tokens: 0,
    total_tokens: 0,
    cost: 0,
    actual_cost: 0,
    ...item,
  })),
  start_date: '',
  end_date: '',
  granularity: 'day',
})

// DashboardHarness shares one usage controller between the production toolbar and chart,
// starts its initial loads, and forwards page-refresh events for assertions.
const DashboardHarness = defineComponent({
  props: { refreshing: { type: Boolean, default: false } },
  emits: ['refresh'],
  // setup provides dashboard state and renders the toolbar with the usage chart. Mount
  // loading runs through the real controller while the test API mocks supply the resulting
  // observations.
  setup(props, { emit, expose }) {
    const state = provideUsageChartState()
    expose({ load: state.load })
    onMounted(() => {
      void state.load()
      void state.loadFilterOptions()
    })
    return () =>
      h('div', [
        h(UserDashboardUsageToolbar, {
          refreshing: props.refreshing,
          onRefresh: () => emit('refresh'),
        }),
        h(UserDashboardUsageChart),
      ])
  },
})

// mountChart renders the dashboard harness with inspectable chart and selection stubs. It
// drains initial API promises before returning the wrapper for interactions; enableAutoUnmount
// registers disposal after each case so the harness releases its component resources.
const mountChart = async () => {
  const wrapper = mount(DashboardHarness, {
    global: {
      stubs: {
        Bar: true,
        Line: true,
        DateRangePicker: true,
        FilterOptions: true,
        // Render filter-panel slot content directly so each option list remains inspectable in component assertions.
        FilterDropdown: { template: '<div><slot /></div>' },
        RouterLink: { template: '<a><slot /></a>' },
        ModelIcon: true,
      },
    },
  })
  await flushPromises()
  return wrapper
}

// Lay out a stack using real Chart.js hit boxes, one pixel per unit from
// the baseline at 200. Index mode returns every layer, even at zero height.
function barPointer(wrapper: Awaited<ReturnType<typeof mountChart>>, width = 760) {
  const bar = wrapper.getComponent(Bar)
  const plugin = bar.props('plugins').find((item) => item.id === 'usageBarHover')
  const chart = {
    width,
    chartArea: { width, top: 12 },
    canvas: document.createElement('canvas'),
    get data() {
      return bar.props('data')
    },
    getActiveElements: vi.fn(),
    setActiveElements: vi.fn(),
    draw: vi.fn(),
  }
  async function move(x: number, y: number, index = 0) {
    let bottom = 200
    chart.getActiveElements.mockReturnValue(
      chart.data.datasets.map(({ data }, datasetIndex) => {
        const base = bottom
        bottom -= data[index]
        const element = new BarElement({ x, width: 20, base, y: bottom })
        return { element, index, datasetIndex }
      }),
    )
    const args = { event: { x, y }, inChartArea: y >= chart.chartArea.top, changed: false }
    plugin.afterEvent(chart, args)
    await wrapper.vm.$nextTick()
    return args.changed
  }
  return { chart, move }
}

describe('UserDashboardUsageChart', () => {
  beforeEach(() => {
    localStorage.clear()
    vi.mocked(usageAPI.getDashboardTrend).mockReset()
    vi.mocked(usageAPI.getDashboardModels).mockReset()
    vi.mocked(usageAPI.getDashboardModels).mockResolvedValue({
      models: [{ model: 'claude-opus', requests: 1 } as any],
      start_date: '',
      end_date: '',
    })
  })

  afterEach(() => {
    setThemeMode('light')
    vi.useRealTimers()
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  // The default dashboard load returns current and prior request totals. The test protects
  // hourly queries from local midnight, displayed aggregate change, undefined cost
  // comparison, and the picker's matching endpoints for today.
  it('loads today and the previous period by default with totals and comparisons', async () => {
    const today = formatDayKey(new Date())
    vi.mocked(usageAPI.getDashboardTrend)
      .mockResolvedValueOnce(trendOf([{ date: `${today} 00:00`, requests: 30 }]) as any)
      .mockResolvedValueOnce(trendOf([{ date: '2000-01-01', requests: 20 }]) as any)

    const wrapper = await mountChart()

    expect(usageAPI.getDashboardTrend).toHaveBeenCalledTimes(2)
    const tomorrow = new Date()
    tomorrow.setDate(tomorrow.getDate() + 1)
    expect(vi.mocked(usageAPI.getDashboardTrend).mock.calls[0][0]).toMatchObject({
      start_date: `${today}T00:00:00`,
      end_date: `${formatDayKey(tomorrow)}T00:00:00`,
      granularity: 'hour',
      include_model_breakdown: true,
    })
    expect(vi.mocked(usageAPI.getDashboardTrend).mock.calls[1][0]).not.toHaveProperty(
      'include_model_breakdown',
    )
    expect(wrapper.get('[data-testid="usage-metric-requests"]').text()).toContain('30')
    expect(wrapper.get('[data-testid="usage-delta-requests"]').text()).toContain('+50%')
    expect(wrapper.get('[data-testid="usage-delta-cost"]').text()).toContain(
      'dashboard.usageChart.noPrevious',
    )
    // Inclusive picker dates name today at both endpoints despite the API's exclusive end.
    const picker = wrapper.findComponent(DateRangePicker)
    expect(picker.props('startDate')).toBe(today)
    expect(picker.props('endDate')).toBe(today)
  })

  // The selected interval returns no usage in either period. The test protects the chart
  // empty state after loading completes rather than rendering meaningless lines.
  it('所选范围没有用量时显示空状态', async () => {
    vi.mocked(usageAPI.getDashboardTrend).mockResolvedValue(trendOf([]) as any)
    const wrapper = await mountChart()
    expect(wrapper.find('[data-testid="usage-chart-empty"]').exists()).toBe(true)
  })

  // The user selects cost and the picker's last-twenty-four-hours shortcut. The test
  // protects hourly queries and saved metric and preset preferences for the next visit.
  it('日期选择器选近 24 小时后按小时重新取数，并记住指标与范围', async () => {
    vi.mocked(usageAPI.getDashboardTrend).mockResolvedValue(trendOf([]) as any)
    const wrapper = await mountChart()

    await wrapper.get('[data-testid="usage-metric-cost"]').trigger('click')
    wrapper
      .findComponent(DateRangePicker)
      .vm.$emit('change', { startDate: '2000-01-01', endDate: '2000-01-02', preset: 'last24Hours' })
    await flushPromises()

    const lastCall = vi.mocked(usageAPI.getDashboardTrend).mock.calls.at(-2)?.[0]
    expect(lastCall).toMatchObject({ granularity: 'hour' })
    expect(wrapper.get('[data-testid="usage-metric-cost"]').attributes('aria-selected')).toBe(
      'true',
    )
    expect(wrapper.get('[data-testid="usage-metric-cost"]').classes()).toContain(
      'choice-card-selected',
    )
    expect(wrapper.get('[data-testid="usage-sparkline-cost"]').classes()).toContain(
      'choice-sparkline',
    )
    expect(wrapper.get('[data-testid="usage-metric-tokens"]').classes()).not.toContain(
      'choice-card-selected',
    )
    expect(JSON.parse(localStorage.getItem('dashboard-usage-chart') || '{}')).toEqual({
      metric: 'cost',
      range: '24h',
    })
  })

  it('shades the area below each of the four card previews', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date(2026, 0, 15, 13, 30))
    vi.mocked(usageAPI.getDashboardTrend).mockResolvedValue(
      trendOf([
        {
          date: '2026-01-15 00:00',
          requests: 2,
          input_tokens: 20,
          total_tokens: 20,
          actual_cost: 1,
        },
        {
          date: '2026-01-15 01:00',
          requests: 4,
          input_tokens: 30,
          cache_read_tokens: 10,
          total_tokens: 40,
          actual_cost: 2,
        },
      ]),
    )
    const wrapper = await mountChart()
    const sparklines = wrapper.findAll('[data-testid^="usage-sparkline-"]')
    expect(sparklines).toHaveLength(4)
    for (const sparkline of sparklines) {
      expect(sparkline.get('path[fill="currentColor"]').attributes('fill-opacity')).toBeDefined()
      expect(sparkline.get('path[fill="none"]').attributes('stroke')).toBe('currentColor')
    }
  })

  // Usage filters expose personal keys, models, groups, and transport choices. The test
  // protects their option sources and verifies filtered trend and ranking requests while
  // model candidates remain range-wide.
  it('筛选条件与使用记录页一致，选择后按筛选重新取数', async () => {
    vi.mocked(usageAPI.getDashboardTrend).mockResolvedValue(trendOf([]) as any)
    const wrapper = await mountChart()

    const filterOptions = wrapper.findAllComponents(FilterOptions)
    expect(filterOptions).toHaveLength(7)
    const [keyFilter, modelFilter, groupFilter, typeFilter] = filterOptions
    expect(keyFilter.props('options')).toEqual([
      { value: null, label: 'usage.allApiKeys' },
      { value: 7, label: 'personal-key' },
    ])
    expect(modelFilter.props('options')).toEqual([
      { value: null, label: 'admin.usage.allModels' },
      { value: 'claude-opus', label: 'claude-opus' },
    ])
    expect(groupFilter.props('options')).toEqual([
      { value: null, label: 'admin.usage.allGroups' },
      { value: 3, label: 'Claude' },
    ])

    vi.mocked(usageAPI.getDashboardTrend).mockClear()
    groupFilter.vm.$emit('update:modelValue', 3)
    typeFilter.vm.$emit('update:modelValue', 'sync')
    typeFilter.vm.$emit('change', 'sync', null)
    await flushPromises()

    const calls = vi.mocked(usageAPI.getDashboardTrend).mock.calls.map((call) => call[0])
    expect(calls).toHaveLength(2)
    expect(calls[0]).toMatchObject({ group_id: 3, request_type: 'sync', stream: false })
    expect(calls[0]).not.toHaveProperty('model')
    // Ranking requests follow selected filters while model candidates retain the unfiltered range result.
    const modelCalls = vi.mocked(usageAPI.getDashboardModels).mock.calls
    expect(modelCalls).toHaveLength(2)
    expect(modelCalls[1][0]).toMatchObject({ group_id: 3, request_type: 'sync' })
    expect(modelFilter.props('options')).toHaveLength(2)
  })

  // No usage filters are active during initial loading. The test protects reuse of one
  // model-statistics request for both the ranking and available model choices.
  it('没有筛选条件时，模型排行与模型候选共用一次请求', async () => {
    vi.mocked(usageAPI.getDashboardTrend).mockResolvedValue(trendOf([]) as any)
    await mountChart()
    expect(usageAPI.getDashboardModels).toHaveBeenCalledTimes(1)
    expect(vi.mocked(usageAPI.getDashboardModels).mock.calls[0][0]).not.toHaveProperty('group_id')
  })

  // The heading refresh action delegates work to the dashboard page. The test protects its
  // emitted event and disabled state while the page reports a refresh in progress.
  it('工具栏刷新按钮通知页面刷新，刷新中禁用', async () => {
    vi.mocked(usageAPI.getDashboardTrend).mockResolvedValue(trendOf([]) as any)
    const wrapper = await mountChart()
    const button = wrapper.get('[data-testid="usage-refresh"]')
    await button.trigger('click')
    expect(wrapper.emitted('refresh')).toHaveLength(1)
    await wrapper.setProps({ refreshing: true })
    expect(button.attributes('disabled')).toBeDefined()
  })

  it('stacks tokens by model and keeps tooltip shares relative to the complete bucket', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date(2026, 0, 15, 13, 30))
    const byModel = [
      { model: 'alpha', requests: 1, total_tokens: 65, actual_cost: 1 },
      { model: 'beta', requests: 2, total_tokens: 35, actual_cost: 2 },
    ]
    vi.mocked(usageAPI.getDashboardModels).mockResolvedValue({
      start_date: '',
      end_date: '',
      models: byModel.map((item) => ({
        ...trendOf([{ date: '', requests: 0 }]).trend[0],
        ...item,
      })),
    })
    vi.mocked(usageAPI.getDashboardTrend).mockResolvedValue(
      trendOf([
        {
          date: '2026-01-15 00:00',
          requests: 3,
          input_tokens: 60,
          output_tokens: 15,
          cache_creation_tokens: 5,
          cache_read_tokens: 20,
          total_tokens: 100,
          by_model: byModel,
        },
      ]),
    )
    const wrapper = await mountChart()
    expect(wrapper.findComponent(Line).exists()).toBe(false)
    const bar = wrapper.getComponent(Bar)
    expect(bar.props('options').scales).toMatchObject({
      x: { stacked: true, grid: { display: true, offset: false }, border: { dash: [3, 3] } },
      y: { stacked: true, ticks: { count: 5 }, border: { dash: [3, 3] } },
    })
    expect(bar.props('plugins')[0].afterDatasetsDraw).toBeTypeOf('function')
    const datasets = bar.props('data').datasets
    expect(datasets.map((item) => [item.label, item.data.slice(0, 2)])).toEqual([
      ['alpha', [65, 0]],
      ['beta', [35, 0]],
    ])
    expect(datasets.every((item) => item.borderRadius === 0)).toBe(true)
    const { move, chart } = barPointer(wrapper)
    await move(100, 150)
    const tooltip = wrapper.get('[role="tooltip"]')
    expect(tooltip.text()).toContain('2026-01-15 00:00')
    const activeValues = () =>
      tooltip.findAll('[data-active=true] .bar-tooltip-values span').map((cell) => cell.text())
    expect(activeValues()).toEqual(['alpha', '65', '65.0%'])
    expect(parseFloat(tooltip.element.style.left)).toBeGreaterThan(110)
    const position = tooltip.attributes('style')
    expect(await move(100, 160)).toBe(false)
    expect(await move(100, 120)).toBe(true)
    expect(activeValues()).toEqual(['beta', '35', '35.0%'])
    expect(tooltip.attributes('style')).toBe(position)
    await move(100, 40)
    expect(tooltip.find('[data-active=true]').exists()).toBe(false)
    expect(tooltip.findAll('[data-active]')).toHaveLength(2)
    await move(125, 100, 1)
    expect(wrapper.find('[role="tooltip"]').exists()).toBe(false)
    const beta = wrapper.get('[data-testid="usage-series-model:beta"]')
    expect(beta.attributes('aria-pressed')).toBe('true')
    await beta.trigger('click')
    expect(beta.attributes('aria-pressed')).toBe('false')
    expect(bar.props('data').datasets).toHaveLength(1)
    await move(100, 160)
    const filtered = wrapper.get('[role="tooltip"]')
    expect(filtered.text()).not.toContain('beta')
    expect(filtered.text()).toContain('65.0%')
    expect(filtered.get('.bar-tooltip-total span:last-child').text()).toBe('100')
    document.dispatchEvent(new Event('pointerdown'))
    await wrapper.vm.$nextTick()
    expect(wrapper.find('[role="tooltip"]').exists()).toBe(false)
    expect(chart.setActiveElements).toHaveBeenCalledWith([])
    expect(chart.draw).toHaveBeenCalledOnce()
    await wrapper.get('[data-testid="usage-series-model:alpha"]').trigger('click')
    expect(bar.props('data').datasets).toHaveLength(1)
  })

  it('uses the categorical palette and hatches only the top remainder layer', async () => {
    const rotate = vi.fn((degrees: number) => ({ degrees }))
    vi.stubGlobal(
      'DOMMatrix',
      class {
        rotate = rotate
      },
    )
    const createPattern = vi.fn(() => ({ setTransform: vi.fn() }))
    const ctx = { fillRect: vi.fn(), createPattern }
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(
      ctx as unknown as CanvasRenderingContext2D,
    )
    const byModel = Array.from({ length: 7 }, (_, i) => ({
      model: `model-${i}`,
      requests: 1,
      total_tokens: 7 - i,
      actual_cost: 1,
    }))
    vi.mocked(usageAPI.getDashboardModels).mockResolvedValue({
      start_date: '',
      end_date: '',
      models: byModel.map((item) => ({
        ...trendOf([{ date: '', requests: 0 }]).trend[0],
        ...item,
      })),
    })
    vi.mocked(usageAPI.getDashboardTrend).mockResolvedValue(
      trendOf([
        {
          date: `${formatDayKey(new Date())} 00:00`,
          requests: 7,
          total_tokens: 28,
          by_model: byModel,
        },
      ]),
    )
    const wrapper = await mountChart()
    const bar = wrapper.getComponent(Bar)
    const datasets = bar.props('data').datasets
    expect(datasets.slice(0, -1).map((item) => item.backgroundColor)).toEqual([
      '#0088FE',
      '#00C49F',
      '#FFBB28',
      '#FF8042',
      '#FF6347',
    ])
    const other = datasets.at(-1)
    expect(other.key).toBe('others')
    expect(other.data[0]).toBe(3)
    expect(other.backgroundColor.setTransform).toHaveBeenCalledWith({ degrees: 45 })
    await barPointer(wrapper).move(200, 173)
    const remainder = wrapper.get('[role="tooltip"] [data-active=true]')
    expect(remainder.text()).toContain('dashboard.usageChart.series.others')
    const swatch = document.createElement('span').style
    swatch.backgroundColor = CHART_OTHER_COLOR
    expect(remainder.get('span').element.style.backgroundColor).toBe(swatch.backgroundColor)
    expect(ctx.fillRect).toHaveBeenCalledWith(0, 0, 3, 6)
    await wrapper.get('[data-testid="usage-series-model:model-0"]').trigger('click')
    expect(bar.props('data').datasets[0].backgroundColor).toBe(MODEL_STACK_COLORS[1])
    expect(createPattern).toHaveBeenCalledTimes(1)
    setThemeMode('dark')
    await flushPromises()
    expect(createPattern).toHaveBeenCalledTimes(2)
    await wrapper.get('[data-testid="usage-series-others"]').trigger('click')
    expect(
      bar.props('data').datasets.every((item) => typeof item.backgroundColor === 'string'),
    ).toBe(true)
  })

  it('keeps model colors and layers stable when the cost ranking reverses', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date(2026, 0, 15, 13, 30))
    const byModel = [
      { model: 'a', requests: 6, total_tokens: 40, actual_cost: 1 },
      { model: 'b', requests: 2, total_tokens: 20, actual_cost: 3 },
    ]
    vi.mocked(usageAPI.getDashboardModels).mockResolvedValue({
      start_date: '',
      end_date: '',
      models: byModel.map((item) => ({
        ...trendOf([{ date: '', requests: 0 }]).trend[0],
        ...item,
      })),
    })
    vi.mocked(usageAPI.getDashboardTrend)
      .mockResolvedValueOnce(
        trendOf([
          {
            date: '2026-01-15 00:00',
            requests: 8,
            total_tokens: 60,
            cost: 12,
            actual_cost: 4,
            by_model: byModel,
          },
        ]),
      )
      .mockResolvedValueOnce(trendOf([{ date: '2026-01-14 00:00', requests: 4, actual_cost: 1 }]))
    const wrapper = await mountChart()
    await wrapper.get('[data-testid="usage-metric-requests"]').trigger('click')
    const requests = wrapper.getComponent(Bar)
    const requestColors = requests.props('data').datasets.map((item) => item.backgroundColor)
    expect(requests.props('data').datasets.map((item) => [item.label, item.data[0]])).toEqual([
      ['a', 6],
      ['b', 2],
    ])
    expect(wrapper.get('[data-testid="usage-delta-requests"]').text()).toContain('+100%')
    expect(wrapper.find('[data-testid="usage-series-previous"]').exists()).toBe(false)
    await wrapper.get('[data-testid="usage-metric-cost"]').trigger('click')
    const cost = wrapper.getComponent(Bar)
    expect(cost.vm).not.toBe(requests.vm)
    const datasets = cost.props('data').datasets
    expect(datasets.map((item) => [item.label, item.data[0]])).toEqual([
      ['a', 1],
      ['b', 3],
    ])
    expect(datasets.map((item) => item.backgroundColor)).toEqual(requestColors)
    expect(wrapper.findAll('[data-testid^="top-model-"]')[0].attributes('data-testid')).toBe(
      'top-model-b',
    )
    const { move } = barPointer(wrapper, 300)
    await move(180, 197)
    const tooltip = wrapper.get('[role="tooltip"]')
    expect(tooltip.findAll('.bar-tooltip-name').map((name) => name.text())).toEqual(['b', 'a'])
    expect(tooltip.get('[data-active=true] .bar-tooltip-name').text()).toBe('b')
    expect(tooltip.get('[data-active=true] .bar-tooltip-share').text()).toBe('75.0%')
    expect(tooltip.get('.bar-tooltip-total span:last-child').text()).toBe('4')
    const { right, width } = tooltip.element.style
    expect(300 - parseFloat(right)).toBeLessThan(170)
    expect(parseFloat(width)).toBeLessThan(180)
    await move(180, 0)
    expect(wrapper.find('[role="tooltip"]').exists()).toBe(false)
    setThemeMode('dark')
    await flushPromises()
    const updated = cost.props('data').datasets
    expect(updated[0].backgroundColor).toBe(MODEL_STACK_COLORS[0])
    const bg = document.createElement('span').style
    bg.backgroundColor = updated[0].backgroundColor
    expect(
      wrapper.get('[data-testid="top-model-a"] .top-model-bar').element.style.backgroundColor,
    ).toBe(bg.backgroundColor)
    expect(usageAPI.getDashboardTrend).toHaveBeenCalledTimes(2)
  })

  it('uses a total bar without model details and only the current line for cache hit rate', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date(2026, 0, 15, 13, 30))
    vi.mocked(usageAPI.getDashboardTrend)
      .mockResolvedValueOnce(
        trendOf([
          {
            date: '2026-01-15 00:00',
            requests: 30,
            input_tokens: 10,
            cache_read_tokens: 30,
            total_tokens: 40,
          },
        ]),
      )
      .mockResolvedValueOnce(
        trendOf([
          {
            date: '2026-01-14 00:00',
            requests: 20,
            input_tokens: 20,
            cache_read_tokens: 20,
            total_tokens: 40,
          },
        ]),
      )
    const wrapper = await mountChart()
    await wrapper.get('[data-testid="usage-metric-requests"]').trigger('click')
    const bars = wrapper.getComponent(Bar).props('data').datasets
    expect(bars).toHaveLength(1)
    expect(bars[0].data[0]).toBe(30)
    await barPointer(wrapper).move(80, 180)
    const tooltip = wrapper.get('[role="tooltip"]')
    expect(tooltip.get('.bar-tooltip-name').text()).toBe('dashboard.usageChart.metrics.requests')
    expect(tooltip.text()).toContain('30')
    expect(tooltip.text()).not.toContain('%')
    expect(tooltip.text()).not.toContain('dashboard.usageChart.series.total')
    expect(wrapper.find('[data-testid="usage-legend-average"]').exists()).toBe(false)
    await wrapper.get('[data-testid="usage-metric-cacheHitRate"]').trigger('click')
    expect(wrapper.findComponent(Bar).exists()).toBe(false)
    expect(wrapper.find('[role="tooltip"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="usage-series-previous"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="usage-delta-cacheHitRate"]').text()).toContain('+25.0 pt')
    const line = wrapper.getComponent(Line)
    const datasets = line.props('data').datasets
    expect(datasets).toHaveLength(1)
    expect(datasets[0].data.slice(0, 2)).toEqual([75, null])
    expect(line.props('options').scales.y).toMatchObject({ max: 100, stacked: false })
    expect(datasets[0].pointRadius).toBeGreaterThan(0)
    const violet = CHART_SERIES_COLORS.cacheHitRate
    expect(datasets[0].borderColor).toBe(violet)
    expect(datasets[0].fill).toBe(true)
    expect(datasets[0].backgroundColor).toBe(`${violet}20`)
    expect(datasets[0].pointBackgroundColor).toBe(violet)
    expect(datasets[0].pointHoverBackgroundColor).toBe(violet)
    const swatch = document.createElement('span').style
    swatch.color = violet
    expect(
      wrapper.get('[data-testid="usage-legend-current"] > span').element.style.backgroundColor,
    ).toBe(swatch.color)
    const average = wrapper.get('[data-testid="usage-legend-average"]')
    expect(average.text()).toContain('dashboard.usageChart.average')
    expect(average.text()).toContain('75.0%')
    const sparkline = wrapper.get('[data-testid="usage-sparkline-cacheHitRate"]')
    expect(sparkline.classes()).toContain('choice-sparkline')
    expect(sparkline.element.style.color).toBe('')
    setThemeMode('dark')
    await flushPromises()
    expect(line.props('data').datasets[0].borderColor).toBe(violet)
    const lastIndex = line.props('data').labels.length - 1
    expect(datasets[0].segment.borderDash({ p1DataIndex: lastIndex })).toEqual([4, 4])
    expect(datasets[0].segment.borderDash({ p1DataIndex: lastIndex - 1 })).toBeUndefined()
    expect(line.props('plugins').map((plugin) => plugin.id)).toEqual(['trendGuides', 'usageReveal'])
    const ctx = {
      save: vi.fn(),
      restore: vi.fn(),
      beginPath: vi.fn(),
      setLineDash: vi.fn(),
      moveTo: vi.fn(),
      lineTo: vi.fn(),
      stroke: vi.fn(),
      arc: vi.fn(),
      fillText: vi.fn(),
    }
    const chart = {
      ctx,
      chartArea: { top: 0, left: 0, right: 320, bottom: 160 },
      scales: { y: { getPixelForValue: (value: number) => 160 - value * 1.6 } },
      isDatasetVisible: () => true,
    }
    line.props('plugins').at(-1).afterDatasetsDraw(chart)
    expect(ctx.arc).not.toHaveBeenCalled()
    expect(ctx.moveTo).toHaveBeenCalledWith(0, 40)
    expect(ctx.lineTo).toHaveBeenCalledWith(320, 40)
    expect(ctx.fillText).not.toHaveBeenCalled()
  })

  it('shows a static endpoint without an average when only the open hour has cache data', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date(2026, 0, 15, 13, 30))
    mockMotionEnvironment(true)
    vi.mocked(usageAPI.getDashboardTrend)
      .mockResolvedValueOnce(
        trendOf([{ date: '2026-01-15 13:00', requests: 1, cache_read_tokens: 10 }]),
      )
      .mockResolvedValueOnce(trendOf([]))
    const wrapper = await mountChart()
    await wrapper.get('[data-testid="usage-metric-cacheHitRate"]').trigger('click')
    const line = wrapper.getComponent(Line)
    const rates = line.props('data').datasets[0].data
    expect(rates.at(-1)).toBe(100)
    expect(wrapper.find('[data-testid="usage-legend-current"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="usage-legend-average"]').exists()).toBe(false)
    const points = rates.map((_, index) => ({ x: index * 10, y: 12 }))
    line
      .props('plugins')
      .at(-1)
      .afterDraw({ getDatasetMeta: () => ({ data: points }) })
    await wrapper.vm.$nextTick()
    const endpoint = wrapper.get('[data-testid="usage-live-point"]')
    expect(endpoint.element.style.left).toBe('130px')
    expect(endpoint.element.style.top).toBe('12px')
    expect(wrapper.find('[data-testid="usage-chart-card"] .animate-ping').exists()).toBe(false)
  })

  // Models have different token and request rankings in shared dashboard data. The test
  // protects metric-dependent order and toggling a row's model filter on and off.
  it('模型排行跟随当前指标排序，点击后按模型筛选，再点一次取消', async () => {
    vi.mocked(usageAPI.getDashboardModels).mockResolvedValue({
      models: [
        {
          model: 'gpt-4o',
          requests: 5,
          total_tokens: 900,
          actual_cost: 1,
          input_tokens: 0,
          output_tokens: 0,
          cache_creation_tokens: 0,
          cache_read_tokens: 0,
          cost: 1,
        },
        {
          model: 'claude-opus',
          requests: 10,
          total_tokens: 100,
          actual_cost: 3,
          input_tokens: 0,
          output_tokens: 0,
          cache_creation_tokens: 0,
          cache_read_tokens: 0,
          cost: 3,
        },
      ],
      start_date: '',
      end_date: '',
    })
    vi.mocked(usageAPI.getDashboardTrend).mockResolvedValue(trendOf([]) as any)
    const wrapper = await mountChart()

    // order reads the displayed model identifiers in their current ranking order.
    const order = () =>
      wrapper.findAll('[data-testid^="top-model-"]').map((row) => row.attributes('data-testid'))
    // The default selected metric is token volume.
    expect(order()).toEqual(['top-model-gpt-4o', 'top-model-claude-opus'])
    await wrapper.get('[data-testid="usage-metric-requests"]').trigger('click')
    expect(order()).toEqual(['top-model-claude-opus', 'top-model-gpt-4o'])

    vi.mocked(usageAPI.getDashboardTrend).mockClear()
    await wrapper.get('[data-testid="top-model-claude-opus"]').trigger('click')
    await flushPromises()
    expect(vi.mocked(usageAPI.getDashboardTrend).mock.calls[0][0]).toMatchObject({
      model: 'claude-opus',
    })
    expect(wrapper.get('[data-testid="top-model-claude-opus"]').attributes('aria-pressed')).toBe(
      'true',
    )

    await wrapper.get('[data-testid="top-model-claude-opus"]').trigger('click')
    await flushPromises()
    expect(vi.mocked(usageAPI.getDashboardTrend).mock.calls.at(-1)?.[0]).not.toHaveProperty('model')
  })

  // Filter candidate loading starts teamAPI.current alongside personal keys and groups rather
  // than waiting for slow personal lookups, then awaits team identity before requesting team keys.
  it('starts team identity lookup in parallel with personal filter queries before fetching team keys', async () => {
    let resolvePersonalKeys!: (value: { items: Array<{ id: number; name: string }> }) => void
    let resolveTeamCurrent!: (value: { team: { id: number }; membership: { role: string } }) => void
    vi.mocked(keysAPI.list).mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolvePersonalKeys = resolve
        }) as any,
    )
    vi.mocked(teamAPI.current).mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveTeamCurrent = resolve
        }) as any,
    )
    vi.mocked(teamAPI.keys).mockResolvedValueOnce([
      { id: 19, name: 'team-key', group_id: 8, group_name: 'Team Group' } as any,
    ])
    vi.mocked(usageAPI.getDashboardTrend).mockResolvedValue(trendOf([]) as any)

    const wrapper = mount(DashboardHarness, {
      global: {
        stubs: {
          Bar: true,
          Line: true,
          DateRangePicker: true,
          FilterOptions: true,
          FilterDropdown: { template: '<div><slot /></div>' },
          RouterLink: { template: '<a><slot /></a>' },
          ModelIcon: true,
        },
      },
    })

    expect(keysAPI.list).toHaveBeenCalled()
    expect(userGroupsAPI.getAvailable).toHaveBeenCalled()
    expect(teamAPI.current).toHaveBeenCalled()
    expect(teamAPI.keys).not.toHaveBeenCalled()

    resolveTeamCurrent({ team: { id: 1 }, membership: { role: 'member' } })
    await flushPromises()
    expect(teamAPI.keys).toHaveBeenCalledOnce()

    resolvePersonalKeys({ items: [{ id: 7, name: 'personal-key' }] })
    await flushPromises()

    const [keyFilter, , groupFilter] = wrapper.findAllComponents(FilterOptions)
    expect(keyFilter.props('options')).toEqual([
      { value: null, label: 'usage.allApiKeys' },
      { value: 7, label: 'personal-key' },
      { value: 19, label: 'team-key' },
    ])
    expect(groupFilter.props('options')).toContainEqual({
      value: 8,
      label: 'Team Group',
      brand: undefined,
    })
  })

  // Advancing count-up animation frames with normal motion enabled tweens the visible
  // digits across frames while keeping the static sparkline value arrays identical, and
  // flat ApiError 404 responses from teamAPI.current allow personal filters to publish.
  it('tweens visible count-up numbers across frames while keeping sparkline series references stable', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date(2026, 6, 15, 12, 0, 0))
    mockMotionEnvironment(false)
    let now = 1000
    const frames: FrameRequestCallback[] = []
    vi.spyOn(performance, 'now').mockImplementation(() => now)
    vi.spyOn(window, 'requestAnimationFrame').mockImplementation((cb) => {
      frames.push(cb)
      return frames.length
    })
    vi.spyOn(window, 'cancelAnimationFrame').mockImplementation(() => {})
    vi.mocked(teamAPI.current).mockRejectedValueOnce({ status: 404 })

    const SparklineProbe = defineComponent({
      name: 'UsageSparkline',
      props: { values: { type: Array, required: true } },
      setup(props) {
        return () => h('div', { 'data-probe-len': props.values.length })
      },
    })

    const today = formatDayKey(new Date())
    vi.mocked(usageAPI.getDashboardTrend).mockResolvedValue(
      trendOf([
        { date: `${today} 00:00`, requests: 120, actual_cost: 2.5 },
        { date: `${today} 01:00`, requests: 240, actual_cost: 5.0 },
      ]) as any,
    )

    const wrapper = mount(DashboardHarness, {
      global: {
        stubs: {
          Bar: true,
          Line: true,
          DateRangePicker: true,
          FilterOptions: true,
          FilterDropdown: { template: '<div><slot /></div>' },
          RouterLink: { template: '<a><slot /></a>' },
          ModelIcon: true,
          UsageSparkline: SparklineProbe,
        },
      },
    })
    await flushPromises()

    const [keyFilter] = wrapper.findAllComponents(FilterOptions)
    expect(keyFilter.props('options')).toEqual([
      { value: null, label: 'usage.allApiKeys' },
      { value: 7, label: 'personal-key' },
    ])

    const readVisibleRequests = () =>
      wrapper.get('[data-testid="usage-metric-requests"] .tabular-nums [aria-hidden="true"]').text()
    expect(readVisibleRequests()).toBe('0')
    expect(frames.length).toBeGreaterThan(0)

    const initialRefs = wrapper
      .findAllComponents(SparklineProbe)
      .map((comp) => comp.props('values'))
    expect(initialRefs).toHaveLength(4)

    now = 1200
    for (const cb of frames.splice(0)) cb(now)
    await flushPromises()

    const midVisibleRequests = readVisibleRequests()
    expect(midVisibleRequests).not.toBe('0')
    expect(midVisibleRequests).not.toBe('360')

    const midAnimationRefs = wrapper
      .findAllComponents(SparklineProbe)
      .map((comp) => comp.props('values'))
    expect(midAnimationRefs[0]).toBe(initialRefs[0])
    expect(midAnimationRefs[1]).toBe(initialRefs[1])
    expect(midAnimationRefs[2]).toBe(initialRefs[2])
    expect(midAnimationRefs[3]).toBe(initialRefs[3])

    now = 2000
    for (const cb of frames.splice(0)) cb(now)
    await flushPromises()
    expect(readVisibleRequests()).toBe('360')
  })

  // Selecting last24Hours or sub-day minute ranges must feed timestamp bounds back into
  // DateRangePicker so the picker retains its rolling-window label instead of reverting
  // to date-only Today.
  it('preserves timestamp picker bounds for 24h and sub-day custom ranges', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date(2026, 11, 3, 19, 30, 0))
    vi.mocked(usageAPI.getDashboardTrend).mockResolvedValue(trendOf([]) as any)

    const wrapper = await mountChart()
    const picker = wrapper.findComponent(DateRangePicker)

    picker.vm.$emit('change', {
      startDate: '2026-12-02T19:30:00',
      endDate: '2026-12-03T19:30:00',
      preset: 'last24Hours',
    })
    await flushPromises()

    expect(picker.props('startDate')).toBe('2026-12-02T20:00:00')
    expect(picker.props('endDate')).toBe('2026-12-03T20:00:00')

    picker.vm.$emit('change', {
      startDate: '2026-12-03T19:15:00',
      endDate: '2026-12-03T19:30:00',
      preset: 'last15Minutes',
    })
    await flushPromises()

    expect(picker.props('startDate')).toBe('2026-12-03T19:15:00')
    expect(picker.props('endDate')).toBe('2026-12-03T19:30:00')
  })

  // Selecting a temporary rolling minute preset and later triggering refresh must resample
  // the 15-minute window to the new clock, keep fresh timestamp picker props, and leave
  // the persisted dashboard shortcut preference unchanged in localStorage.
  it('resamples temporary rolling minute presets on refresh without overwriting saved preset', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date(2026, 11, 3, 19, 30, 0))
    localStorage.setItem('dashboard-usage-chart', JSON.stringify({ metric: 'tokens', range: '7d' }))
    vi.mocked(usageAPI.getDashboardTrend).mockResolvedValue(trendOf([]) as any)

    const wrapper = await mountChart()
    const picker = wrapper.findComponent(DateRangePicker)

    picker.vm.$emit('change', {
      startDate: '2026-12-03T19:15:00',
      endDate: '2026-12-03T19:30:00',
      preset: 'last15Minutes',
    })
    await flushPromises()

    expect(picker.props('startDate')).toBe('2026-12-03T19:15:00')
    expect(picker.props('endDate')).toBe('2026-12-03T19:30:00')
    expect(JSON.parse(localStorage.getItem('dashboard-usage-chart') || '{}')).toEqual({
      metric: 'tokens',
      range: '7d',
    })

    vi.setSystemTime(new Date(2026, 11, 3, 19, 38, 0))
    vi.mocked(usageAPI.getDashboardTrend).mockClear()
    await (wrapper.vm as unknown as { load: () => Promise<void> }).load()
    await flushPromises()

    expect(vi.mocked(usageAPI.getDashboardTrend).mock.calls[0]?.[0]).toMatchObject({
      start_date: '2026-12-03T19:23:00',
      end_date: '2026-12-03T19:38:00',
      granularity: 'hour',
    })
    expect(picker.props('startDate')).toBe('2026-12-03T19:23:00')
    expect(picker.props('endDate')).toBe('2026-12-03T19:38:00')
    expect(JSON.parse(localStorage.getItem('dashboard-usage-chart') || '{}')).toEqual({
      metric: 'tokens',
      range: '7d',
    })
  })
})
