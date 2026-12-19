import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { useAdminSettingsStore } from '@/stores/adminSettings'

// adminSettings.spec.ts checks partial-failure resilience, force-refresh
// supersession, local setter independence from loaded, and reset cleanup for
// administrator navigation switches and custom menus.

const mockGetSettings = vi.fn()
const mockGetPaymentConfig = vi.fn()

vi.mock('@/api/admin', () => ({
  adminAPI: {
    settings: {
      getSettings: (...args: unknown[]) => mockGetSettings(...args),
    },
    payment: {
      getConfig: (...args: unknown[]) => mockGetPaymentConfig(...args),
    },
  },
}))

describe('useAdminSettingsStore', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    localStorage.clear()
    vi.clearAllMocks()
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  // Keeps fulfilled settings when payment config rejects without locking loaded=true,
  // allowing a later ordinary fetch to retry.
  it('uses Promise.allSettled and leaves loaded false on partial failure', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    mockGetSettings.mockResolvedValueOnce({
      ops_monitoring_enabled: false,
      ops_realtime_monitoring_enabled: true,
      custom_menu_items: [{ id: 'm1', label: 'Ops', visibility: 'admin', sort_order: 1 }],
    })
    mockGetPaymentConfig.mockRejectedValueOnce(new Error('payment unavailable'))

    const store = useAdminSettingsStore()
    await store.fetch()

    expect(store.opsMonitoringEnabled).toBe(false)
    expect(store.customMenuItems).toHaveLength(1)
    expect(store.loaded).toBe(false)
    expect('setPaymentEnabledLocal' in store).toBe(false)

    mockGetSettings.mockResolvedValueOnce({
      ops_monitoring_enabled: true,
      ops_realtime_monitoring_enabled: false,
      custom_menu_items: [],
    })
    mockGetPaymentConfig.mockResolvedValueOnce({ data: { enabled: true } })

    await store.fetch()
    expect(store.loaded).toBe(true)
    expect(store.paymentEnabled).toBe(true)
    expect(store.opsMonitoringEnabled).toBe(true)
  })

  // Local switch updates must not mark loaded=true before fetch completes, otherwise
  // custom menus would never be fetched automatically.
  it('does not mark loaded when local switch updates run before fetch', async () => {
    const store = useAdminSettingsStore()
    window.dispatchEvent(new Event('ops-monitoring-disabled'))
    expect(store.opsMonitoringEnabled).toBe(false)
    expect(store.loaded).toBe(false)

    store.setOpsRealtimeMonitoringEnabledLocal(false)
    expect(store.opsRealtimeMonitoringEnabled).toBe(false)
    expect(store.loaded).toBe(false)
  })

  // Forced refresh supersedes an in-flight request so the stale response cannot
  // overwrite the newer result, while reset drops in-flight data and clears storage.
  it('respects force during in-flight fetch and clears storage on reset', async () => {
    let resolveFirstSettings!: (value: unknown) => void
    let resolveSecondSettings!: (value: unknown) => void
    mockGetSettings
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveFirstSettings = resolve
          }),
      )
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveSecondSettings = resolve
          }),
      )
    mockGetPaymentConfig
      .mockResolvedValueOnce({ data: { enabled: false } })
      .mockResolvedValueOnce({ data: { enabled: true } })

    const store = useAdminSettingsStore()
    const first = store.fetch()
    const forced = store.fetch(true)
    expect(mockGetSettings).toHaveBeenCalledTimes(2)

    resolveSecondSettings({
      ops_monitoring_enabled: true,
      ops_realtime_monitoring_enabled: true,
      custom_menu_items: [{ id: 'fresh', label: 'Fresh', visibility: 'admin', sort_order: 1 }],
    })
    await forced
    expect(store.paymentEnabled).toBe(true)
    expect(store.customMenuItems[0].id).toBe('fresh')

    resolveFirstSettings({
      ops_monitoring_enabled: false,
      ops_realtime_monitoring_enabled: false,
      custom_menu_items: [{ id: 'stale', label: 'Stale', visibility: 'admin', sort_order: 1 }],
    })
    await first
    expect(store.paymentEnabled).toBe(true)
    expect(store.customMenuItems[0].id).toBe('fresh')

    store.reset()
    expect(store.loaded).toBe(false)
    expect(store.customMenuItems).toEqual([])
    expect(localStorage.getItem('ops_monitoring_enabled_cached')).toBeNull()
    expect(localStorage.getItem('ops_realtime_monitoring_enabled_cached')).toBeNull()
    expect(localStorage.getItem('payment_enabled_cached')).toBeNull()
  })
})
