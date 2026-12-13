import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount, RouterLinkStub } from '@vue/test-utils'
import { createPinia, getActivePinia, setActivePinia } from 'pinia'
import { nextTick } from 'vue'
import { createI18n } from 'vue-i18n'
import { mockMotionEnvironment } from '@/__tests__/helpers/motion'
import subscriptionsAPI from '@/api/subscriptions'
import type { PublicSettings } from '@/api/settings.types'
import type { UserSubscription } from '@/api/subscriptions.types'
import { useSubscriptionStore } from '@/stores/subscriptions'
import { useAppStore } from '@/stores/app'
import { formatDateTimeToMinute } from '@/utils/format'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import DashboardView from '../DashboardView.vue'

// DashboardView.spec.ts mounts the dashboard with real account cards,
// subscription state and bilingual messages. The fixture starts the same
// preload as the authenticated application shell and replaces unrelated
// usage requests so tests control the subscription response independently.

// Use the compiler distribution to interpolate the checked-in locale strings
// in the test environment, where the runtime alias omits message compilation.
vi.mock('vue-i18n', () => import('../../../../node_modules/vue-i18n/dist/vue-i18n.mjs'))

vi.mock('vue-router', async (original) => ({
  ...(await original<typeof import('vue-router')>()),
  useRouter: () => ({ push: vi.fn() }),
}))
vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ refreshUser: vi.fn() }),
}))
vi.mock('@/stores/announcements', () => ({
  useAnnouncementStore: () => ({ fetchAnnouncements: vi.fn() }),
}))
vi.mock('@/components/user/dashboard/usageChartState', () => ({
  provideUsageChartState: () => ({ load: vi.fn(), loadFilterOptions: vi.fn() }),
}))

enableAutoUnmount(afterEach)

// grant builds one active plan with unlimited periods unless overridden.
// Each caller supplies the relevant window limits and usage, keeping the
// grant's ID and name distinct in ordering assertions.
function grant(id: number, fields: Partial<UserSubscription> = {}): UserSubscription {
  return {
    id,
    status: 'active',
    plan_id: id,
    plan: { name: `Plan ${id}` },
    expires_at: '2030-01-25T09:30:00Z',
    daily_limit_usd: null,
    weekly_limit_usd: null,
    monthly_limit_usd: null,
    ...fields,
  } as UserSubscription
}

// mountDashboard supplies the page heading slots and manual refresh trigger.
// The authenticated shell is stubbed, so tests start subscription requests
// explicitly or publish snapshots directly before mounting.
function mountDashboard(locale = 'zh') {
  const i18n = createI18n({ legacy: false, locale, messages: { en, zh } })
  const reloadable = { template: '<div />', methods: { reload: vi.fn() } }
  return mount(DashboardView, {
    attachTo: document.body,
    global: {
      plugins: [getActivePinia()!, i18n],
      stubs: {
        AppLayout: {
          template:
            '<main><slot name="page-heading-meta"/><slot name="page-heading-actions"/><slot/></main>',
        },
        UserDashboardLiveStats: reloadable,
        UserDashboardHeatmap: reloadable,
        UserDashboardUsageToolbar: {
          template: '<button data-refresh @click="$emit(\'refresh\')" />',
        },
        UserDashboardUsageChart: true,
        UserDashboardAnnouncements: true,
        RouterLink: RouterLinkStub,
        Icon: true,
      },
    },
  })
}

beforeEach(() => {
  setActivePinia(createPinia())
  const app = useAppStore()
  app.contactInfo = 'Support: support@example.com'
  app.cachedPublicSettings = { balance_unit_symbol: '£', payment_enabled: true } as PublicSettings
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('Dashboard subscription usage', () => {
  // Plan usage ties across different windows while a queued plan has
  // greater usage. The two visible rows must keep API order and the
  // heading must summarize the highest active period with the site's unit.
  it('ranks active grants and keeps shortcuts below the two-plan preview', () => {
    const store = useSubscriptionStore()
    store.activeSubscriptions = [
      grant(1, { daily_limit_usd: 100, daily_usage_usd: 2 }),
      grant(2, {
        daily_limit_usd: 500,
        daily_usage_usd: 410,
        monthly_limit_usd: 2000,
        monthly_usage_usd: 960,
      }),
      grant(3, { weekly_limit_usd: 100, weekly_usage_usd: 82 }),
      grant(4, { status: 'pending', daily_limit_usd: 1, daily_usage_usd: 1 }),
    ]
    const wrapper = mountDashboard()
    const summary = wrapper.get('[data-testid="subscription-summary"]')
    expect(summary.text()).toContain('日额度已用 82%')
    expect(summary.text()).toContain('剩余 £90.00')
    expect(summary.find('.bg-orange-500').exists()).toBe(true)
    expect(wrapper.findAll('h2').map((h) => h.text())).toEqual([
      expect.stringMatching(/^我的订阅\s*3$/),
      '快捷操作',
    ])
    expect(wrapper.findAll('h3').map((h) => h.text())).toEqual(['Plan 2', 'Plan 3'])
    expect(wrapper.findAll('li')[0].text()).toContain('48%')
    expect(wrapper.findAll('li')[1].text()).toContain('周额度')
    expect(wrapper.getComponent(RouterLinkStub).props('to')).toBe('/subscriptions')
    expect(wrapper.find('[data-testid="purchase-quick-action"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="dashboard-contact"]').exists()).toBe(false)
    expect(store.activeSubscriptions.map((item) => item.id)).toEqual([1, 2, 3, 4])
  })

  // Only the monthly period has a positive limit. The heading and preview
  // must agree on the warning color, whole percentage and eventual
  // exhaustion without a negative balance.
  it.each([
    [29, '29%', 'green'],
    [69, '69%', 'green'],
    [70, '70%', 'orange'],
    [90, '90%', 'red'],
    [99.99, '99%', 'red'],
    [100, 'Exhausted', 'red'],
    [105, 'Exhausted', 'red'],
  ] as const)('shows %s of a 100-unit monthly quota', (used, label, color) => {
    useSubscriptionStore().activeSubscriptions = [
      grant(1, {
        daily_limit_usd: -1,
        weekly_limit_usd: 0,
        monthly_limit_usd: 100,
        monthly_usage_usd: used,
      }),
    ]
    const wrapper = mountDashboard('en')
    const summary = wrapper.get('[data-testid="subscription-summary"]')
    const row = wrapper.get('li')
    expect(row.text()).toContain(label)
    expect(row.text()).not.toContain('Daily quota')
    expect(row.text()).not.toContain('Weekly quota')
    expect(summary.find(`.bg-${color}-500`).exists()).toBe(true)
    expect(row.get(`.bg-${color}-500`).element.style.width).toBe(`${Math.min(100, used)}%`)
    if (used >= 100) {
      expect(summary.text()).toContain('Monthly quota exhausted')
      expect(summary.text()).not.toContain('left')
    } else {
      expect(summary.text()).toContain(`Monthly quota ${label} used`)
    }
  })

  // Unlimited plans arrive out of expiry order. Only their nearest
  // expiry belongs in the heading, while a later finite grant with no
  // spending must still show its full remaining quota.
  it('distinguishes unlimited grants from unused finite allowances', async () => {
    const store = useSubscriptionStore()
    // Keep the warning inside three days regardless of the test date.
    const soon = new Date(Date.now() + 86_400_000).toISOString()
    const later = new Date(Date.now() + 7 * 86_400_000).toISOString()
    store.activeSubscriptions = [grant(1, { expires_at: later }), grant(2, { expires_at: soon })]
    const wrapper = mountDashboard()
    const summary = wrapper.get('[data-testid="subscription-summary"]')
    expect(summary.text()).toContain('Plan 2')
    expect(summary.text()).toContain('无限制')
    expect(summary.text()).toContain(formatDateTimeToMinute(soon))
    expect(wrapper.findAll('time')[1].classes()).toContain('text-red-600')
    expect(wrapper.get('li').text()).toContain('∞')
    store.activeSubscriptions = [grant(1), grant(2, { weekly_limit_usd: 100 })]
    await nextTick()
    expect(summary.text()).toContain('周额度已用 0%')
    expect(summary.text()).toContain('剩余 £100.00')
  })

  // The shell's first request is unresolved at mount. Shortcuts must
  // follow the subscription card without flashing first, and manual
  // refresh must bypass the cache while retaining a previous successful response.
  it('reserves the loading slot and refreshes both surfaces together', async () => {
    const store = useSubscriptionStore()
    const request = Promise.withResolvers<UserSubscription[]>()
    const fetch = vi
      .spyOn(subscriptionsAPI, 'getActiveSubscriptions')
      .mockReturnValueOnce(request.promise)
    const preload = store.fetchActiveSubscriptions()
    const wrapper = mountDashboard()
    expect(wrapper.get('#dashboard-subscriptions').attributes('aria-busy')).toBe('true')
    expect(wrapper.text()).not.toContain('快捷操作')
    request.resolve([grant(1)])
    await preload
    expect(wrapper.text()).toContain('Plan 1')
    vi.spyOn(console, 'error').mockImplementation(() => {})
    fetch.mockRejectedValueOnce(new Error('offline'))
    await wrapper.get('[data-refresh]').trigger('click')
    await flushPromises()
    expect(fetch).toHaveBeenCalledTimes(2)
    expect(wrapper.get('#dashboard-subscriptions').text()).toContain('Plan 1')
    expect(wrapper.get('[data-testid="subscription-summary"]').text()).toContain('Plan 1')
    fetch.mockResolvedValueOnce([])
    await wrapper.get('[data-refresh]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="subscription-summary"]').exists()).toBe(false)
    expect(wrapper.findAll('h2').map((h) => h.text())).toEqual(['快捷操作', '联系我们'])
  })

  // The first request fails and a subsequent response contains only
  // a queued grant. Both states must keep contact information and shortcuts
  // available without a misleading quota summary or a disabled payment link.
  it('retains the original layout after failure and for pending-only accounts', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const fetch = vi
      .spyOn(subscriptionsAPI, 'getActiveSubscriptions')
      .mockRejectedValueOnce(new Error('offline'))
    useAppStore().cachedPublicSettings = { payment_enabled: false } as PublicSettings
    const preload = useSubscriptionStore().fetchActiveSubscriptions()
    const wrapper = mountDashboard()
    await expect(preload).rejects.toThrow('offline')
    expect(wrapper.findAll('h2').map((h) => h.text())).toEqual(['快捷操作', '联系我们'])
    fetch.mockResolvedValueOnce([grant(1, { status: 'pending' })])
    await wrapper.get('[data-refresh]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="subscription-summary"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="purchase-quick-action"]').exists()).toBe(false)
    expect(wrapper.findAll('h2').map((h) => h.text())).toEqual(['快捷操作', '联系我们'])
  })

  // Users can change their motion preference while the dashboard stays
  // mounted. The shortcut must focus the preview and honor that preference
  // on each subsequent activation.
  it('moves focus and scrolls to the card with the current motion preference', async () => {
    const motion = mockMotionEnvironment()
    useSubscriptionStore().activeSubscriptions = [grant(1)]
    const wrapper = mountDashboard()
    const card = wrapper.get('#dashboard-subscriptions').element
    card.scrollIntoView = vi.fn()
    const summary = wrapper.get('[data-testid="subscription-summary"]')
    await summary.trigger('click')
    expect(document.activeElement).toBe(card)
    expect(card.scrollIntoView).toHaveBeenCalledWith({ behavior: 'smooth', block: 'start' })
    motion.reduce(true)
    await summary.trigger('click')
    expect(card.scrollIntoView).toHaveBeenLastCalledWith({ behavior: 'auto', block: 'start' })
  })
})
