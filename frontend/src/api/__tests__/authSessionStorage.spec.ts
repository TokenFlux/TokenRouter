import { beforeEach, describe, expect, it, vi } from 'vitest'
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
  readStoredAuthUserID,
  readTokenExpiresAt,
} from '@/api/authSessionStorage'

/**
 * authSessionStorage.spec.ts checks ordered publication, parsing, and removal
 * for the four localStorage authentication keys. Peer-tab token refresh polling
 * treats refresh_token changes as publication completion, so write order is
 * asserted directly against Storage.prototype.setItem.
 */

const postMock = vi.hoisted(() => vi.fn())

vi.mock('@/api/client', () => ({
  apiClient: { post: postMock },
}))

describe('authSessionStorage', () => {
  beforeEach(() => {
    localStorage.clear()
    postMock.mockReset()
    vi.restoreAllMocks()
  })

  // Writes all four keys in a single helper call and confirms refresh_token is
  // persisted strictly last behind user, access token, and expiry.
  it('writes auth_user, auth_token, and token_expires_at before refresh_token', () => {
    const writtenKeys: string[] = []
    const originalSetItem = Storage.prototype.setItem
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (
      this: Storage,
      key: string,
      value: string,
    ) {
      if (this === localStorage) {
        writtenKeys.push(key)
      }
      originalSetItem.call(this, key, value)
    })

    persistAuthSession({
      user: { id: 42 },
      accessToken: 'access-42',
      expiresAtMs: 1_900_000_000_000,
      refreshToken: 'refresh-42',
    })

    expect(writtenKeys).toEqual([
      AUTH_USER_KEY,
      AUTH_TOKEN_KEY,
      TOKEN_EXPIRES_AT_KEY,
      REFRESH_TOKEN_KEY,
    ])
    expect(readAuthToken()).toBe('access-42')
    expect(readRefreshToken()).toBe('refresh-42')
    expect(readTokenExpiresAt()).toBe(1_900_000_000_000)
    expect(readStoredAuthUserID()).toBe(42)
    expect(isAuthStorageKey(REFRESH_TOKEN_KEY)).toBe(true)
    expect(isAuthStorageKey('unrelated')).toBe(false)
    expect(isAuthStorageKey(null)).toBe(false)
  })

  // Preserves zero expiry timestamps while normalizing missing or invalid values to null.
  it('parses zero expiry and clears all four keys together', () => {
    persistAuthSession({
      user: { id: 7 },
      accessToken: 'token-7',
      expiresAtMs: 0,
      refreshToken: 'refresh-7',
    })
    expect(readTokenExpiresAt()).toBe(0)

    localStorage.setItem(TOKEN_EXPIRES_AT_KEY, 'not-a-number')
    expect(readTokenExpiresAt()).toBeNull()

    clearAuthSessionStorage()
    expect(readAuthToken()).toBeNull()
    expect(readRefreshToken()).toBeNull()
    expect(readAuthUserRaw()).toBeNull()
    expect(readTokenExpiresAt()).toBeNull()
  })

  // Verifies persistOAuthTokenContext removes stale auth_user on access-token
  // change and writes refresh_token strictly last.
  it('persistOAuthTokenContext writes refresh_token last and drops stale user', async () => {
    localStorage.setItem(AUTH_USER_KEY, JSON.stringify({ id: 1 }))
    localStorage.setItem(AUTH_TOKEN_KEY, 'old-token')

    const ops: string[] = []
    const originalSet = Storage.prototype.setItem
    const originalRemove = Storage.prototype.removeItem
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (
      this: Storage,
      key: string,
      value: string,
    ) {
      if (this === localStorage) ops.push(`set:${key}`)
      originalSet.call(this, key, value)
    })
    vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(function (
      this: Storage,
      key: string,
    ) {
      if (this === localStorage) ops.push(`remove:${key}`)
      originalRemove.call(this, key)
    })

    const { persistOAuthTokenContext } = await import('@/api/auth')
    persistOAuthTokenContext({
      access_token: 'new-oauth-token',
      refresh_token: 'new-oauth-refresh',
      expires_in: 3600,
    })

    expect(ops).toEqual([
      `remove:${AUTH_USER_KEY}`,
      `set:${AUTH_TOKEN_KEY}`,
      `set:${TOKEN_EXPIRES_AT_KEY}`,
      `set:${REFRESH_TOKEN_KEY}`,
    ])
  })

  // Ensures login, login2FA, and register perform HTTP transport only and leave
  // localStorage persistence to the calling store.
  it('does not write localStorage directly from api/auth login, login2FA, or register', async () => {
    const authResponse = {
      access_token: 'tok',
      refresh_token: 'ref',
      expires_in: 3600,
      user: { id: 9 },
    }
    postMock.mockResolvedValue({ data: authResponse })

    const { login, login2FA, register } = await import('@/api/auth')
    await login({ email: 'a@example.com', password: 'pw' })
    await login2FA({ temp_token: 'tmp', totp_code: '123456' })
    await register({ email: 'a@example.com', password: 'pw' })

    expect(readAuthToken()).toBeNull()
    expect(readRefreshToken()).toBeNull()
    expect(readAuthUserRaw()).toBeNull()
    expect(readTokenExpiresAt()).toBeNull()
  })
})
