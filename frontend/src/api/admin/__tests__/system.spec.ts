import { afterEach, describe, expect, it, vi } from 'vitest'
import { probeServiceHealth } from '../system'
import { buildGatewayUrl } from '../../url'

/**
 * system.spec.ts checks that the readiness health probe targets the gateway URL
 * derived from the configured API base with uncached GET semantics.
 */

describe('systemAPI.probeServiceHealth', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('requests buildGatewayUrl(/health) with no-cache', async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(new Response('ok', { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)

    await expect(probeServiceHealth()).resolves.toBe(true)
    expect(fetchMock).toHaveBeenCalledWith(buildGatewayUrl('/health'), {
      method: 'GET',
      cache: 'no-cache',
    })
  })
})
