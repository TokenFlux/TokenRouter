/**
 * authSessionStorage.ts owns reading, ordered publication, and removal of the
 * four browser localStorage keys that represent the active authentication
 * session. Peer-tab token refresh polling observes changes to `refresh_token`
 * as the publication-complete marker, so `persistAuthSession` always writes
 * `auth_user`, `auth_token`, and `token_expires_at` before `refresh_token`.
 */

/** AUTH_TOKEN_KEY names the bearer access-token entry read by request interceptors. */
export const AUTH_TOKEN_KEY = 'auth_token'

/** AUTH_USER_KEY names the serialized user snapshot entry for the active session. */
export const AUTH_USER_KEY = 'auth_user'

/** REFRESH_TOKEN_KEY names the rotation token and final cross-tab publication marker. */
export const REFRESH_TOKEN_KEY = 'refresh_token'

/** TOKEN_EXPIRES_AT_KEY names the absolute millisecond expiry timestamp entry. */
export const TOKEN_EXPIRES_AT_KEY = 'token_expires_at'

const AUTH_STORAGE_KEY_SET = new Set<string>([
  AUTH_TOKEN_KEY,
  AUTH_USER_KEY,
  REFRESH_TOKEN_KEY,
  TOKEN_EXPIRES_AT_KEY,
])

/**
 * AuthSessionWrite describes the subset of authentication session fields to
 * write to localStorage. Omitted fields remain unchanged; `refreshToken` is
 * always persisted last so concurrent tabs never observe a rotated refresh
 * token paired with stale companion entries.
 */
export interface AuthSessionWrite {
  user?: unknown // Serialized user snapshot written before credentials.
  accessToken?: string // Bearer access token written before expiry and refresh token.
  expiresAtMs?: number | null // Absolute epoch millisecond expiry timestamp.
  expiresInSeconds?: number // Relative lifetime in seconds when expiresAtMs is absent.
  refreshToken?: string // Rotation token written strictly last as completion marker.
}

/** isAuthStorageKey reports whether a StorageEvent key belongs to the auth session. */
export function isAuthStorageKey(key: string | null): boolean {
  return key !== null && AUTH_STORAGE_KEY_SET.has(key)
}

/** readAuthToken returns the stored access token, or null when absent. */
export function readAuthToken(): string | null {
  return localStorage.getItem(AUTH_TOKEN_KEY)
}

/** readRefreshToken returns the stored refresh token, or null when absent. */
export function readRefreshToken(): string | null {
  return localStorage.getItem(REFRESH_TOKEN_KEY)
}

/** readAuthUserRaw returns the raw serialized user JSON, or null when absent. */
export function readAuthUserRaw(): string | null {
  return localStorage.getItem(AUTH_USER_KEY)
}

/**
 * readTokenExpiresAt parses the stored millisecond expiry timestamp. Missing,
 * blank, or nonfinite entries return null; zero remains preserved so overdue
 * sessions still schedule immediate renewal.
 */
export function readTokenExpiresAt(): number | null {
  const raw = localStorage.getItem(TOKEN_EXPIRES_AT_KEY)
  if (raw === null || raw.trim() === '') {
    return null
  }
  const parsed = Number(raw)
  return Number.isFinite(parsed) ? parsed : null
}

/**
 * readStoredAuthUserID reads the positive numeric user ID from `auth_user`.
 * Missing, malformed, nonfinite, or nonpositive entries yield null.
 */
export function readStoredAuthUserID(): number | null {
  const rawUser = readAuthUserRaw()
  if (!rawUser) {
    return null
  }
  try {
    const id = Number(
      (
        JSON.parse(rawUser) as {
          id?: unknown // Serialized user identifier.
        }
      ).id,
    )
    return Number.isFinite(id) && id > 0 ? id : null
  } catch {
    return null
  }
}

/** writeAuthToken persists the access token entry without touching sibling keys. */
export function writeAuthToken(token: string): void {
  localStorage.setItem(AUTH_TOKEN_KEY, token)
}

/** writeAuthUser serializes and persists the active user snapshot entry. */
export function writeAuthUser(user: unknown): void {
  localStorage.setItem(AUTH_USER_KEY, JSON.stringify(user))
}

/** removeAuthUser clears the stored user snapshot entry without removing tokens. */
export function removeAuthUser(): void {
  localStorage.removeItem(AUTH_USER_KEY)
}

/** writeTokenExpiresAt persists an absolute epoch millisecond expiry timestamp. */
export function writeTokenExpiresAt(expiresAtMs: number): void {
  localStorage.setItem(TOKEN_EXPIRES_AT_KEY, String(expiresAtMs))
}

/** writeTokenExpiresIn converts seconds to epoch milliseconds, stores it, and returns it. */
export function writeTokenExpiresIn(expiresInSeconds: number): number {
  const expiresAtMs = Date.now() + expiresInSeconds * 1000
  writeTokenExpiresAt(expiresAtMs)
  return expiresAtMs
}

/** writeRefreshToken persists the rotation token entry. */
export function writeRefreshToken(token: string): void {
  localStorage.setItem(REFRESH_TOKEN_KEY, token)
}

/**
 * persistAuthSession writes the supplied session entries in strict publication
 * order: `auth_user` -> `auth_token` -> `token_expires_at` -> `refresh_token`.
 * Returns the persisted millisecond expiry when an expiry was written, or null.
 */
export function persistAuthSession(input: AuthSessionWrite): number | null {
  if (input.user !== undefined) {
    writeAuthUser(input.user)
  }
  if (input.accessToken !== undefined) {
    writeAuthToken(input.accessToken)
  }

  let persistedExpiresAtMs: number | null = null
  if (typeof input.expiresAtMs === 'number' && Number.isFinite(input.expiresAtMs)) {
    writeTokenExpiresAt(input.expiresAtMs)
    persistedExpiresAtMs = input.expiresAtMs
  } else if (
    typeof input.expiresInSeconds === 'number' &&
    Number.isFinite(input.expiresInSeconds)
  ) {
    persistedExpiresAtMs = writeTokenExpiresIn(input.expiresInSeconds)
  }

  if (input.refreshToken !== undefined) {
    // Publish refresh_token last so peer tabs polling it observe complete companion data.
    writeRefreshToken(input.refreshToken)
  }

  return persistedExpiresAtMs
}

/**
 * clearAuthSessionStorage removes all four authentication session keys from
 * localStorage in a fixed sequence. Storage exceptions propagate to the caller.
 */
export function clearAuthSessionStorage(): void {
  localStorage.removeItem(AUTH_TOKEN_KEY)
  localStorage.removeItem(REFRESH_TOKEN_KEY)
  localStorage.removeItem(AUTH_USER_KEY)
  localStorage.removeItem(TOKEN_EXPIRES_AT_KEY)
}
