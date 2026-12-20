import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import PaymentMethodBadge from '@/components/payment/PaymentMethodBadge.vue'
import { resolveRollingRange } from '@/utils/dateRange'
import AdminPaymentDashboardView from '../AdminPaymentDashboardView.vue'

// AdminPaymentDashboardView.spec.ts checks payment method rows and the date ranges
// sent on the initial load, date picker changes and manual refreshes.

// Hoisted request replacements are shared with imported module mocks so each test can
// control API outcomes and inspect calls.
const { mockGetDashboard } = vi.hoisted(() => {
  vi.stubGlobal('localStorage', {
    getItem: vi.fn(() => null),
    setItem: vi.fn(),
    removeItem: vi.fn(),
  })

  return {
    mockGetDashboard: vi.fn(),
  }
})

vi.mock('@/api/admin/payment', () => ({
  default: {
    getDashboard: (...args: unknown[]) => mockGetDashboard(...args),
  },
  adminPaymentAPI: {
    getDashboard: (...args: unknown[]) => mockGetDashboard(...args),
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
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

// formatLocalDate formats local calendar fields as a zero-padded API date string.
const formatLocalDate = (date: Date): string => {
  const year = date.getFullYear()
  const month = String(date.getMonth() + 1).padStart(2, '0')
  const day = String(date.getDate()).padStart(2, '0')
  return `${year}-${month}-${day}`
}

// mountView mounts the dashboard with isolated chart and layout components. Its date-
// picker stub emits a concrete range so tests can observe the resulting API request
// parameters.
function mountView() {
  return mount(AdminPaymentDashboardView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot name="page-heading-actions" /><slot /></div>' },
        Icon: true,
        OrderStatsCards: true,
        DailyRevenueChart: true,
        PurchaseDistributionChart: true,
        DateRangePicker: {
          name: 'DateRangePicker',
          props: ['startDate', 'endDate'],
          emits: ['update:startDate', 'update:endDate', 'change'],
          template: `
            <button
              class="date-range-picker"
              @click="$emit('change', { startDate: '2026-05-01', endDate: '2026-05-09', preset: null })"
            >DateRangePicker</button>
          `,
        },
      },
    },
  })
}

describe('AdminPaymentDashboardView', () => {
  beforeEach(() => {
    mockGetDashboard.mockReset()
    mockGetDashboard.mockResolvedValue({
      data: {
        today_amount: {},
        total_amount: {},
        today_count: 0,
        total_count: 0,
        avg_amount: {},
        avg_reasoning_point_purchase_unit_price: {},
        reasoning_point_purchase_order_count: 0,
        daily_series: [],
        payment_methods: [],
        purchase_distribution: [],
        top_users: {},
      },
    })
  })

  it('pairs each payment badge with its currency totals and order count', async () => {
    mockGetDashboard.mockResolvedValueOnce({
      data: {
        payment_methods: [
          { type: 'alipay_direct', amount: { USD: 12.5, CNY: 70 }, count: 3 },
          { type: 'wxpay', amount: { CNY: 25 }, count: 1 },
        ],
        top_users: {},
      },
    })
    const wrapper = mountView()
    await flushPromises()

    const badges = wrapper.findAllComponents(PaymentMethodBadge)
    expect(badges.map((badge) => badge.props('method'))).toEqual(['alipay_direct', 'wxpay'])
    const cny = new Intl.NumberFormat(undefined, { style: 'currency', currency: 'CNY' })
    const usd = new Intl.NumberFormat(undefined, { style: 'currency', currency: 'USD' })
    const totals = badges.map((badge) =>
      Array.from(badge.element.nextElementSibling!.children, (item) => item.textContent),
    )
    expect(totals).toEqual([
      [cny.format(70), usd.format(12.5), '(3)'],
      [cny.format(25), '(1)'],
    ])
    wrapper.unmount()
  })

  // The dashboard is mounted with no manually selected date range. Its initial API query
  // must include today and the preceding twenty-nine local calendar dates.
  it('loads dashboard with last 30 days date range by default', async () => {
    mountView()
    await flushPromises()

    const now = new Date()
    const start = new Date()
    start.setDate(start.getDate() - 29)

    expect(mockGetDashboard).toHaveBeenCalledWith({
      start_date: formatLocalDate(start),
      end_date: formatLocalDate(now),
    })
  })

  // The date picker emits a new concrete start and end date. The dashboard must reload
  // analytics using those values in its latest API request parameters.
  it('reloads dashboard when date range changes', async () => {
    const wrapper = mountView()
    await flushPromises()

    await wrapper.find('.date-range-picker').trigger('click')
    await flushPromises()

    expect(mockGetDashboard).toHaveBeenLastCalledWith({
      start_date: '2026-05-01',
      end_date: '2026-05-09',
    })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  // Selecting a rolling preset and later clicking refresh must advance the queried
  // timestamp window to the current clock instead of repeating stale timestamps.
  it('resamples an active rolling preset on manual refresh', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date(2026, 11, 3, 19, 30, 0))

    const wrapper = mountView()
    await flushPromises()

    const initialRange = resolveRollingRange('last15Minutes')
    wrapper.findComponent({ name: 'DateRangePicker' }).vm.$emit('change', {
      startDate: initialRange.startDate,
      endDate: initialRange.endDate,
      preset: 'last15Minutes',
    })
    await flushPromises()

    expect(mockGetDashboard).toHaveBeenLastCalledWith({
      start_date: initialRange.startDate,
      end_date: initialRange.endDate,
    })

    vi.setSystemTime(new Date(2026, 11, 3, 19, 37, 0))
    const refreshedRange = resolveRollingRange('last15Minutes')
    await wrapper.get('button[title="common.refresh"]').trigger('click')
    await flushPromises()

    expect(mockGetDashboard).toHaveBeenLastCalledWith({
      start_date: refreshedRange.startDate,
      end_date: refreshedRange.endDate,
    })
  })
})
