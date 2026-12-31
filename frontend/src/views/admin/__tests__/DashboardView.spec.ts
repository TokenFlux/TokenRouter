import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'

import type { DashboardStats } from '@/api/admin/dashboard.types'
import { resolveRollingRange } from '@/utils/dateRange'
import DashboardView from '../DashboardView.vue'

// DashboardView.spec.ts checks administrator dashboard initialization and its
// pending-data presentation. Mocked snapshot, trend, and ranking endpoints isolate the
// initial date-range request, while a deferred snapshot lets the test observe the
// layout skeleton before summary cards become available.

// Hoisted dashboard endpoint mocks provide independently controlled summary, user
// trend, and ranking responses for component initialization tests.
const { getSnapshotV2, getUserUsageTrend, getUserSpendingRanking } = vi.hoisted(() => ({
  getSnapshotV2: vi.fn(),
  getUserUsageTrend: vi.fn(),
  getUserSpendingRanking: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    dashboard: {
      getSnapshotV2,
      getUserUsageTrend,
      getUserSpendingRanking,
    },
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
  }),
}))

vi.mock('vue-router', () => ({
  useRouter: () => ({
    push: vi.fn(),
  }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

// createDashboardStats returns a complete zero-valued summary for dashboard rendering
// tests.
const createDashboardStats = (): DashboardStats => ({
  total_users: 0,
  today_new_users: 0,
  active_users: 0,
  hourly_active_users: 0,
  stats_updated_at: '',
  stats_stale: false,
  total_api_keys: 0,
  active_api_keys: 0,
  total_providers: 0,
  normal_providers: 0,
  error_providers: 0,
  ratelimit_providers: 0,
  overload_providers: 0,
  total_requests: 0,
  total_input_tokens: 0,
  total_output_tokens: 0,
  total_cache_creation_tokens: 0,
  total_cache_read_tokens: 0,
  total_tokens: 0,
  total_cost: 0,
  total_actual_cost: 0,
  today_requests: 0,
  today_input_tokens: 0,
  today_output_tokens: 0,
  today_cache_creation_tokens: 0,
  today_cache_read_tokens: 0,
  today_tokens: 0,
  today_cost: 0,
  today_actual_cost: 0,
  average_duration_ms: 0,
  uptime: 0,
  rpm: 0,
  tpm: 0,
})

// pinia holds the fresh store container installed before each test mounts the dashboard
// component and its composables.
let pinia: ReturnType<typeof createPinia>

describe('admin DashboardView', () => {
  beforeEach(() => {
    pinia = createPinia()
    setActivePinia(pinia)

    getSnapshotV2.mockReset()
    getUserUsageTrend.mockReset()
    getUserSpendingRanking.mockReset()

    getSnapshotV2.mockResolvedValue({
      stats: createDashboardStats(),
      trend: [],
      models: [],
    })
    getUserUsageTrend.mockResolvedValue({
      trend: [],
      start_date: '',
      end_date: '',
      granularity: 'hour',
    })
    getUserSpendingRanking.mockResolvedValue({
      ranking: [],
      total_actual_cost: 0,
      total_requests: 0,
      total_tokens: 0,
      start_date: '',
      end_date: '',
    })
  })

  // The snapshot request remains pending while the mounted dashboard initializes. The
  // layout skeleton must stay visible until the deferred response resolves, then give
  // way to summary cards.
  it('数据未返回时显示布局骨架，返回后渲染统计卡', async () => {
    let resolveSnapshot!: (value: unknown) => void
    getSnapshotV2.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveSnapshot = resolve
        }),
    )
    const wrapper = mount(DashboardView, {
      global: {
        plugins: [pinia],
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Icon: true,
          DateRangePicker: true,
          Select: true,
          ModelDistributionChart: true,
          TokenUsageTrend: true,
          Line: true,
        },
      },
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="dashboard-skeleton"]').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('admin.dashboard.apiKeys')
    const filters = wrapper.get('.time-controls').element
    expect(filters.closest('[inert]')).not.toBeNull()

    resolveSnapshot({ stats: createDashboardStats(), trend: [], models: [] })
    await flushPromises()
    expect(wrapper.find('[data-testid="dashboard-skeleton"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('admin.dashboard.apiKeys')
    expect(wrapper.get('.time-controls').element).toBe(filters)
    expect(filters.closest('[inert]')).toBeNull()
    wrapper.unmount()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  // The dashboard mounts without a selected custom date range. Its first snapshot
  // request must use exact local timestamps spanning the previous 24 hours, and clicking
  // refresh after time advances must resample the rolling window to the latest clock.
  it('uses timestamp last 24 hours by default and resamples on manual refresh', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date(2026, 11, 3, 19, 30, 0))
    const initialRange = resolveRollingRange('last24Hours')

    const wrapper = mount(DashboardView, {
      global: {
        plugins: [pinia],
        stubs: {
          AppLayout: { template: '<div><slot name="page-heading-actions" /><slot /></div>' },
          LoadingSpinner: true,
          Icon: true,
          DateRangePicker: true,
          Select: true,
          ModelDistributionChart: true,
          TokenUsageTrend: true,
          Line: true,
        },
      },
    })

    await flushPromises()

    expect(getSnapshotV2).toHaveBeenCalledTimes(1)
    expect(getSnapshotV2).toHaveBeenCalledWith(
      expect.objectContaining({
        start_date: initialRange.startDate,
        end_date: initialRange.endDate,
        granularity: 'hour',
      }),
    )

    vi.setSystemTime(new Date(2026, 11, 3, 19, 40, 0))
    const refreshedRange = resolveRollingRange('last24Hours')
    await wrapper.get('button[title="common.refresh"]').trigger('click')
    await flushPromises()

    expect(getSnapshotV2).toHaveBeenLastCalledWith(
      expect.objectContaining({
        start_date: refreshedRange.startDate,
        end_date: refreshedRange.endDate,
        granularity: 'hour',
      }),
    )
    wrapper.unmount()
  })
})
