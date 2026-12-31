import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { setActivePinia, createPinia } from 'pinia'
import { useAppStore } from '@/stores/app'
import { checkUpdates } from '@/api/admin/system'
import { getPublicSettings } from '@/api/auth'
import type { PublicSettings } from '@/api/settings.types'
import { i18n } from '@/i18n'

// app.spec.ts verifies shared notifications, sidebar state, and locale-aware
// public settings caching. Fake timers drive toast dismissal and deferred
// promises expose overlapping settings requests. Fixtures vary language and browser
// injection independently to protect the settings cache decisions made before mounting.

// createDeferred exposes a promise and its completion controls for settings concurrency
// tests. The test resolves or rejects it after asserting that all overlapping callers
// are still waiting.
function createDeferred<T>() {
  let resolve!: (value: T | PromiseLike<T>) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((resolvePromise, rejectPromise) => {
    resolve = resolvePromise
    reject = rejectPromise
  })

  return { promise, resolve, reject }
}

// createPublicSettings builds a complete public configuration fixture with caller-
// supplied overrides applied last. Each call creates fresh default arrays, while
// overrides are assigned shallowly and retain caller-supplied array or object identity.
// Tests reusing mutable overrides share those values across fixtures.
function createPublicSettings(overrides: Partial<PublicSettings> = {}): PublicSettings {
  return {
    locale: 'en',
    registration_enabled: false,
    email_verify_enabled: false,
    force_email_on_third_party_signup: false,
    registration_email_suffix_whitelist: [],
    registration_email_domain_quota_enabled: false,
    promo_code_enabled: true,
    password_reset_enabled: false,
    invitation_code_enabled: false,
    turnstile_enabled: false,
    turnstile_site_key: '',
    site_name: 'Test Site',
    site_logo: '',
    site_subtitle: '',
    contact_info: '',
    doc_url: '',
    home_content: '',
    hide_ccs_import_button: false,
    payment_enabled: false,
    risk_control_enabled: false,
    table_default_page_size: 20,
    table_page_size_options: [10, 20, 50, 100],
    custom_menu_items: [],
    api_endpoints: [],
    linuxdo_oauth_enabled: false,
    wechat_oauth_enabled: false,
    oidc_oauth_enabled: false,
    oidc_oauth_provider_name: 'OIDC',
    github_oauth_enabled: false,
    google_oauth_enabled: false,
    backend_mode_enabled: false,
    version: '1.0.0',
    balance_low_notify_enabled: false,
    provider_quota_notify_enabled: false,
    balance_low_notify_threshold: 0,
    channel_monitor_enabled: true,
    channel_monitor_default_interval_seconds: 60,
    available_channels_enabled: false,
    service_quota_enabled: false,
    affiliate_enabled: false,
    ...overrides,
  }
}
vi.mock('@/api/admin/system', () => ({
  checkUpdates: vi.fn(),
}))

vi.mock('@/api/auth', () => ({
  getPublicSettings: vi.fn(),
}))

describe('useAppStore', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    i18n.global.locale.value = 'en'
    vi.useFakeTimers()
    localStorage.clear()
    vi.mocked(getPublicSettings).mockReset()
    // Remove prior injected configuration before each case so a cached browser value
    // cannot bypass the request behavior under test.
    delete (window as any).__APP_CONFIG__
  })

  afterEach(() => {
    vi.useRealTimers()
    localStorage.clear()
  })

  describe('Toast 消息管理', () => {
    // A success notification is added through the convenience action. The stored record
    // keeps its success type and original message, and returns a dismissal identifier.
    it('showSuccess 创建 success 类型 toast', () => {
      const store = useAppStore()
      const id = store.showSuccess('操作成功')

      expect(id).toMatch(/^toast-/)
      expect(store.toasts).toHaveLength(1)
      expect(store.toasts[0].type).toBe('success')
      expect(store.toasts[0].message).toBe('操作成功')
    })

    // An error notification is added through the convenience action. The stored record
    // retains the error type and supplied message for the global toast renderer.
    it('showError 创建 error 类型 toast', () => {
      const store = useAppStore()
      store.showError('出错了')

      expect(store.toasts).toHaveLength(1)
      expect(store.toasts[0].type).toBe('error')
      expect(store.toasts[0].message).toBe('出错了')
    })

    // A warning notification is added through the convenience action. The shared toast
    // list contains one warning record, protecting the helper's mapping to presentation
    // type.
    it('showWarning 创建 warning 类型 toast', () => {
      const store = useAppStore()
      store.showWarning('警告信息')

      expect(store.toasts).toHaveLength(1)
      expect(store.toasts[0].type).toBe('warning')
    })

    // An information notification is added through the convenience action. The shared
    // toast list contains one information record, protecting the helper's mapping to
    // presentation type.
    it('showInfo 创建 info 类型 toast', () => {
      const store = useAppStore()
      store.showInfo('提示信息')

      expect(store.toasts).toHaveLength(1)
      expect(store.toasts[0].type).toBe('info')
    })

    // A notification is created with an explicit three-second duration. Advancing the
    // fake clock to that deadline removes it from the shared toast list.
    it('toast 在指定 duration 后自动消失', () => {
      const store = useAppStore()
      store.showSuccess('临时消息', 3000)

      expect(store.toasts).toHaveLength(1)

      vi.advanceTimersByTime(3000)

      expect(store.toasts).toHaveLength(0)
    })

    // Two different notifications are active and one identifier is dismissed. The
    // matching record is removed while the other notification remains available to the
    // renderer.
    it('hideToast 移除指定 toast', () => {
      const store = useAppStore()
      const id = store.showSuccess('消息1')
      store.showError('消息2')

      expect(store.toasts).toHaveLength(2)

      store.hideToast(id)

      expect(store.toasts).toHaveLength(1)
      expect(store.toasts[0].type).toBe('error')
    })

    // Several notifications are created consecutively in one store instance. Their
    // returned identifiers differ, allowing later dismissal callbacks to address the
    // intended notification record.
    it('多个 toast 的 ID 唯一', () => {
      const store = useAppStore()
      const id1 = store.showSuccess('消息1')
      const id2 = store.showSuccess('消息2')
      const id3 = store.showSuccess('消息3')

      expect(id1).not.toBe(id2)
      expect(id2).not.toBe(id3)
    })
  })

  describe('侧边栏管理', () => {
    // The shared sidebar scroll position starts at zero. Consumers can write a
    // remembered offset and later reset it, preserving the writable restoration state.
    it('sidebarScrollTop 默认为 0 且可读写', () => {
      const store = useAppStore()
      expect(store.sidebarScrollTop).toBe(0)

      store.sidebarScrollTop = 256
      expect(store.sidebarScrollTop).toBe(256)

      store.sidebarScrollTop = 0
      expect(store.sidebarScrollTop).toBe(0)
    })

    // The mobile sidebar starts closed and is toggled twice. Shared visibility opens on
    // the first toggle and closes on the second toggle for layout consumers.
    it('toggleMobileSidebar 切换移动端状态', () => {
      const store = useAppStore()
      expect(store.mobileOpen).toBe(false)

      store.toggleMobileSidebar()
      expect(store.mobileOpen).toBe(true)

      store.toggleMobileSidebar()
      expect(store.mobileOpen).toBe(false)
    })
  })

  describe('公开设置加载', () => {
    // A failed refresh keeps the last branding but blocks exports until retry.
    it('distinguishes pending, unavailable, and empty endpoint lists', async () => {
      const store = useAppStore()
      const source = createPublicSettings({
        api_endpoints: [{ id: 'a', name: 'API', description: '', endpoint: '/v1' }],
      })
      vi.mocked(getPublicSettings)
        .mockResolvedValueOnce(source)
        .mockRejectedValueOnce(new Error('network'))
        .mockResolvedValueOnce(createPublicSettings())
      await store.fetchPublicSettings()
      expect(store.apiEndpoints?.[0].endpoint).toBe(window.location.origin + '/v1')
      const refresh = store.fetchPublicSettings(true)
      expect(store.apiEndpoints).toBeUndefined()
      await refresh
      expect(store.apiEndpoints).toBeNull()
      expect(store.cachedPublicSettings?.site_name).toEqual(source.site_name)
      await store.fetchPublicSettings(true)
      expect(store.apiEndpoints).toEqual([])
    })

    // Ordinary concurrent settings calls share one API request, while a forced call
    // starts a new request whose generation supersedes the earlier stale response.
    it('普通并发调用复用同一请求，force 启动新请求并覆盖旧响应', async () => {
      const firstDeferred = createDeferred<PublicSettings>()
      const forcedDeferred = createDeferred<PublicSettings>()
      vi.mocked(getPublicSettings)
        .mockReturnValueOnce(firstDeferred.promise)
        .mockReturnValueOnce(forcedDeferred.promise)
      const stale = createPublicSettings({ site_name: 'Stale Site', payment_enabled: false })
      const fresh = createPublicSettings({ site_name: 'Fresh Site', payment_enabled: true })
      const store = useAppStore()

      const first = store.fetchPublicSettings()
      const second = store.fetchPublicSettings()
      expect(getPublicSettings).toHaveBeenCalledTimes(1)

      const forced = store.fetchPublicSettings(true)
      expect(getPublicSettings).toHaveBeenCalledTimes(2)

      forcedDeferred.resolve(fresh)
      await expect(forced).resolves.toEqual(fresh)
      expect(store.siteName).toBe('Fresh Site')
      expect(store.cachedPublicSettings?.payment_enabled).toBe(true)

      // Resolving the superseded earlier request later must not overwrite fresh settings.
      firstDeferred.resolve(stale)
      await Promise.all([first, second])
      expect(store.siteName).toBe('Fresh Site')
      expect(store.publicSettingsLoaded).toBe(true)
      expect(store.cachedPublicSettings?.payment_enabled).toBe(true)
    })

    // A forced settings refresh starts after initial settings have been cached. An
    // ordinary concurrent caller awaits the refresh result, and subsequent reads reuse
    // the replacement.
    it('force 在无活动请求时绕过缓存，刷新期间的普通调用等待刷新结果', async () => {
      const initial = createPublicSettings({ site_name: 'Initial Site' })
      vi.mocked(getPublicSettings).mockResolvedValueOnce(initial)
      const store = useAppStore()
      await store.fetchPublicSettings()

      const deferred = createDeferred<PublicSettings>()
      const updated = createPublicSettings({ site_name: 'Updated Site' })
      vi.mocked(getPublicSettings).mockReturnValueOnce(deferred.promise)

      const refresh = store.fetchPublicSettings(true)
      const duringRefresh = store.fetchPublicSettings()

      expect(getPublicSettings).toHaveBeenCalledTimes(2)

      deferred.resolve(updated)
      await expect(Promise.all([refresh, duringRefresh])).resolves.toEqual([updated, updated])
      expect(store.siteName).toBe('Updated Site')

      await expect(store.fetchPublicSettings()).resolves.toEqual(updated)
      expect(getPublicSettings).toHaveBeenCalledTimes(2)
    })

    // Two settings callers share an API request that rejects. Both resolve to null, and
    // the store keeps settings unloaded with no cached public configuration.
    it('并发请求失败时所有调用得到 null，且不会标记设置已加载', async () => {
      const deferred = createDeferred<PublicSettings>()
      vi.mocked(getPublicSettings).mockReturnValue(deferred.promise)
      const consoleError = vi.spyOn(console, 'error').mockImplementation(() => undefined)
      const store = useAppStore()

      const first = store.fetchPublicSettings()
      const second = store.fetchPublicSettings()
      deferred.reject(new Error('network unavailable'))

      await expect(Promise.all([first, second])).resolves.toEqual([null, null])
      expect(getPublicSettings).toHaveBeenCalledTimes(1)
      expect(store.publicSettingsLoaded).toBe(false)
      expect(store.cachedPublicSettings).toBeNull()
      consoleError.mockRestore()
    })

    // Account restoration changes language after injected settings were applied. The
    // next read fetches translated configuration, updates branding and injection, then
    // reuses the matching cache.
    it('账户语言在组件挂载前恢复时，重新读取首屏配置', async () => {
      window.__APP_CONFIG__ = createPublicSettings({ locale: 'en', site_name: 'English site' })
      const store = useAppStore()
      store.initFromInjectedConfig()
      i18n.global.locale.value = 'zh-Hans'
      const translated = createPublicSettings({ locale: 'zh-Hans', site_name: '中文站点' })
      vi.mocked(getPublicSettings).mockResolvedValue(translated)

      await expect(store.fetchPublicSettings()).resolves.toEqual(translated)
      expect(store.siteName).toBe('中文站点')
      expect(window.__APP_CONFIG__?.locale).toBe('zh-Hans')
      await store.fetchPublicSettings()
      expect(getPublicSettings).toHaveBeenCalledTimes(1)
    })

    // Injected configuration has a different language from the current locale. The first
    // read requests current-language settings and publishes their site name instead of
    // using the injection.
    it('首次读取时跳过语言不匹配的注入配置', async () => {
      window.__APP_CONFIG__ = createPublicSettings({ locale: 'zh-Hans', site_name: '中文站点' })
      const english = createPublicSettings({ locale: 'en', site_name: 'English site' })
      vi.mocked(getPublicSettings).mockResolvedValue(english)
      const store = useAppStore()

      await expect(store.fetchPublicSettings()).resolves.toEqual(english)
      expect(getPublicSettings).toHaveBeenCalledTimes(1)
      expect(store.siteName).toBe('English site')
    })

    // Injected configuration already matches the active locale before the first read.
    // The store returns that configuration directly and avoids issuing a public-settings
    // API request.
    it('复用当前语言的注入配置', async () => {
      const settings = createPublicSettings()
      window.__APP_CONFIG__ = settings
      const store = useAppStore()

      await expect(store.fetchPublicSettings()).resolves.toEqual(settings)
      expect(getPublicSettings).not.toHaveBeenCalled()
    })

    // Browser-injected branding exists before store initialization. Synchronous
    // initialization publishes its name, logo, and version, returns true, and marks
    // public settings loaded for consumers.
    it('从 window.__APP_CONFIG__ 初始化', () => {
      const windowAny = window as any
      windowAny.__APP_CONFIG__ = {
        site_name: 'TestSite',
        site_logo: '/logo.png',
        version: '1.0.0',
        contact_info: 'test@test.com',
        doc_url: 'https://docs.test.com',
      }

      const store = useAppStore()
      const result = store.initFromInjectedConfig()

      expect(result).toBe(true)
      expect(store.siteName).toBe('TestSite')
      expect(store.siteLogo).toBe('/logo.png')
      expect(store.siteVersion).toBe('1.0.0')
      expect(store.publicSettingsLoaded).toBe(true)
    })

    // No browser-injected configuration exists during startup. Synchronous
    // initialization returns false and leaves the public-settings loaded marker unset so
    // normal loading can proceed.
    it('无注入配置时返回 false', () => {
      const store = useAppStore()
      const result = store.initFromInjectedConfig()

      expect(result).toBe(false)
      expect(store.publicSettingsLoaded).toBe(false)
    })

    it('retries a failed release lookup and caches the next successful response', async () => {
      const store = useAppStore()
      const version = {
        current_version: '1.0.0',
        latest_version: '1.0.0',
        has_update: false,
        build_type: 'release',
        cached: false,
      }
      vi.mocked(checkUpdates)
        .mockResolvedValueOnce({ ...version, warning: 'offline' })
        .mockResolvedValueOnce(version)
      await store.fetchVersion()
      expect(store.versionCheckFailed).toBe(true)
      expect(store.versionLoaded).toBe(false)
      await store.fetchVersion()
      expect(store.versionCheckFailed).toBe(false)
      expect(await store.fetchVersion()).toMatchObject({ cached: true })
    })

    // resetVersionState clears cached release details and drops any in-flight check.
    it('resetVersionState clears cached release fields and invalidates versionLoaded', async () => {
      const store = useAppStore()
      store.versionLoaded = true
      store.hasUpdate = true
      store.currentVersion = '1.0.0'
      store.latestVersion = '1.1.0'
      store.releaseInfo = { version: '1.1.0' } as any

      store.resetVersionState()

      expect(store.versionLoaded).toBe(false)
      expect(store.hasUpdate).toBe(false)
      expect(store.currentVersion).toBe('')
      expect(store.latestVersion).toBe('')
      expect(store.releaseInfo).toBeNull()
      expect('clearPublicSettingsCache' in store).toBe(false)
    })

    // A forced settings read returns updated table defaults and choices. The browser
    // injection receives those values while table preference storage keys remain
    // untouched by this settings operation.
    it('fetchPublicSettings(force) 会同步更新运行时注入配置', async () => {
      vi.mocked(getPublicSettings).mockResolvedValue({
        registration_enabled: false,
        email_verify_enabled: false,
        registration_email_suffix_whitelist: [],
        promo_code_enabled: true,
        password_reset_enabled: false,
        invitation_code_enabled: false,
        turnstile_enabled: false,
        turnstile_site_key: '',
        site_name: 'Updated Site',
        site_logo: '',
        site_subtitle: '',
        contact_info: '',
        doc_url: '',
        home_content: '',
        hide_ccs_import_button: false,
        purchase_subscription_enabled: false,
        purchase_subscription_url: '',
        table_default_page_size: 1000,
        table_page_size_options: [20, 100, 1000],
        custom_menu_items: [],
        api_endpoints: [],
        linuxdo_oauth_enabled: false,
        backend_mode_enabled: false,
        version: '1.0.0',
      })

      const store = useAppStore()
      await store.fetchPublicSettings(true)

      expect((window as any).__APP_CONFIG__.table_default_page_size).toBe(1000)
      expect((window as any).__APP_CONFIG__.table_page_size_options).toEqual([20, 100, 1000])
      expect(localStorage.getItem('table-page-size')).toBeNull()
      expect(localStorage.getItem('table-page-size-source')).toBeNull()
    })
  })
})
