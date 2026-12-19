import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { setActivePinia, createPinia } from 'pinia'
import { useAuthStore } from '@/stores/auth'

// auth.spec.ts verifies authentication publication, persisted restoration, pending
// external sign-in, and account role selectors. Endpoint spies provide session responses
// while fake timers hold background polling. Assertions check both reactive identity and
// browser storage, including pending authentication that can survive a failed
// registration.

// Authentication endpoint spies control successful responses and failures independently;
// each test uses a fresh Pinia store and isolated browser session storage.
const mockLogin = vi.fn()
const mockLogin2FA = vi.fn()
const mockLogout = vi.fn()
const mockGetCurrentUser = vi.fn()
const mockRegister = vi.fn()
const mockRefreshToken = vi.fn()

vi.mock('@/api', () => ({
  authAPI: {
    login: (...args: any[]) => mockLogin(...args),
    login2FA: (...args: any[]) => mockLogin2FA(...args),
    logout: (...args: any[]) => mockLogout(...args),
    getCurrentUser: (...args: any[]) => mockGetCurrentUser(...args),
    register: (...args: any[]) => mockRegister(...args),
    refreshToken: (...args: any[]) => mockRefreshToken(...args),
  },
  isTotp2FARequired: (response: any) => response?.requires_2fa === true,
}))

// Account fixtures distinguish ordinary and administrator roles while sharing profile
// fields used by session serialization and the role selectors.
const fakeUser = {
  id: 1,
  username: 'testuser',
  email: 'test@example.com',
  role: 'user' as const,
  balance: 100,
  concurrency: 5,
  status: 'active' as const,
  allowed_groups: null,
  created_at: '2024-01-01',
  updated_at: '2024-01-01',
}

const fakeAdminUser = {
  ...fakeUser,
  id: 2,
  username: 'admin',
  email: 'admin@example.com',
  role: 'admin' as const,
}

// fakeAuthResponse supplies access credentials, renewal credentials, and a one-hour
// expiry used to exercise successful session publication and persistence.
const fakeAuthResponse = {
  access_token: 'test-token-123',
  refresh_token: 'refresh-token-456',
  expires_in: 3600,
  token_type: 'Bearer',
  user: { ...fakeUser },
}

describe('useAuthStore', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    localStorage.clear()
    vi.useFakeTimers()
    vi.clearAllMocks()
  })

  afterEach(() => {
    vi.restoreAllMocks()
    vi.useRealTimers()
  })

  describe('login', () => {
    // A successful password response includes credentials and a user profile. The store
    // publishes authenticated state and persists the access token and serialized user.
    it('成功登录后设置 token 和 user', async () => {
      mockLogin.mockResolvedValue(fakeAuthResponse)
      const store = useAuthStore()

      await store.login({ email: 'test@example.com', password: '123456' })

      expect(store.token).toBe('test-token-123')
      expect(store.user).toEqual(fakeUser)
      expect(store.isAuthenticated).toBe(true)
      expect(localStorage.getItem('auth_token')).toBe('test-token-123')
      expect(localStorage.getItem('auth_user')).toBe(JSON.stringify(fakeUser))
    })

    // Password authentication rejects invalid credentials from the API. The store
    // propagates that error while leaving token, user, and the authenticated selector
    // cleared.
    it('登录失败时清除状态并抛出错误', async () => {
      mockLogin.mockRejectedValue(new Error('Invalid credentials'))
      const store = useAuthStore()

      await expect(store.login({ email: 'test@example.com', password: 'wrong' })).rejects.toThrow(
        'Invalid credentials',
      )

      expect(store.token).toBeNull()
      expect(store.user).toBeNull()
      expect(store.isAuthenticated).toBe(false)
    })

    // The password endpoint can request a second authentication factor. The challenge
    // response reaches the caller while access credentials and authenticated state
    // remain unset.
    it('需要 2FA 时返回响应但不设置认证状态', async () => {
      const twoFAResponse = { requires_2fa: true, temp_token: 'temp-123' }
      mockLogin.mockResolvedValue(twoFAResponse)
      const store = useAuthStore()

      const result = await store.login({ email: 'test@example.com', password: '123456' })

      expect(result).toEqual(twoFAResponse)
      expect(store.token).toBeNull()
      expect(store.isAuthenticated).toBe(false)
    })
  })

  describe('login2FA', () => {
    // A valid temporary token and TOTP code complete sign-in. The API receives both
    // supplied values, and the returned user matches the published account.
    it('2FA 验证成功后设置认证状态', async () => {
      mockLogin2FA.mockResolvedValue(fakeAuthResponse)
      const store = useAuthStore()

      const user = await store.login2FA('temp-123', '654321')

      expect(store.token).toBe('test-token-123')
      expect(store.user).toEqual(fakeUser)
      expect(user).toEqual(fakeUser)
      expect(mockLogin2FA).toHaveBeenCalledWith({
        temp_token: 'temp-123',
        totp_code: '654321',
      })
    })

    // The second-factor endpoint rejects an invalid TOTP code. The error reaches the
    // form while the store remains unauthenticated with no access token published.
    it('2FA 验证失败时清除状态并抛出错误', async () => {
      mockLogin2FA.mockRejectedValue(new Error('Invalid TOTP'))
      const store = useAuthStore()

      await expect(store.login2FA('temp-123', '000000')).rejects.toThrow('Invalid TOTP')
      expect(store.token).toBeNull()
      expect(store.isAuthenticated).toBe(false)
    })
  })

  describe('logout', () => {
    // A user signs in before requesting server logout. Successful logout clears reactive
    // identity and all persisted access, refresh, user, and token-expiry records.
    it('注销后清除所有状态和 localStorage', async () => {
      mockLogin.mockResolvedValue(fakeAuthResponse)
      mockLogout.mockResolvedValue(undefined)
      const store = useAuthStore()
      await store.login({ email: 'test@example.com', password: '123456' })
      expect(store.isAuthenticated).toBe(true)
      await store.logout()

      expect(store.token).toBeNull()
      expect(store.user).toBeNull()
      expect(store.isAuthenticated).toBe(false)
      expect(localStorage.getItem('auth_token')).toBeNull()
      expect(localStorage.getItem('auth_user')).toBeNull()
      expect(localStorage.getItem('refresh_token')).toBeNull()
      expect(localStorage.getItem('token_expires_at')).toBeNull()
    })
  })

  describe('checkAuth', () => {
    // Browser storage contains a valid access token and serialized user. Initial
    // restoration publishes both immediately and exposes authenticated state before the
    // background refresh completes.
    it('从 localStorage 恢复持久化状态', () => {
      localStorage.setItem('auth_token', 'saved-token')
      localStorage.setItem('auth_user', JSON.stringify(fakeUser))
      mockGetCurrentUser.mockResolvedValue({ data: fakeUser })

      const store = useAuthStore()
      store.checkAuth()

      expect(store.token).toBe('saved-token')
      expect(store.user).toEqual(fakeUser)
      expect(store.isAuthenticated).toBe(true)
    })

    // An empty browser store has no session to restore. Calling initial restoration
    // leaves the token and user empty and the authenticated selector false.
    it('localStorage 无数据时保持未认证状态', () => {
      const store = useAuthStore()
      store.checkAuth()

      expect(store.token).toBeNull()
      expect(store.user).toBeNull()
      expect(store.isAuthenticated).toBe(false)
    })

    // Browser storage contains a token with malformed user JSON. Restoration clears
    // partial authentication and removes the saved token so a broken session is not
    // retained.
    it('localStorage 中用户数据损坏时清除状态', () => {
      localStorage.setItem('auth_token', 'saved-token')
      localStorage.setItem('auth_user', 'invalid-json{{{')

      const store = useAuthStore()
      store.checkAuth()

      expect(store.token).toBeNull()
      expect(store.user).toBeNull()
      expect(localStorage.getItem('auth_token')).toBeNull()
    })

    // A persisted session includes refresh credentials and a future expiry timestamp.
    // Restoration accepts those records and keeps the valid user session authenticated
    // for navigation.
    it('恢复 refresh token 和过期时间', () => {
      const futureTs = String(Date.now() + 3600_000)
      localStorage.setItem('auth_token', 'saved-token')
      localStorage.setItem('auth_user', JSON.stringify(fakeUser))
      localStorage.setItem('refresh_token', 'saved-refresh')
      localStorage.setItem('token_expires_at', futureTs)

      mockGetCurrentUser.mockResolvedValue({ data: fakeUser })

      const store = useAuthStore()
      store.checkAuth()

      expect(store.isAuthenticated).toBe(true)
    })

    // Browser storage contains an incomplete external authentication session.
    // Restoration exposes its token field, provider, and redirect while making pending-
    // session availability visible to the caller.
    it('恢复持久化 pending auth session', () => {
      localStorage.setItem(
        'pending_auth_session',
        JSON.stringify({
          token: 'pending-token',
          token_field: 'pending_auth_token',
          provider: 'wechat',
          redirect: '/profile',
        }),
      )

      const store = useAuthStore()
      store.checkAuth()

      expect(store.hasPendingAuthSession).toBe(true)
      expect(store.pendingAuthSession).toEqual({
        token: 'pending-token',
        token_field: 'pending_auth_token',
        provider: 'wechat',
        redirect: '/profile',
      })
    })
  })

  describe('pending auth session', () => {
    // A pending external authentication session is assigned and then cleared. Both
    // operations update the observable pending marker and the corresponding serialized
    // browser storage record.
    it('persists and clears pending auth session state', () => {
      const store = useAuthStore()

      store.setPendingAuthSession({
        token: 'pending-token',
        token_field: 'pending_auth_token',
        provider: 'wechat',
        redirect: '/profile',
      })

      expect(store.hasPendingAuthSession).toBe(true)
      expect(JSON.parse(localStorage.getItem('pending_auth_session') || 'null')).toEqual({
        token: 'pending-token',
        token_field: 'pending_auth_token',
        provider: 'wechat',
        redirect: '/profile',
      })

      store.clearPendingAuthSession()

      expect(store.hasPendingAuthSession).toBe(false)
      expect(localStorage.getItem('pending_auth_session')).toBeNull()
    })

    // A pending OAuth adoption session has an empty token but valid provider context. A
    // fresh store restores its hints and pending state while remaining unauthenticated.
    it('restores a persisted pending oauth session without requiring a token value', () => {
      const firstStore = useAuthStore()

      firstStore.setPendingAuthSession({
        token: '',
        token_field: 'pending_oauth_token',
        provider: 'oidc',
        redirect: '/welcome',
        adoption_required: true,
        suggested_display_name: 'OIDC Nick',
      })

      setActivePinia(createPinia())
      const restoredStore = useAuthStore()
      restoredStore.checkAuth()

      expect(restoredStore.isAuthenticated).toBe(false)
      expect(restoredStore.hasPendingAuthSession).toBe(true)
      expect(restoredStore.pendingAuthSession).toEqual({
        token: '',
        token_field: 'pending_oauth_token',
        provider: 'oidc',
        redirect: '/welcome',
        adoption_required: true,
        suggested_display_name: 'OIDC Nick',
        suggested_avatar_url: undefined,
      })
    })

    // Registration fails while an external authentication session is pending. The
    // registration error propagates, and provider context remains available for the user
    // to retry completion.
    it('preserves pending auth session when registration fails', async () => {
      const store = useAuthStore()
      store.setPendingAuthSession({
        token: 'pending-token',
        token_field: 'pending_auth_token',
        provider: 'oidc',
        redirect: '/register',
      })
      mockRegister.mockRejectedValue(new Error('Register failed'))

      await expect(
        store.register({ email: 'user@example.com', password: 'secret-123' }),
      ).rejects.toThrow('Register failed')

      expect(store.hasPendingAuthSession).toBe(true)
      expect(store.pendingAuthSession).toEqual({
        token: 'pending-token',
        token_field: 'pending_auth_token',
        provider: 'oidc',
        redirect: '/register',
      })
    })
  })

  describe('isAdmin', () => {
    // A password response identifies the user as an administrator. After sign-in, the
    // role selector exposes administrator access based on the returned account role.
    it('管理员用户返回 true', async () => {
      const adminResponse = { ...fakeAuthResponse, user: { ...fakeAdminUser } }
      mockLogin.mockResolvedValue(adminResponse)
      const store = useAuthStore()

      await store.login({ email: 'admin@example.com', password: '123456' })

      expect(store.isAdmin).toBe(true)
    })

    // A password response identifies an ordinary authenticated user. Successful sign-in
    // retains that role, and the administrator selector remains false for protected
    // management navigation.
    it('普通用户返回 false', async () => {
      mockLogin.mockResolvedValue(fakeAuthResponse)
      const store = useAuthStore()

      await store.login({ email: 'test@example.com', password: '123456' })

      expect(store.isAdmin).toBe(false)
    })

    // A fresh store has no authenticated user record. Its administrator selector returns
    // false so an absent identity cannot be treated as an administrator account.
    it('未登录时返回 false', () => {
      const store = useAuthStore()
      expect(store.isAdmin).toBe(false)
    })
  })

  describe('refreshUser', () => {
    // A signed-in user receives an updated profile from the server. Refresh returns that
    // profile, publishes it reactively, and replaces the serialized browser user record.
    it('刷新用户数据并更新 localStorage', async () => {
      mockLogin.mockResolvedValue(fakeAuthResponse)
      const store = useAuthStore()
      await store.login({ email: 'test@example.com', password: '123456' })

      const updatedUser = { ...fakeUser, username: 'updated-name' }
      mockGetCurrentUser.mockResolvedValue({ data: updatedUser })

      const result = await store.refreshUser()

      expect(result).toEqual(updatedUser)
      expect(store.user).toEqual(updatedUser)
      expect(JSON.parse(localStorage.getItem('auth_user')!)).toEqual(updatedUser)
    })

    // A fresh store attempts a profile refresh without an access token. The operation
    // rejects with the authentication error before any current-user response can be
    // published.
    it('未认证时抛出错误', async () => {
      const store = useAuthStore()
      await expect(store.refreshUser()).rejects.toThrow('Not authenticated')
    })
  })

  describe('401 session invalidation wiring', () => {
    // Instantiating useAuthStore registers clearAuth with the shared API client so an
    // unrecoverable session-invalid 401 clears reactive state and stored tokens while
    // retaining an active pending external authentication session.
    it('clears reactive auth state via registered handler while preserving pending session', async () => {
      const { apiClient, setAuthSessionClearedHandler } = await import('@/api/client')
      mockLogin.mockResolvedValue({ ...fakeAuthResponse, refresh_token: undefined })
      const store = useAuthStore()
      await store.login({ email: 'test@example.com', password: '123456' })
      store.setPendingAuthSession({
        token: '',
        token_field: 'pending_oauth_token',
        provider: 'oidc',
      })

      const originalAdapter = apiClient.defaults.adapter
      const originalLocation = window.location
      Object.defineProperty(window, 'location', {
        value: { ...originalLocation, pathname: '/dashboard', href: '/dashboard' },
        writable: true,
      })
      apiClient.defaults.adapter = vi.fn(async (config) => {
        throw {
          config,
          code: 'ERR_BAD_REQUEST',
          response: { status: 401, data: { code: 'TOKEN_REVOKED' }, headers: {} },
        }
      })

      try {
        await expect(apiClient.get('/protected')).rejects.toMatchObject({ status: 401 })
        expect(store.isAuthenticated).toBe(false)
        expect(store.token).toBeNull()
        expect(store.user).toBeNull()
        expect(localStorage.getItem('auth_token')).toBeNull()
        expect(localStorage.getItem('auth_user')).toBeNull()
        expect(store.pendingAuthSession?.provider).toBe('oidc')
      } finally {
        apiClient.defaults.adapter = originalAdapter
        setAuthSessionClearedHandler(null)
        Object.defineProperty(window, 'location', {
          value: originalLocation,
          writable: true,
        })
      }
    })

    // Login persistence publishes refresh_token strictly after auth_user, auth_token,
    // and token_expires_at so peer tabs never observe partial credentials.
    it('writes refresh_token last when publishing login response', async () => {
      const writtenKeys: string[] = []
      const originalSetItem = Storage.prototype.setItem
      vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (
        this: Storage,
        key: string,
        value: string,
      ) {
        if (this === localStorage) writtenKeys.push(key)
        originalSetItem.call(this, key, value)
      })
      mockLogin.mockResolvedValue(fakeAuthResponse)
      const store = useAuthStore()

      await store.login({ email: 'test@example.com', password: '123456' })

      expect(writtenKeys).toEqual(['auth_user', 'auth_token', 'token_expires_at', 'refresh_token'])
    })

    // A 401 refresh handled by apiClient invokes the registered token-refresh
    // handler so authStore.token updates immediately for reactive consumers.
    it('syncs authStore.token when a 401 response refreshes tokens', async () => {
      const axios = (await import('axios')).default
      const { apiClient } = await import('@/api/client')
      Object.defineProperty(navigator, 'locks', { configurable: true, value: undefined })
      mockLogin.mockResolvedValue(fakeAuthResponse)
      const store = useAuthStore()
      await store.login({ email: 'test@example.com', password: '123456' })

      const originalAdapter = apiClient.defaults.adapter
      apiClient.defaults.adapter = vi
        .fn()
        .mockRejectedValueOnce({
          config: { url: '/protected', headers: { Authorization: 'Bearer test-token-123' } },
          code: 'ERR_BAD_REQUEST',
          response: { status: 401, data: { code: 'TOKEN_EXPIRED' }, headers: {} },
        })
        .mockResolvedValueOnce({
          status: 200,
          data: { code: 0, data: { ok: true } },
          headers: {},
          config: {},
          statusText: 'OK',
        })
      vi.spyOn(axios, 'post').mockResolvedValueOnce({
        data: {
          code: 0,
          data: {
            access_token: 'rotated-access-token',
            refresh_token: 'rotated-refresh-token',
            expires_in: 3600,
            token_type: 'Bearer',
          },
        },
      })

      try {
        await apiClient.get('/protected')
        expect(store.token).toBe('rotated-access-token')
        expect(localStorage.getItem('auth_token')).toBe('rotated-access-token')
      } finally {
        apiClient.defaults.adapter = originalAdapter
      }
    })

    // Cross-tab storage events update reactive tokens on rotation and clear the
    // session when another tab removes auth_token.
    it('synchronizes cross-tab token rotation and logout via storage events', async () => {
      mockLogin.mockResolvedValue(fakeAuthResponse)
      const store = useAuthStore()
      await store.login({ email: 'test@example.com', password: '123456' })

      localStorage.setItem('auth_token', 'peer-token-999')
      localStorage.setItem('token_expires_at', String(Date.now() + 7200_000))
      localStorage.setItem('refresh_token', 'peer-refresh-999')
      window.dispatchEvent(new StorageEvent('storage', { key: 'refresh_token' }))

      expect(store.token).toBe('peer-token-999')
      expect(store.isAuthenticated).toBe(true)

      localStorage.removeItem('auth_token')
      window.dispatchEvent(new StorageEvent('storage', { key: 'auth_token', newValue: null }))

      expect(store.token).toBeNull()
      expect(store.user).toBeNull()
      expect(store.isAuthenticated).toBe(false)
    })

    // An in-flight refreshUser from user A must not overwrite logout or a later
    // login as user B.
    it('ignores stale refreshUser responses after logout or account switch', async () => {
      let resolveStale!: (value: { data: typeof fakeUser }) => void
      mockGetCurrentUser.mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveStale = resolve
          }),
      )
      mockLogin.mockResolvedValueOnce(fakeAuthResponse)
      const store = useAuthStore()
      await store.login({ email: 'test@example.com', password: '123456' })

      const pendingRefresh = store.refreshUser()

      // Switch to admin user before stale response resolves.
      mockLogin.mockResolvedValueOnce({
        ...fakeAuthResponse,
        access_token: 'admin-token',
        refresh_token: 'admin-refresh',
        user: { ...fakeAdminUser },
      })
      await store.login({ email: 'admin@example.com', password: '123456' })

      resolveStale({ data: { ...fakeUser, username: 'stale-user-a' } })
      await pendingRefresh

      expect(store.user?.id).toBe(fakeAdminUser.id)
      expect(JSON.parse(localStorage.getItem('auth_user')!).id).toBe(fakeAdminUser.id)

      // Logout while another refreshUser is in flight.
      let resolveAfterLogout!: (value: { data: typeof fakeAdminUser }) => void
      mockGetCurrentUser.mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveAfterLogout = resolve
          }),
      )
      const pendingLogoutRefresh = store.refreshUser()
      store.clearAuth()
      resolveAfterLogout({ data: { ...fakeAdminUser } })
      await pendingLogoutRefresh

      expect(store.user).toBeNull()
      expect(localStorage.getItem('auth_user')).toBeNull()
    })
  })
})
