import { beforeEach, describe, expect, it, vi } from 'vitest'

/**
 * { post } provide the controlled request fixtures used by admin.users tests to
 * inspect their observable results.
 */
const { post } = vi.hoisted(() => ({
  post: vi.fn(),
}))

vi.mock('@/api/client', () => ({
  apiClient: {
    post,
  },
}))

import {
  batchUpdateLimits,
  type BatchUpdateUserLimitsRequest,
  type BatchUpdateUserLimitsResponse,
} from '@/api/admin/users'

/**
 * admin.users.spec.ts checks administrator batch limit updates. Request mocks
 * protect the transmitted limit fields, while compile-time assertions record
 * the expected request and response type shapes alongside runtime tests.
 */

/**
 * Assert rejects a compile-time test when its argument is not the literal true
 * type.
 */
type Assert<T extends true> = T

/**
 * IsExact compares assignability in both directions for the batch-limit type
 * assertions.
 */
type IsExact<T, U> =
  (<G>() => G extends T ? 1 : 2) extends <G>() => G extends U ? 1 : 2
    ? (<G>() => G extends U ? 1 : 2) extends <G>() => G extends T ? 1 : 2
      ? true
      : false
    : false

/**
 * batchRequestContractExact provides the controlled compile-time type assertions
 * used by admin.users tests to inspect their observable results.
 */
const batchRequestContractExact: Assert<
  IsExact<
    BatchUpdateUserLimitsRequest,
    {
      user_ids: number[] // Recorded user ids.
      all?: boolean // All-users selection flag.
      concurrency?: number // Concurrent request limit.
      rpm_limit?: number // Configured requests-per-minute limit.
      api_key_limit?: number // Account-owned key limit.
      balance_recharge_multiplier?: number | null // Optional personal recharge override.
    }
  >
> = true
/**
 * batchResponseContractExact provides the controlled compile-time type
 * assertions used by admin.users tests to inspect their observable results.
 */
const batchResponseContractExact: Assert<
  IsExact<
    BatchUpdateUserLimitsResponse,
    {
      affected: number // Affected record count.
    }
  >
> = true

describe('admin users api batch limit updates', () => {
  beforeEach(() => {
    post.mockReset()
  })

  /**
   * A batch limit request supplies an explicit zero RPM limit and selected
   * users. One POST carries exactly those fields, and the returned affected
   * count remains available.
   */
  it('posts batch limit updates once with only the supplied limit fields', async () => {
    const request: BatchUpdateUserLimitsRequest = {
      user_ids: [4, 7],
      all: false,
      rpm_limit: 0,
    }
    post.mockResolvedValue({ data: { affected: 2 } satisfies BatchUpdateUserLimitsResponse })

    const result = await batchUpdateLimits(request)

    expect(post).toHaveBeenCalledWith('/admin/users/batch-limits', request)
    expect(result).toEqual({ affected: 2 })
    expect(batchRequestContractExact).toBe(true)
    expect(batchResponseContractExact).toBe(true)
  })
})
