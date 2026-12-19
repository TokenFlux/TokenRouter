/**
 * idempotency.ts manages Idempotency-Key generation, deterministic payload
 * fingerprinting, and actor-scoped pending-key caching for write operations.
 * Pending keys are isolated by actor ID, business scope, and operation key across
 * both in-memory and sessionStorage caches so retries after ambiguous failures
 * (network errors, timeouts, 408, 409, 429, and 5xx) reuse the same operation
 * identity without colliding across signed-in users.
 *
 * Confirmed success and deterministic 4xx client rejections (4xx excluding 408,
 * 409, and 429) clear the cached key so subsequent attempts generate a fresh
 * identity. When no valid actor ID can be read from localStorage, operations
 * still receive a valid key without persisting or reusing it.
 */

const AUTH_USER_STORAGE_KEY = 'auth_user'
const STORAGE_KEY_PREFIX = 'tokenrouter'
const MAX_IDEMPOTENCY_KEY_LENGTH = 128

/**
 * IDEMPOTENCY_KEY_HEADER is the HTTP request header read by the backend
 * idempotency coordinator.
 */
export const IDEMPOTENCY_KEY_HEADER = 'Idempotency-Key'

/**
 * IdempotentOperationOptions identifies one retryable write operation and its
 * cache isolation boundary.
 */
export interface IdempotentOperationOptions {
  scope: string // Stable namespace segment such as 'admin:group-duplicate'.
  keyPrefix?: string // Header prefix; defaults to scope with colons replaced by hyphens.
  operationKey: string | number // Resource or payload-fingerprint key within the scope.
  actorID?: string | null // Explicit actor override; omitted reads localStorage auth_user.
  idempotencyKey?: string // Caller-managed key that bypasses pending-key caching.
}

const pendingOperationKeys = new Map<string, string>()

function sanitizeKeySegment(value: string): string {
  const cleaned = value.trim().replace(/[^A-Za-z0-9._:-]/g, '_')
  return cleaned || 'default'
}

function createRandomToken(): string {
  return globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random().toString(36).slice(2)}`
}

/**
 * getCurrentActorID reads the positive safe-integer user identifier from
 * localStorage. Missing storage, malformed JSON, or invalid identifiers return
 * null so pending keys are never cached under an ambiguous actor.
 */
export function getCurrentActorID(): string | null {
  try {
    const rawUser = globalThis.localStorage?.getItem(AUTH_USER_STORAGE_KEY)
    if (!rawUser) return null

    const user: unknown = JSON.parse(rawUser)
    if (typeof user !== 'object' || user === null) return null

    const id = (user as { id?: unknown }).id
    if (typeof id !== 'number' || !Number.isSafeInteger(id) || id <= 0) return null
    return String(id)
  } catch {
    return null
  }
}

/**
 * generateIdempotencyKey produces a printable ASCII Idempotency-Key within the
 * backend's 128-byte limit while preserving the random suffix if the prefix is
 * truncated.
 */
export function generateIdempotencyKey(prefix = 'idempotency'): string {
  const token = createRandomToken()
  const cleanPrefix = sanitizeKeySegment(prefix)
  const candidate = `${cleanPrefix}-${token}`
  if (candidate.length <= MAX_IDEMPOTENCY_KEY_LENGTH) {
    return candidate
  }
  const maxPrefixLength = Math.max(1, MAX_IDEMPOTENCY_KEY_LENGTH - token.length - 1)
  return `${cleanPrefix.slice(0, maxPrefixLength)}-${token}`.slice(0, MAX_IDEMPOTENCY_KEY_LENGTH)
}

/**
 * fingerprintIdempotencyPayload returns a deterministic 16-character hexadecimal
 * digest for a JSON-like payload using canonical object-key order. Hashing keeps
 * cache keys compact and avoids persisting request payloads or credentials in
 * sessionStorage or HTTP headers.
 */
export function fingerprintIdempotencyPayload(payload: unknown): string {
  let h1 = 0x811c9dc5
  let h2 = 0x9e3779b9
  const seen = new WeakSet<object>()

  const feed = (text: string): void => {
    for (let i = 0; i < text.length; i += 1) {
      const code = text.charCodeAt(i)
      h1 ^= code
      h1 = Math.imul(h1, 0x01000193)
      h2 ^= code + i
      h2 = Math.imul(h2, 0x85ebca6b)
    }
  }

  const visit = (value: unknown): void => {
    if (value === null) {
      feed('n;')
      return
    }
    switch (typeof value) {
      case 'boolean':
        feed(value ? 't;' : 'f;')
        return
      case 'number':
        feed(Number.isFinite(value) ? `d:${Object.is(value, -0) ? '0' : String(value)};` : 'n;')
        return
      case 'string':
        feed(`s:${value.length}:${value};`)
        return
      case 'bigint':
        feed(`i:${value.toString()};`)
        return
      case 'object': {
        if (value instanceof Date) {
          feed(`D:${value.toISOString()};`)
          return
        }
        if (seen.has(value)) {
          feed('c;')
          return
        }
        seen.add(value)
        if (Array.isArray(value)) {
          feed(`a:${value.length}[`)
          for (const item of value) {
            visit(item === undefined ? null : item)
          }
          feed(']')
          return
        }
        const record = value as Record<string, unknown>
        const keys = Object.keys(record)
          .filter((key) => record[key] !== undefined)
          .sort()
        feed(`o:${keys.length}{`)
        for (const key of keys) {
          feed(`k:${key.length}:${key}=`)
          visit(record[key])
        }
        feed('}')
        return
      }
      default:
        feed('u;')
    }
  }

  visit(payload)
  return (h1 >>> 0).toString(16).padStart(8, '0') + (h2 >>> 0).toString(16).padStart(8, '0')
}

function extractErrorStatus(error: unknown): number | null {
  if (!error || typeof error !== 'object') return null
  const directStatus = (error as { status?: unknown }).status
  if (typeof directStatus === 'number' && Number.isFinite(directStatus)) {
    return directStatus
  }
  const responseStatus = (error as { response?: { status?: unknown } }).response?.status
  if (typeof responseStatus === 'number' && Number.isFinite(responseStatus)) {
    return responseStatus
  }
  return null
}

/**
 * isDeterministicIdempotencyError reports whether an error reflects a
 * definitive 4xx client rejection (excluding transient 408, 409, and 429) whose
 * pending idempotency key should be discarded instead of reused.
 */
export function isDeterministicIdempotencyError(error: unknown): boolean {
  const status = extractErrorStatus(error)
  if (status === null || status < 400 || status >= 500) return false
  return status !== 408 && status !== 409 && status !== 429
}

function resolveActorID(override?: string | null): string | null {
  if (override === undefined) {
    return getCurrentActorID()
  }
  if (override === null) return null
  const trimmed = override.trim()
  return trimmed ? sanitizeKeySegment(trimmed) : null
}

function resolveStorageKey(
  scope: string,
  operationKey: string | number,
  actorID: string | null,
): string | null {
  if (!actorID) return null
  const cleanScope = sanitizeKeySegment(scope)
  const rawOp = String(operationKey)
  const cleanOp =
    rawOp.length <= 64 ? sanitizeKeySegment(rawOp) : fingerprintIdempotencyPayload(rawOp)
  return `${STORAGE_KEY_PREFIX}:${cleanScope}:${actorID}:${cleanOp}`
}

function buildOperationKeyHeader(
  prefix: string,
  actorID: string | null,
  operationKey: string | number,
): string {
  const token = createRandomToken()
  const cleanPrefix = sanitizeKeySegment(prefix)
  const actorSegment = actorID ?? 'unknown-actor'
  const cleanOp = sanitizeKeySegment(String(operationKey))
  const candidate = `${cleanPrefix}-${actorSegment}-${cleanOp}-${token}`
  if (candidate.length <= MAX_IDEMPOTENCY_KEY_LENGTH) {
    return candidate
  }
  const compactOp = fingerprintIdempotencyPayload(String(operationKey))
  const tail = `-${actorSegment}-${compactOp}-${token}`
  if (cleanPrefix.length + tail.length <= MAX_IDEMPOTENCY_KEY_LENGTH) {
    return `${cleanPrefix}${tail}`
  }
  const maxPrefixLength = Math.max(1, MAX_IDEMPOTENCY_KEY_LENGTH - tail.length)
  return `${cleanPrefix.slice(0, maxPrefixLength)}${tail}`.slice(0, MAX_IDEMPOTENCY_KEY_LENGTH)
}

function readStoredKey(storageKey: string): string | null {
  try {
    return globalThis.sessionStorage?.getItem(storageKey) ?? null
  } catch {
    return null
  }
}

function writeStoredKey(storageKey: string, key: string | null): void {
  try {
    if (key) {
      globalThis.sessionStorage?.setItem(storageKey, key)
    } else {
      globalThis.sessionStorage?.removeItem(storageKey)
    }
  } catch {
    // Blocked or full tab storage leaves retry recovery to the in-memory map.
  }
}

function deletePendingKey(storageKey: string, expectedKey?: string): void {
  if (expectedKey !== undefined) {
    if (pendingOperationKeys.get(storageKey) === expectedKey) {
      pendingOperationKeys.delete(storageKey)
    }
    if (readStoredKey(storageKey) === expectedKey) {
      writeStoredKey(storageKey, null)
    }
    return
  }
  pendingOperationKeys.delete(storageKey)
  writeStoredKey(storageKey, null)
}

/**
 * clearPendingIdempotencyKey discards any cached pending key for the matching
 * actor, scope, and operation key.
 */
export function clearPendingIdempotencyKey(
  options: Pick<IdempotentOperationOptions, 'scope' | 'operationKey' | 'actorID'>,
): void {
  const actorID = resolveActorID(options.actorID)
  const storageKey = resolveStorageKey(options.scope, options.operationKey, actorID)
  if (storageKey) {
    deletePendingKey(storageKey)
  }
}

/**
 * executeIdempotent obtains or generates an actor-scoped Idempotency-Key,
 * stores it before invoking request, and clears it on success or deterministic
 * 4xx rejection. Ambiguous failures keep the key cached for safe retries.
 */
export async function executeIdempotent<T>(
  options: IdempotentOperationOptions,
  request: (idempotencyKey: string) => Promise<T>,
): Promise<T> {
  const explicitKey = options.idempotencyKey?.trim()
  if (explicitKey) {
    return request(explicitKey)
  }

  const actorID = resolveActorID(options.actorID)
  const storageKey = resolveStorageKey(options.scope, options.operationKey, actorID)
  const keyPrefix = options.keyPrefix ?? options.scope.replace(/:/g, '-')

  let idempotencyKey = storageKey
    ? (pendingOperationKeys.get(storageKey) ?? readStoredKey(storageKey))
    : null
  if (!idempotencyKey) {
    idempotencyKey = buildOperationKeyHeader(keyPrefix, actorID, options.operationKey)
  }

  if (storageKey) {
    pendingOperationKeys.set(storageKey, idempotencyKey)
    writeStoredKey(storageKey, idempotencyKey)
  }

  try {
    const result = await request(idempotencyKey)
    if (storageKey) {
      deletePendingKey(storageKey, idempotencyKey)
    }
    return result
  } catch (error) {
    if (storageKey && isDeterministicIdempotencyError(error)) {
      deletePendingKey(storageKey, idempotencyKey)
    }
    throw error
  }
}
