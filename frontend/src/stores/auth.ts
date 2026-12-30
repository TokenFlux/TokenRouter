import { getLocale, setLocale } from '@/i18n'
import { defineStore } from 'pinia'
import { ref, computed, readonly, onScopeDispose } from 'vue'
import { authAPI, isTotp2FARequired, type LoginResponse } from '@/api/auth'
import { passkeyAPI } from '@/api/passkey'
import { setAuthSessionClearedHandler } from '@/api/client'
import {
  AUTH_TOKEN_KEY,
  AUTH_USER_KEY,
  REFRESH_TOKEN_KEY,
  TOKEN_EXPIRES_AT_KEY,
  clearAuthSessionStorage,
  isAuthStorageKey,
  persistAuthSession,
  readAuthToken,
  readAuthUserRaw,
  readRefreshToken,
  readTokenExpiresAt,
  removeAuthUser,
  writeAuthToken,
  writeAuthUser,
} from '@/api/authSessionStorage'
import {
  refreshAuthTokens,
  setAuthTokensRefreshedHandler,
  type RefreshTokenResponse,
} from '@/api/tokenRefresh'
import type { User } from '@/api/identity.types'
import type {
  LoginRequest,
  RegisterRequest,
  AuthResponse,
  ActionCaptchaRequestProof,
  PendingAuthTokenField,
} from '@/api/auth.types'

// auth.ts restores browser authentication, publishes signed-in users, and manages user
// polling and proactive token renewal. Authentication requires both a token and user,
// while pending external authentication remains a separate persisted session. Login
// responses and callback tokens follow different publication sequences because callbacks
// can already have stored refresh credentials.
//
// Locale synchronization tracks the last user identifier so background profile polling
// does not replace a language selected during the session. Timers are stopped before
// callback session replacement and local logout. Profile requests and locale changes
// already in flight are not cancelled here, and their completion follows the
// corresponding API and locale implementation.

// Pending external sign-in context and timer intervals owned by useAuthStore.
// The four active-session localStorage keys are owned by api/authSessionStorage.ts.
const PENDING_AUTH_SESSION_KEY = 'pending_auth_session'
const AUTO_REFRESH_INTERVAL = 60 * 1000 // 60 seconds for user data refresh
const TOKEN_REFRESH_BUFFER = 120 * 1000 // 120 seconds before expiry to refresh token

// PendingAuthSessionSummary stores external sign-in context while registration or
// account adoption remains incomplete.
interface PendingAuthSessionSummary {
  // token can be empty for a pending OAuth adoption session; a nonblank provider is what
  // makes the persisted summary resumable.
  token: string // External session token text.
  token_field: PendingAuthTokenField // Request token property name.
  provider: string // External identity provider name.
  redirect?: string // Post-authentication destination when supplied.
  adoption_required?: boolean // Account adoption requirement hint.
  suggested_display_name?: string // Suggested account display name.
  suggested_avatar_url?: string // Suggested account avatar URL.
}

// normalizePendingAuthTokenField maps persisted token-field names to the two supported
// request properties. Unknown values use pending_auth_token so older or incomplete
// storage retains the default authentication field.
function normalizePendingAuthTokenField(value: unknown): PendingAuthTokenField {
  return value === 'pending_oauth_token' ? 'pending_oauth_token' : 'pending_auth_token'
}

// getPersistedPendingAuthSession reads and validates the pending external authentication
// summary. Missing storage returns null; malformed JSON or a blank provider removes the
// entry, while absent optional values remain undefined.
function getPersistedPendingAuthSession(): PendingAuthSessionSummary | null {
  const raw = localStorage.getItem(PENDING_AUTH_SESSION_KEY)
  if (!raw) {
    return null
  }

  try {
    const parsed = JSON.parse(raw) as Partial<PendingAuthSessionSummary> | null
    const provider = typeof parsed?.provider === 'string' ? parsed.provider.trim() : ''
    if (!provider) {
      // A missing provider makes the saved context unusable for external authentication,
      // so remove it before allowing callers to resume.
      localStorage.removeItem(PENDING_AUTH_SESSION_KEY)
      return null
    }
    return {
      token: typeof parsed?.token === 'string' ? parsed.token : '',
      token_field: normalizePendingAuthTokenField(parsed?.token_field),
      provider,
      redirect: typeof parsed?.redirect === 'string' ? parsed.redirect : undefined,
      adoption_required:
        typeof parsed?.adoption_required === 'boolean' ? parsed.adoption_required : undefined,
      suggested_display_name:
        typeof parsed?.suggested_display_name === 'string'
          ? parsed.suggested_display_name
          : undefined,
      suggested_avatar_url:
        typeof parsed?.suggested_avatar_url === 'string' ? parsed.suggested_avatar_url : undefined,
    }
  } catch {
    // Invalid JSON cannot provide a resumable provider context, so remove that persisted
    // entry and return an absent pending session.
    localStorage.removeItem(PENDING_AUTH_SESSION_KEY)
    return null
  }
}

// persistPendingAuthSession serializes the pending external authentication summary into
// browser storage.
function persistPendingAuthSession(session: PendingAuthSessionSummary): void {
  localStorage.setItem(PENDING_AUTH_SESSION_KEY, JSON.stringify(session))
}

// clearPendingAuthSessionStorage removes the persisted pending authentication summary
// from browser storage.
function clearPendingAuthSessionStorage(): void {
  localStorage.removeItem(PENDING_AUTH_SESSION_KEY)
}

// detachActiveStorageListener keeps at most one window storage listener active
// when tests construct fresh Pinia instances without disposing earlier ones.
let detachActiveStorageListener: (() => void) | null = null

// parseStoredUser parses a serialized user record, returning null on invalid JSON
// or non-object payloads.
function parseStoredUser(raw: string): User | null {
  try {
    const parsed = JSON.parse(raw) as unknown
    return parsed && typeof parsed === 'object' ? (parsed as User) : null
  } catch {
    return null
  }
}

// useAuthStore exposes the browser session, account identity, and authentication
// actions. Install Pinia before calling it; session restoration is initiated separately
// through checkAuth, and logout clears locally owned refresh timers.
export const useAuthStore = defineStore('auth', () => {
  // localeUserID records the last account whose language was applied; failed locale
  // loading clears the marker so later profile refreshes can retry.
  let localeUserID: number | null = null
  // sessionGeneration advances on every login, callback token adoption, account
  // switch, or logout so late profile/refresh responses cannot mutate newer state.
  let sessionGeneration = 0
  // lastSyncedAccessToken records the most recent access token accepted through
  // token rotation so in-flight refreshUser calls remain valid across same-session
  // 401 refresh while still rejecting direct token replacement.
  let lastSyncedAccessToken: string | null = null

  // syncUserLocale applies the account preference once for each observed user
  // identifier. It records that identifier before awaiting locale loading so repeated
  // profile responses do not restart the same work. A failed locale change clears the
  // marker and permits another profile response to retry. An absent preference keeps the
  // current locale and enables the locale helper's persistence behavior. Already running
  // locale requests are managed by setLocale.
  async function syncUserLocale(value: User): Promise<void> {
    if (localeUserID === value.id) return
    localeUserID = value.id
    try {
      await setLocale(value.preferred_locale || getLocale(), !value.preferred_locale)
    } catch {
      // A failed locale load leaves synchronization incomplete, so clear the account
      // marker and let a later profile refresh retry.
      localeUserID = null
    }
  }

  // Session refs publish authentication to navigation and account consumers; refresh
  // credentials and expiry remain internal to the store-owned renewal timer.
  const user = ref<User | null>(null)
  const token = ref<string | null>(null)
  const refreshTokenValue = ref<string | null>(null)
  const tokenExpiresAt = ref<number | null>(null) // Unix epoch milliseconds.
  const pendingAuthSession = ref<PendingAuthSessionSummary | null>(null)
  let refreshIntervalId: ReturnType<typeof setInterval> | null = null
  let tokenRefreshTimeoutId: ReturnType<typeof setTimeout> | null = null

  // Authentication selectors require both token and user for sign-in, inspect the user
  // role for administrator access, and keep pending external sessions separate.
  const isAuthenticated = computed(() => {
    return !!token.value && !!user.value
  })

  const isAdmin = computed(() => {
    return user.value?.role === 'admin'
  })

  const hasPendingAuthSession = computed(() => pendingAuthSession.value !== null)

  // checkAuth restores token, user, refresh credentials, and pending authentication from
  // browser storage. Call it during initial navigation before evaluating route
  // permissions. A restored user starts a background profile read and periodic refresh;
  // a stored expiry of zero still schedules token renewal. Synchronous restoration
  // failures clear authentication while retaining a valid pending external session.
  // Profile request failures are logged asynchronously and do not block initial route
  // matching.
  function checkAuth(): void {
    const savedToken = readAuthToken()
    const savedUser = readAuthUserRaw()
    const savedRefreshToken = readRefreshToken()
    const savedExpiresAt = readTokenExpiresAt()
    pendingAuthSession.value = getPersistedPendingAuthSession()

    if (savedToken && savedUser) {
      try {
        sessionGeneration++
        token.value = savedToken
        lastSyncedAccessToken = savedToken
        user.value = JSON.parse(savedUser)
        refreshTokenValue.value = savedRefreshToken
        tokenExpiresAt.value = savedExpiresAt
        // Restore cached identity immediately for route checks; refresh it
        // asynchronously so network latency does not block initial navigation.
        refreshUser().catch((error) => {
          console.error('Failed to refresh user on init:', error)
        })
        startAutoRefresh()
        if (savedRefreshToken && tokenExpiresAt.value !== null) {
          scheduleTokenRefreshAt(tokenExpiresAt.value)
        }
      } catch (error) {
        console.error('Failed to parse saved user data:', error)
        clearAuth({ preservePendingAuthSession: true })
      }
    }
  }

  // startAutoRefresh replaces the owned profile-polling interval with a sixty-second
  // timer. Each tick checks for a token before requesting the user, and failures are
  // logged while polling continues.
  function startAutoRefresh(): void {
    // Replace the existing polling interval before creating another, so repeated
    // restoration or login does not accumulate profile timers.
    stopAutoRefresh()

    refreshIntervalId = setInterval(() => {
      if (token.value) {
        refreshUser().catch((error) => {
          console.error('Auto-refresh user failed:', error)
        })
      }
    }, AUTO_REFRESH_INTERVAL)
  }

  // stopAutoRefresh releases the owned profile-polling timer and clears its handle.
  // Repeated calls have no further effect after cleanup. Profile requests started by
  // earlier ticks continue and can still publish their results.
  function stopAutoRefresh(): void {
    if (refreshIntervalId) {
      // Release the interval before clearing its handle so subsequent startup can
      // register exactly one owned profile poller.
      clearInterval(refreshIntervalId)
      refreshIntervalId = null
    }
  }

  // scheduleTokenRefreshAt replaces the renewal timeout using an absolute millisecond
  // expiry. Expired tokens and tokens within the two-minute buffer refresh immediately;
  // later expiries schedule one timeout for the remaining delay.
  function scheduleTokenRefreshAt(expiresAtMs: number): void {
    // Replace the previous renewal schedule before calculating this expiry, so only the
    // latest scheduled timeout remains owned by the store.
    if (tokenRefreshTimeoutId) {
      clearTimeout(tokenRefreshTimeoutId)
      tokenRefreshTimeoutId = null
    }
    const now = Date.now()
    // Subtract the renewal buffer from the absolute deadline and clamp overdue work to
    // immediate execution rather than a negative timeout.
    const refreshInMs = Math.max(0, expiresAtMs - now - TOKEN_REFRESH_BUFFER)

    if (refreshInMs <= 0) {
      performTokenRefresh()
      return
    }

    tokenRefreshTimeoutId = setTimeout(() => {
      performTokenRefresh()
    }, refreshInMs)
  }

  // applyRefreshedTokens updates reactive credentials and the renewal timer after
  // token rotation completes without rewriting localStorage out of order.
  function applyRefreshedTokens(tokens: RefreshTokenResponse, expiresAtMs: number): void {
    token.value = tokens.access_token
    lastSyncedAccessToken = tokens.access_token
    refreshTokenValue.value = tokens.refresh_token
    tokenExpiresAt.value = expiresAtMs
    scheduleTokenRefreshAt(expiresAtMs)
  }

  // performTokenRefresh requests replacement credentials when a refresh token is
  // present. The refresh coordinator owns ordered credential persistence; this store
  // adopts the returned tokens only if the session generation has not changed.
  async function performTokenRefresh(): Promise<void> {
    if (!refreshTokenValue.value) {
      return
    }

    const startGeneration = sessionGeneration
    try {
      const response = await refreshAuthTokens()
      if (startGeneration !== sessionGeneration) {
        return
      }
      const storedExpiresAt =
        readRefreshToken() === response.refresh_token ? readTokenExpiresAt() : null
      const expiresAtMs =
        storedExpiresAt !== null ? storedExpiresAt : Date.now() + response.expires_in * 1000
      applyRefreshedTokens(response, expiresAtMs)
    } catch (error) {
      // Keep the current local session after renewal failure; HTTP authentication
      // handling decides whether a rejected credential requires sign-out.
      console.error('Token refresh failed:', error)
    }
  }

  // stopTokenRefresh releases the owned renewal timeout and clears its handle.
  // Repeated calls after cleanup do nothing. Renewal requests already in flight
  // continue and can publish credentials or schedule their next refresh.
  function stopTokenRefresh(): void {
    if (tokenRefreshTimeoutId) {
      clearTimeout(tokenRefreshTimeoutId)
      tokenRefreshTimeoutId = null
    }
  }

  // login authenticates credentials and returns either a session response or a two-factor challenge. Challenges leave the current state unchanged; other successes
  // publish authentication, while failures clear authentication and retain pending
  // external-session state when present.
  async function login(credentials: LoginRequest): Promise<LoginResponse> {
    try {
      const response = await authAPI.login(credentials)
      if (isTotp2FARequired(response)) {
        return response
      }
      setAuthFromResponse(response)

      return response
    } catch (error) {
      clearAuth({ preservePendingAuthSession: pendingAuthSession.value !== null })
      throw error
    }
  }

  // login2FA exchanges the temporary login token and supplied code for an authenticated
  // user. Success publishes the response through the shared session helper; failure
  // clears authentication while retaining an existing pending external session.
  async function login2FA(tempToken: string, totpCode: string): Promise<User> {
    try {
      const response = await authAPI.login2FA({ temp_token: tempToken, totp_code: totpCode })
      setAuthFromResponse(response)
      return user.value!
    } catch (error) {
      clearAuth({ preservePendingAuthSession: pendingAuthSession.value !== null })
      throw error
    }
  }

  // loginWithPasskey authenticates through the passkey API with optional action-captcha
  // proof. Success uses the shared session publication path, and failure clears
  // authentication while preserving pending external-session state when present.
  async function loginWithPasskey(proof?: ActionCaptchaRequestProof): Promise<User> {
    try {
      const response = await passkeyAPI.login(proof)
      setAuthFromResponse(response)
      return user.value!
    } catch (error) {
      clearAuth({ preservePendingAuthSession: pendingAuthSession.value !== null })
      throw error
    }
  }

  // setAuthFromResponse publishes credentials and the authenticated user from a
  // successful login response. Persisted keys are written once in strict
  // auth_user -> auth_token -> token_expires_at -> refresh_token order so peer tabs
  // never observe a new refresh token paired with stale companion values.
  function setAuthFromResponse(response: AuthResponse): void {
    sessionGeneration++
    const userData = response.user
    const expiresAtMs = response.expires_in ? Date.now() + response.expires_in * 1000 : null

    token.value = response.access_token
    lastSyncedAccessToken = response.access_token
    if (response.refresh_token) {
      refreshTokenValue.value = response.refresh_token
    }
    if (expiresAtMs !== null) {
      tokenExpiresAt.value = expiresAtMs
    }
    user.value = userData
    void syncUserLocale(userData)

    persistAuthSession({
      user: userData,
      accessToken: response.access_token,
      expiresAtMs,
      refreshToken: response.refresh_token || undefined,
    })

    clearPendingAuthSession()
    startAutoRefresh()
    if (response.refresh_token && expiresAtMs !== null) {
      scheduleTokenRefreshAt(expiresAtMs)
    }
  }

  // register creates an account and publishes the returned authenticated user through
  // the shared session helper. Failures clear authentication, preserve an existing
  // pending external session, and propagate the error to the registration form.
  async function register(userData: RegisterRequest): Promise<User> {
    try {
      const response = await authAPI.register(userData)
      setAuthFromResponse(response)

      return user.value!
    } catch (error) {
      clearAuth({ preservePendingAuthSession: pendingAuthSession.value !== null })
      throw error
    }
  }

  // setToken installs an access token supplied by an external authentication callback
  // and loads its user. Existing timers and reactive user identity are cleared before
  // the new token is published and persisted. Refresh credentials are read from storage
  // because the callback can already have written them. User loading completes before
  // polling and renewal restart. Failure clears authentication while retaining pending
  // external-session state when present; in-flight requests are not cancelled here.
  async function setToken(newToken: string): Promise<User> {
    // Stop owned timers and advance the session generation before replacing identity;
    // callback-written refresh credentials remain in storage for adoption.
    const startGeneration = ++sessionGeneration
    stopAutoRefresh()
    stopTokenRefresh()
    token.value = null
    lastSyncedAccessToken = null
    localeUserID = null
    user.value = null

    if (readAuthToken() !== newToken) {
      removeAuthUser()
      writeAuthToken(newToken)
    }
    token.value = newToken
    lastSyncedAccessToken = newToken
    const savedRefreshToken = readRefreshToken()
    const savedExpiresAt = readTokenExpiresAt()

    if (savedRefreshToken) {
      refreshTokenValue.value = savedRefreshToken
    }
    if (savedExpiresAt !== null) {
      tokenExpiresAt.value = savedExpiresAt
    }

    try {
      const userData = await refreshUser()
      if (startGeneration !== sessionGeneration) {
        return userData
      }
      startAutoRefresh()
      if (refreshTokenValue.value && tokenExpiresAt.value !== null) {
        scheduleTokenRefreshAt(tokenExpiresAt.value)
      }

      clearPendingAuthSession()
      return userData
    } catch (error) {
      if (startGeneration === sessionGeneration) {
        clearAuth({ preservePendingAuthSession: pendingAuthSession.value !== null })
      }
      throw error
    }
  }

  // setPendingAuthSession publishes the pending external authentication summary and
  // updates its browser record. A non-null summary becomes reactive before
  // serialization, while null clears the reactive value before removing storage. This
  // ordering means a storage failure can leave the current reactive value changed while
  // persisted data remains older. Callers that need to end pending authentication use
  // clearPendingAuthSession, which delegates to this same null-setting path.
  function setPendingAuthSession(session: PendingAuthSessionSummary | null): void {
    // Publish the pending session before attempting storage so its reactive value
    // follows the same update order used by the authentication forms.
    pendingAuthSession.value = session

    if (session) {
      persistPendingAuthSession(session)
      return
    }

    clearPendingAuthSessionStorage()
  }

  // clearPendingAuthSession delegates removal of the pending external session to
  // setPendingAuthSession. The reactive summary becomes null before browser storage
  // removal, so a storage error propagates after reactive state has already changed.
  function clearPendingAuthSession(): void {
    setPendingAuthSession(null)
  }

  // logout attempts server-side credential revocation and then clears the local session.
  // Revocation failures are logged and suppressed so a failed network request still
  // allows local logout and timer cleanup.
  async function logout(): Promise<void> {
    try {
      await authAPI.logout()
    } catch (err) {
      // Server revocation can fail while the user still expects logout; suppress that
      // error and let finally remove the local session.
      console.warn('Logout API call failed, clearing local session anyway', err)
    } finally {
      clearAuth()
    }
  }

  // refreshUser loads the current profile using the active authentication token and
  // returns that user. It captures the session generation, token, and user ID before
  // awaiting so responses or 401 errors from an earlier session cannot overwrite a
  // logout or account switch. Same-session token rotation remains valid via
  // lastSyncedAccessToken.
  async function refreshUser(): Promise<User> {
    const startToken = token.value
    if (!startToken) {
      throw new Error('Not authenticated')
    }
    const startGeneration = sessionGeneration
    const startUserId = user.value?.id ?? null

    try {
      const response = await authAPI.getCurrentUser()
      const userData = response.data
      const tokenMatches =
        token.value === startToken ||
        (token.value !== null && token.value === lastSyncedAccessToken)
      const userMatches =
        startUserId === null || (user.value?.id === startUserId && userData.id === startUserId)
      if (startGeneration !== sessionGeneration || !token.value || !tokenMatches || !userMatches) {
        return userData
      }
      // Publish the returned profile before applying its account locale and persisting
      // it, preserving the order observed by reactive consumers.
      user.value = userData
      void syncUserLocale(userData)
      writeAuthUser(userData)

      return userData
    } catch (error) {
      // A rejected current-user credential invalidates only the session that issued
      // it, preventing a stale 401 from wiping a later login.
      const stillSameSession =
        startGeneration === sessionGeneration &&
        token.value !== null &&
        (token.value === startToken || token.value === lastSyncedAccessToken)
      if (
        stillSameSession &&
        ((error as { status?: number }).status === 401 ||
          (error as { reason?: string }).reason === 'BACKEND_MODE_ADMIN_ONLY')
      ) {
        clearAuth({ preservePendingAuthSession: pendingAuthSession.value !== null })
      }
      throw error
    }
  }

  // resetLocalSession clears reactive credentials and timers without modifying
  // localStorage. Cross-tab storage events use it so observing a logout does not
  // emit redundant removals.
  function resetLocalSession(): void {
    sessionGeneration++
    stopAutoRefresh()
    stopTokenRefresh()
    token.value = null
    lastSyncedAccessToken = null
    refreshTokenValue.value = null
    tokenExpiresAt.value = null
    localeUserID = null
    user.value = null
  }

  // clearAuth stops profile and renewal timers before removing reactive and persisted
  // credentials. The optional preservePendingAuthSession flag reloads valid pending
  // external authentication after access-session storage has been cleared. Without that
  // flag, both the pending reactive summary and its storage entry are removed.
  function clearAuth(options?: {
    // preservePendingAuthSession reloads valid pending external authentication after
    // clearing access credentials; omission clears that pending context as well.
    preservePendingAuthSession?: boolean
  }): void {
    resetLocalSession()
    clearAuthSessionStorage()

    if (options?.preservePendingAuthSession) {
      pendingAuthSession.value = getPersistedPendingAuthSession()
      return
    }

    pendingAuthSession.value = null
    clearPendingAuthSessionStorage()
  }

  // handleStorageEvent keeps this tab's reactive session synchronized when another
  // tab rotates tokens, updates user metadata, switches accounts, or logs out.
  function handleStorageEvent(event: StorageEvent): void {
    if (event.storageArea && event.storageArea !== localStorage) {
      return
    }
    if (event.key === PENDING_AUTH_SESSION_KEY || event.key === null) {
      pendingAuthSession.value = getPersistedPendingAuthSession()
    }
    if (event.key !== null && !isAuthStorageKey(event.key)) {
      return
    }

    const savedToken = readAuthToken()
    const savedUserRaw = readAuthUserRaw()
    const savedRefreshToken = readRefreshToken()
    const savedExpiresAt = readTokenExpiresAt()

    if (!savedToken) {
      if (token.value !== null || user.value !== null || refreshTokenValue.value !== null) {
        resetLocalSession()
      }
      return
    }

    if (!savedUserRaw) {
      return
    }

    const parsedUser = parseStoredUser(savedUserRaw)
    if (!parsedUser) {
      return
    }

    const wasAuthenticated = isAuthenticated.value
    const userChanged = user.value?.id !== parsedUser.id
    const expiresChanged = tokenExpiresAt.value !== savedExpiresAt
    const refreshChanged = refreshTokenValue.value !== savedRefreshToken

    if (userChanged) {
      sessionGeneration++
      localeUserID = null
    }
    user.value = parsedUser
    token.value = savedToken
    lastSyncedAccessToken = savedToken
    refreshTokenValue.value = savedRefreshToken
    tokenExpiresAt.value = savedExpiresAt

    if (!wasAuthenticated) {
      startAutoRefresh()
    }
    const publicationComplete =
      event.key === REFRESH_TOKEN_KEY ||
      event.key === TOKEN_EXPIRES_AT_KEY ||
      event.key === null ||
      (event.key === AUTH_TOKEN_KEY && savedExpiresAt !== null && savedExpiresAt > Date.now()) ||
      (event.key === AUTH_USER_KEY && savedExpiresAt !== null && savedExpiresAt > Date.now())
    if (
      savedRefreshToken &&
      savedExpiresAt !== null &&
      publicationComplete &&
      (refreshChanged || expiresChanged || tokenRefreshTimeoutId === null)
    ) {
      scheduleTokenRefreshAt(savedExpiresAt)
    } else if (!savedRefreshToken) {
      stopTokenRefresh()
    }
  }

  // Register cleanup and refresh handlers with the API layer so 401 rotation and
  // invalidation keep reactive state synchronized without importing Pinia from api/.
  const handleSessionCleared = (): void => {
    clearAuth({ preservePendingAuthSession: true })
  }
  const handleTokensRefreshed = (tokens: RefreshTokenResponse, expiresAtMs: number): void => {
    if (token.value === null && refreshTokenValue.value === null) {
      return
    }
    if (readAuthToken() !== tokens.access_token || readRefreshToken() !== tokens.refresh_token) {
      return
    }
    applyRefreshedTokens(tokens, expiresAtMs)
  }
  setAuthSessionClearedHandler(handleSessionCleared)
  setAuthTokensRefreshedHandler(handleTokensRefreshed)

  if (typeof window !== 'undefined') {
    detachActiveStorageListener?.()
    window.addEventListener('storage', handleStorageEvent)
    const detach = (): void => {
      window.removeEventListener('storage', handleStorageEvent)
      if (detachActiveStorageListener === detach) {
        detachActiveStorageListener = null
      }
    }
    detachActiveStorageListener = detach
    onScopeDispose(detach)
  }

  return {
    user,
    token,
    pendingAuthSession: readonly(pendingAuthSession),
    isAuthenticated,
    isAdmin,
    hasPendingAuthSession,
    login,
    loginWithPasskey,
    login2FA,
    register,
    setToken,
    logout,
    clearAuth,
    checkAuth,
    refreshUser,
    setPendingAuthSession,
    clearPendingAuthSession,
  }
})
