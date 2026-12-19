import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { reactive } from 'vue'

import App from '@/App.vue'

// App.spec.ts verifies announcement popup visibility in the shared application shell
// across public and console destinations. Route and store doubles isolate popup mounting
// from authentication requests. The actual shell runs its mount lifecycle before
// assertions compare public landing destinations with the dashboard.

// mocks supplies route and store state before module evaluation; each case selects a
// destination while asynchronous startup requests resolve through controlled spies.
const mocks = vi.hoisted(() => ({
  route: {
    path: '/home',
    fullPath: '/home',
    name: 'Home' as string | undefined,
    meta: {} as Record<string, unknown>,
  },
  router: {
    afterEach: vi.fn(),
    replace: vi.fn(),
  },
  appStore: {
    cachedPublicSettings: null,
    siteLogo: '',
    siteName: 'Test Site',
    fetchPublicSettings: vi.fn(),
    resetVersionState: vi.fn(),
  },
  authStore: {
    isAuthenticated: true,
    isAdmin: false,
    user: { id: 1 } as { id: number } | null,
  },
  subscriptionStore: {
    fetchActiveSubscriptions: vi.fn(),
    startPolling: vi.fn(),
    clear: vi.fn(),
  },
  announcementStore: {
    fetchAnnouncements: vi.fn(),
    reset: vi.fn(),
  },
  adminSettingsStore: {
    customMenuItems: [] as unknown[],
    fetch: vi.fn(),
    reset: vi.fn(),
  },
  paymentStore: {
    reset: vi.fn(),
  },
  getSetupStatus: vi.fn(),
  resetProtocolCapabilitiesCache: vi.fn(),
}))

vi.mock('vue-router', () => ({
  RouterView: { template: '<div data-testid="router-view"></div>' },
  useRoute: () => mocks.route,
  useRouter: () => mocks.router,
}))

let reactiveAuthStore: typeof mocks.authStore

vi.mock('@/stores/app', () => ({
  useAppStore: () => mocks.appStore,
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => reactiveAuthStore,
}))

vi.mock('@/stores/subscriptions', () => ({
  useSubscriptionStore: () => mocks.subscriptionStore,
}))

vi.mock('@/stores/announcements', () => ({
  useAnnouncementStore: () => mocks.announcementStore,
}))

vi.mock('@/stores/adminSettings', () => ({
  useAdminSettingsStore: () => mocks.adminSettingsStore,
}))

vi.mock('@/stores/payment', () => ({
  usePaymentStore: () => mocks.paymentStore,
}))

vi.mock('@/stores/plugins', () => ({ usePluginsStore: () => ({ plugins: [] }) }))

vi.mock('@/api/setup', () => ({
  getSetupStatus: (...args: unknown[]) => mocks.getSetupStatus(...args),
}))

vi.mock('@/api/admin/protocolCapabilities', () => ({
  resetProtocolCapabilitiesCache: (...args: unknown[]) =>
    mocks.resetProtocolCapabilitiesCache(...args),
}))

vi.mock('@/router/title', () => ({
  resolveRouteDocumentTitle: () => 'Test Site',
  applyDocumentTitle: vi.fn(() => 'Test Site'),
}))

vi.mock('@/components/announcements/AnnouncementPopup.vue', () => ({
  default: {
    name: 'AnnouncementPopup',
    template: '<div data-testid="announcement-popup"></div>',
  },
}))

// mountApp selects a mocked route and mounts the actual application shell. The global
// search palette is stubbed because these cases cover shell surfaces and install no i18n.
// The caller awaits startup promises and owns unmounting the returned wrapper so shell
// event listeners are released.
function mountApp(path: string, name?: string) {
  mocks.route.path = path
  mocks.route.fullPath = path
  mocks.route.name = name

  return mount(App, {
    global: {
      stubs: {
        NavigationProgress: true,
        Toast: true,
        GlobalSearchPalette: true,
      },
    },
  })
}

describe('App announcement popup visibility', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    reactiveAuthStore = reactive({
      isAuthenticated: true,
      isAdmin: false,
      user: { id: 1 } as { id: number } | null,
    })
    mocks.getSetupStatus.mockResolvedValue({ needs_setup: false })
    mocks.appStore.fetchPublicSettings.mockResolvedValue(undefined)
    mocks.subscriptionStore.fetchActiveSubscriptions.mockResolvedValue(undefined)
    mocks.adminSettingsStore.fetch.mockResolvedValue(undefined)
  })

  afterEach(() => {
    vi.useRealTimers()
    document.body.style.overflow = ''
  })

  // An authenticated shell mounts at the root or named Home destination. The global
  // announcement popup stays absent on both public-facing destinations after
  // asynchronous mounting work settles.
  it.each([
    ['/', undefined],
    ['/home', 'Home'],
  ])('已登录用户访问门面路由 %s 时不挂载公告弹窗', async (path, name) => {
    const wrapper = mountApp(path, name)
    await flushPromises()

    expect(wrapper.find('[data-testid="announcement-popup"]').exists()).toBe(false)

    wrapper.unmount()
  })

  // An authenticated shell mounts at the dashboard destination. The global announcement
  // popup remains mounted after startup work settles so console announcements can be
  // presented there.
  it('进入 dashboard 后保留公告弹窗挂载', async () => {
    const wrapper = mountApp('/dashboard', 'Dashboard')
    await flushPromises()

    expect(wrapper.find('[data-testid="announcement-popup"]').exists()).toBe(true)

    wrapper.unmount()
  })

  // Cancels the three-second delayed announcement timer when the user logs out
  // before it fires, and resets all user- and admin-scoped caches.
  it('cancels the fresh-login announcement timer and resets caches on logout', async () => {
    vi.useFakeTimers()
    reactiveAuthStore.isAuthenticated = false
    reactiveAuthStore.user = null
    const wrapper = mountApp('/dashboard', 'Dashboard')
    await flushPromises()
    vi.clearAllMocks()

    reactiveAuthStore.isAuthenticated = true
    reactiveAuthStore.user = { id: 1 }
    await flushPromises()
    expect(mocks.announcementStore.fetchAnnouncements).not.toHaveBeenCalled()

    reactiveAuthStore.isAuthenticated = false
    reactiveAuthStore.user = null
    await flushPromises()
    expect(mocks.subscriptionStore.clear).toHaveBeenCalledTimes(1)
    expect(mocks.announcementStore.reset).toHaveBeenCalledTimes(1)
    expect(mocks.adminSettingsStore.reset).toHaveBeenCalledTimes(1)
    expect(mocks.paymentStore.reset).toHaveBeenCalledTimes(1)
    expect(mocks.appStore.resetVersionState).toHaveBeenCalledTimes(1)
    expect(mocks.resetProtocolCapabilitiesCache).toHaveBeenCalledTimes(1)

    vi.advanceTimersByTime(3500)
    expect(mocks.announcementStore.fetchAnnouncements).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  // Switching directly from one user ID to another clears cached stores before
  // starting the next user's reads.
  it('resets caches when user ID changes directly', async () => {
    const wrapper = mountApp('/dashboard', 'Dashboard')
    await flushPromises()
    vi.clearAllMocks()

    reactiveAuthStore.user = { id: 2 }
    await flushPromises()
    expect(mocks.adminSettingsStore.reset).toHaveBeenCalledTimes(1)
    expect(mocks.paymentStore.reset).toHaveBeenCalledTimes(1)
    expect(mocks.subscriptionStore.clear).toHaveBeenCalledTimes(1)
    expect(mocks.announcementStore.reset).toHaveBeenCalledTimes(1)
    expect(mocks.appStore.resetVersionState).toHaveBeenCalledTimes(1)
    expect(mocks.resetProtocolCapabilitiesCache).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })
})
