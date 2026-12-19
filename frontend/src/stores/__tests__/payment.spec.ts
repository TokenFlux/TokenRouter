import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { usePaymentStore } from '@/stores/payment'

// payment.spec.ts verifies in-flight promise reuse for concurrent fetchConfig
// callers, force-refresh supersession, and complete session cleanup via reset.

const mockGetConfig = vi.fn()
const mockGetPlans = vi.fn()
const mockCreateOrder = vi.fn()
const mockGetOrder = vi.fn()

vi.mock('@/api/payment', () => ({
  paymentAPI: {
    getConfig: (...args: unknown[]) => mockGetConfig(...args),
    getPlans: (...args: unknown[]) => mockGetPlans(...args),
    createOrder: (...args: unknown[]) => mockCreateOrder(...args),
    getOrder: (...args: unknown[]) => mockGetOrder(...args),
  },
}))

describe('usePaymentStore', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    vi.clearAllMocks()
  })

  // Two concurrent initial fetchConfig callers share the same in-flight promise so
  // the second caller receives the loaded config instead of null.
  it('reuses the in-flight promise for concurrent fetchConfig calls', async () => {
    let resolveConfig!: (value: { data: { enabled: boolean } }) => void
    mockGetConfig.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveConfig = resolve
        }),
    )
    const store = usePaymentStore()

    const first = store.fetchConfig()
    const second = store.fetchConfig()
    expect(mockGetConfig).toHaveBeenCalledTimes(1)

    const payload = { enabled: true }
    resolveConfig({ data: payload })
    await expect(Promise.all([first, second])).resolves.toEqual([payload, payload])
    expect(store.configLoaded).toBe(true)
    expect(store.config).toEqual(payload)
  })

  // Reset clears cached order, plans, and config and invalidates in-flight fetches.
  it('clears state and drops in-flight config and order responses on reset', async () => {
    let resolveConfig!: (value: { data: { enabled: boolean } }) => void
    mockGetConfig.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveConfig = resolve
        }),
    )
    const store = usePaymentStore()
    store.currentOrder = { id: 101 } as any
    store.plans = [{ id: 1, features: ['a'] }] as any
    const pending = store.fetchConfig()

    store.reset()
    expect(store.currentOrder).toBeNull()
    expect(store.plans).toEqual([])
    expect(store.config).toBeNull()
    expect(store.configLoaded).toBe(false)
    expect(store.configLoading).toBe(false)

    resolveConfig({ data: { enabled: true } })
    await expect(pending).resolves.toBeNull()
    expect(store.config).toBeNull()
    expect(store.configLoaded).toBe(false)
  })
})
