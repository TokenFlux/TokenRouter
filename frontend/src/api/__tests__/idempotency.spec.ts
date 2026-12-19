import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

/**
 * idempotency.spec.ts verifies actor-scoped pending-key caching, deterministic
 * 4xx cleanup, payload fingerprinting, key-length bounds, and Idempotency-Key
 * header emission across all 16 panel write endpoints wired to backend
 * idempotency coordination.
 */

const { post } = vi.hoisted(() => ({
  post: vi.fn(),
}))

vi.mock('@/api/client', () => ({
  apiClient: { post },
  buildApiUrl: (path: string) => `/api/v1${path}`,
  buildGatewayUrl: (path: string) => path,
}))

vi.mock('@/api/url', () => ({
  buildApiUrl: (path: string) => `/api/v1${path}`,
  buildGatewayUrl: (path: string) => path,
}))

vi.mock('@/api/tokenRefresh', () => ({
  refreshAuthTokens: vi.fn(),
}))

import {
  clearPendingIdempotencyKey,
  executeIdempotent,
  fingerprintIdempotencyPayload,
  generateIdempotencyKey,
  getCurrentActorID,
  isDeterministicIdempotencyError,
} from '@/api/idempotency'
import { createWithPayload as createApiKey } from '@/api/keys'
import { createExportTask as createUserExportTask } from '@/api/usage'
import { duplicate as duplicateGroup } from '@/api/admin/groups'
import {
  create as createProvider,
  duplicate as duplicateProvider,
  importCodexSession,
  importData,
} from '@/api/admin/providers'
import { create as createProxy } from '@/api/admin/proxies'
import { generate as generateRedeemCodes } from '@/api/admin/redeem'
import { extend as extendSubscription } from '@/api/admin/subscriptions'
import { performUpdate, restartService, rollback } from '@/api/admin/system'
import { createCleanupTask, createExportTask as createAdminExportTask } from '@/api/admin/usage'
import { updateBalance } from '@/api/admin/users'

const PRINTABLE_ASCII_NO_SPACE = /^[\x21-\x7e]+$/

function assertValidIdempotencyKey(value: unknown): string {
  expect(typeof value).toBe('string')
  const key = value as string
  expect(key.length).toBeGreaterThan(0)
  expect(key.length).toBeLessThanOrEqual(128)
  expect(key).toMatch(PRINTABLE_ASCII_NO_SPACE)
  return key
}

describe('idempotency module', () => {
  beforeEach(() => {
    localStorage.clear()
    sessionStorage.clear()
    localStorage.setItem('auth_user', JSON.stringify({ id: 7 }))
    post.mockReset()
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  /**
   * getCurrentActorID accepts only positive safe integers and treats missing,
   * malformed, or non-positive values as absent so keys are never shared.
   */
  it('parses valid actor IDs and rejects missing or malformed auth_user', () => {
    expect(getCurrentActorID()).toBe('7')
    localStorage.setItem('auth_user', '{bad json')
    expect(getCurrentActorID()).toBeNull()
    localStorage.setItem('auth_user', JSON.stringify({ id: 0 }))
    expect(getCurrentActorID()).toBeNull()
    localStorage.setItem('auth_user', JSON.stringify({ id: -5 }))
    expect(getCurrentActorID()).toBeNull()
    localStorage.setItem('auth_user', JSON.stringify({ id: 1.5 }))
    expect(getCurrentActorID()).toBeNull()
    localStorage.removeItem('auth_user')
    expect(getCurrentActorID()).toBeNull()
  })

  /**
   * Concurrent calls for the same actor, scope, and operation key reuse one
   * Idempotency-Key so rapid double clicks coalesce on the backend.
   */
  it('reuses the same key across concurrent duplicate clicks', async () => {
    let resolveFirst!: (value: string) => void
    const seen: string[] = []

    const first = executeIdempotent({ scope: 'admin:test', operationKey: 'op-1' }, (key) => {
      seen.push(key)
      return new Promise<string>((resolve) => {
        resolveFirst = resolve
      })
    })
    const second = executeIdempotent({ scope: 'admin:test', operationKey: 'op-1' }, async (key) => {
      seen.push(key)
      throw { status: 409, message: 'in progress' }
    })

    await expect(second).rejects.toMatchObject({ status: 409 })
    expect(seen).toHaveLength(2)
    expect(seen[1]).toBe(seen[0])
    expect(sessionStorage.getItem('tokenrouter:admin:test:7:op-1')).toBe(seen[0])

    resolveFirst('ok')
    await expect(first).resolves.toBe('ok')
    expect(sessionStorage.getItem('tokenrouter:admin:test:7:op-1')).toBeNull()
  })

  /**
   * Switching actors after a failure isolates pending keys per actor ID and
   * never clears another actor's unresolved entry.
   */
  it('isolates pending keys by actorID', async () => {
    const firstKey = await executeIdempotent(
      { scope: 'admin:balance', operationKey: 'u1' },
      async (key) => {
        throw Object.assign(new Error('timeout'), { key })
      },
    ).catch((err) => err.key as string)

    localStorage.setItem('auth_user', JSON.stringify({ id: 99 }))
    let secondKey = ''
    await executeIdempotent({ scope: 'admin:balance', operationKey: 'u1' }, async (key) => {
      secondKey = key
    })

    expect(secondKey).not.toBe(firstKey)
    expect(sessionStorage.getItem('tokenrouter:admin:balance:7:u1')).toBe(firstKey)
    expect(sessionStorage.getItem('tokenrouter:admin:balance:99:u1')).toBeNull()
  })

  /**
   * Deterministic 4xx client errors clear the pending key, while transient
   * 408/409/429, 5xx, and network errors retain it for retry.
   */
  it('clears keys on deterministic 4xx and retains keys on transient or network errors', async () => {
    for (const status of [400, 401, 403, 404, 422]) {
      expect(isDeterministicIdempotencyError({ status })).toBe(true)
      expect(isDeterministicIdempotencyError({ response: { status } })).toBe(true)

      await expect(
        executeIdempotent({ scope: 'admin:det', operationKey: `s-${status}` }, async () => {
          throw { status }
        }),
      ).rejects.toMatchObject({ status })
      expect(sessionStorage.getItem(`tokenrouter:admin:det:7:s-${status}`)).toBeNull()
    }

    for (const error of [
      new Error('network error'),
      { status: 0 },
      { status: 408 },
      { status: 409 },
      { status: 429 },
      { status: 500 },
      { status: 502 },
      { response: { status: 503 } },
    ]) {
      expect(isDeterministicIdempotencyError(error)).toBe(false)
      const seen: string[] = []
      await expect(
        executeIdempotent({ scope: 'admin:retry', operationKey: 'shared' }, async (key) => {
          seen.push(key)
          throw error
        }),
      ).rejects.toBe(error)
      await executeIdempotent({ scope: 'admin:retry', operationKey: 'shared' }, async (key) => {
        seen.push(key)
      })
      expect(seen[1]).toBe(seen[0])
      expect(sessionStorage.getItem('tokenrouter:admin:retry:7:shared')).toBeNull()
    }
  })

  /**
   * Explicit caller-supplied keys bypass caching and leave any existing pending
   * entry untouched, and clearPendingIdempotencyKey discards cached keys safely.
   */
  it('honors explicit idempotencyKey and does not let stale completions wipe newer keys', async () => {
    let resolveStale!: () => void
    const stale = executeIdempotent({ scope: 'admin:stale', operationKey: '1' }, () => {
      return new Promise<void>((resolve) => {
        resolveStale = resolve
      })
    })
    clearPendingIdempotencyKey({ scope: 'admin:stale', operationKey: '1' })

    let newerKey = ''
    await expect(
      executeIdempotent({ scope: 'admin:stale', operationKey: '1' }, async (key) => {
        newerKey = key
        throw new Error('network error')
      }),
    ).rejects.toThrow('network error')

    resolveStale()
    await stale
    expect(sessionStorage.getItem('tokenrouter:admin:stale:7:1')).toBe(newerKey)

    let usedExplicit = ''
    await executeIdempotent(
      { scope: 'admin:stale', operationKey: '1', idempotencyKey: '  custom-key-42  ' },
      async (key) => {
        usedExplicit = key
      },
    )
    expect(usedExplicit).toBe('custom-key-42')
    expect(sessionStorage.getItem('tokenrouter:admin:stale:7:1')).toBe(newerKey)
  })

  /**
   * Generated headers always satisfy the backend's 128-byte printable ASCII
   * contract even when prefixes or operation keys are long or contain spaces.
   */
  it('bounds generated keys to 128 printable ASCII characters', async () => {
    assertValidIdempotencyKey(generateIdempotencyKey('a'.repeat(200)))
    let header = ''
    await executeIdempotent(
      {
        scope: 'admin:very-long-scope',
        keyPrefix: 'p'.repeat(160),
        operationKey: `contains spaces/${'x'.repeat(180)}`,
      },
      async (key) => {
        header = key
      },
    )
    assertValidIdempotencyKey(header)
  })

  /**
   * Payload fingerprinting ignores object key order and undefined properties
   * while separating distinct values and tolerating cyclic structures.
   */
  it('fingerprints payloads deterministically and safely', () => {
    expect(fingerprintIdempotencyPayload({ b: 2, a: 1, ignored: undefined })).toBe(
      fingerprintIdempotencyPayload({ a: 1, b: 2 }),
    )
    expect(fingerprintIdempotencyPayload({ a: 1 })).not.toBe(
      fingerprintIdempotencyPayload({ a: 2 }),
    )
    expect(fingerprintIdempotencyPayload(['ab', 'c'])).not.toBe(
      fingerprintIdempotencyPayload(['a', 'bc']),
    )
    expect(fingerprintIdempotencyPayload(-0)).toBe(fingerprintIdempotencyPayload(0))
    const cyclic: Record<string, unknown> = { when: new Date('2026-01-01T00:00:00Z') }
    cyclic.self = cyclic
    expect(fingerprintIdempotencyPayload(cyclic)).toMatch(/^[0-9a-f]{16}$/)
  })
})

describe('all 16 idempotent frontend endpoints', () => {
  beforeEach(() => {
    localStorage.clear()
    sessionStorage.clear()
    localStorage.setItem('auth_user', JSON.stringify({ id: 7 }))
    post.mockReset()
    post.mockResolvedValue({ data: {} })
  })

  const endpoints: Array<{
    name: string
    expectedUrl: string
    invoke: () => Promise<unknown>
  }> = [
    {
      name: 'admin.users.updateBalance',
      expectedUrl: '/admin/users/5/balance',
      invoke: () => updateBalance(5, 10, 'add', 'bonus'),
    },
    {
      name: 'admin.redeem.generate',
      expectedUrl: '/admin/redeem-codes/generate',
      invoke: () => generateRedeemCodes(2, 'balance', 10),
    },
    {
      name: 'admin.subscriptions.extend',
      expectedUrl: '/admin/subscriptions/9/extend',
      invoke: () => extendSubscription(9, { days: 30 }),
    },
    {
      name: 'keys.createWithPayload',
      expectedUrl: '/keys',
      invoke: () => createApiKey({ name: 'k1', group_id: 1 }),
    },
    {
      name: 'admin.providers.create',
      expectedUrl: '/admin/providers',
      invoke: () => createProvider({ name: 'p1' } as Parameters<typeof createProvider>[0]),
    },
    {
      name: 'admin.providers.duplicate',
      expectedUrl: '/admin/providers/3/duplicate',
      invoke: () => duplicateProvider(3),
    },
    {
      name: 'admin.providers.importData',
      expectedUrl: '/admin/providers/data',
      invoke: () => importData({ data: {} as Parameters<typeof importData>[0]['data'] }),
    },
    {
      name: 'admin.providers.importCodexSession',
      expectedUrl: '/admin/providers/import/codex-session',
      invoke: () => importCodexSession({} as Parameters<typeof importCodexSession>[0]),
    },
    {
      name: 'admin.groups.duplicate',
      expectedUrl: '/admin/groups/4/duplicate',
      invoke: () => duplicateGroup(4),
    },
    {
      name: 'admin.proxies.create',
      expectedUrl: '/admin/proxies',
      invoke: () => createProxy({ name: 'px1' } as Parameters<typeof createProxy>[0]),
    },
    {
      name: 'admin.usage.createCleanupTask',
      expectedUrl: '/admin/usage/cleanup-tasks',
      invoke: () => createCleanupTask({} as Parameters<typeof createCleanupTask>[0]),
    },
    {
      name: 'admin.usage.createExportTask',
      expectedUrl: '/admin/usage/export-tasks',
      invoke: () => createAdminExportTask({} as Parameters<typeof createAdminExportTask>[0]),
    },
    {
      name: 'usage.createExportTask',
      expectedUrl: '/usage/export-tasks',
      invoke: () => createUserExportTask({} as Parameters<typeof createUserExportTask>[0]),
    },
    {
      name: 'admin.system.performUpdate',
      expectedUrl: '/admin/system/update',
      invoke: () => performUpdate(),
    },
    {
      name: 'admin.system.rollback',
      expectedUrl: '/admin/system/rollback',
      invoke: () => rollback('0.1.146'),
    },
    {
      name: 'admin.system.restartService',
      expectedUrl: '/admin/system/restart',
      invoke: () => restartService(),
    },
  ]

  /**
   * Every backend-idempotent panel endpoint called from the frontend sends a
   * valid Idempotency-Key header so disabling observe_only never rejects it.
   */
  it.each(endpoints)(
    '$name sends a valid Idempotency-Key header',
    async ({ expectedUrl, invoke }) => {
      await invoke()
      expect(post).toHaveBeenCalledTimes(1)
      expect(post.mock.calls[0][0]).toBe(expectedUrl)
      const config = post.mock.calls[0][2] as { headers?: Record<string, string> } | undefined
      assertValidIdempotencyKey(config?.headers?.['Idempotency-Key'])
      expect(sessionStorage.length).toBe(0)
    },
  )

  /**
   * Retrying a failed balance update with identical parameters reuses the same
   * Idempotency-Key, while editing the amount issues a fresh key so the backend
   * does not reject it as a payload conflict.
   */
  it('reuses key on retry with identical payload and allocates a fresh key when payload changes', async () => {
    post.mockRejectedValueOnce({ status: 503 })
    await expect(updateBalance(5, 10, 'add', 'bonus')).rejects.toMatchObject({ status: 503 })
    const firstKey = post.mock.calls[0][2].headers['Idempotency-Key']

    post.mockResolvedValueOnce({ data: {} })
    await updateBalance(5, 20, 'add', 'bonus')
    const changedKey = post.mock.calls[1][2].headers['Idempotency-Key']
    expect(changedKey).not.toBe(firstKey)

    post.mockResolvedValueOnce({ data: {} })
    await updateBalance(5, 10, 'add', 'bonus')
    const retriedKey = post.mock.calls[2][2].headers['Idempotency-Key']
    expect(retriedKey).toBe(firstKey)
  })
})
