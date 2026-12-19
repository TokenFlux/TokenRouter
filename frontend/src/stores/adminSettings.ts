import { defineStore } from 'pinia'
import { onScopeDispose, ref } from 'vue'
import { adminAPI } from '@/api'
import type { CustomMenuItem } from '@/api/settings.types'

// adminSettings.ts caches administrator navigation switches and custom menu entries.
// Browser storage supplies initial switch values before the settings and payment
// requests complete, reducing changes to visible navigation during startup.
//
// Requests use Promise.allSettled with a generation counter so partial failures keep
// successful data without marking the store loaded, forced refreshes supersede active
// reads, and reset() drops in-flight responses and clears cached browser flags on
// logout or account switch. Local setters update individual switches without marking
// custom menus loaded.

// useAdminSettingsStore exposes administrator navigation switches and custom menus
// through Pinia. Browser-cached switches initialize synchronously, and an application-lifetime listener applies operations-disabled signals when window is available.
export const useAdminSettingsStore = defineStore('adminSettings', () => {
  const OPS_MONITORING_CACHE_KEY = 'ops_monitoring_enabled_cached'
  const OPS_REALTIME_CACHE_KEY = 'ops_realtime_monitoring_enabled_cached'
  const PAYMENT_ENABLED_CACHE_KEY = 'payment_enabled_cached'

  // loaded tracks whether both settings and payment config have completed cleanly;
  // generation and activePromise coordinate deduplication, force refresh, and reset.
  const loaded = ref(false)
  const loading = ref(false)
  let generation = 0
  let activePromise: Promise<void> | null = null

  // readCachedBool reads literal true or false from a browser storage key. Missing,
  // invalid, or inaccessible values return the supplied default so navigation
  // initialization can continue without storage.
  const readCachedBool = (key: string, defaultValue: boolean): boolean => {
    try {
      const raw = localStorage.getItem(key)
      if (raw === 'true') return true
      if (raw === 'false') return false
    } catch {
      // Browser storage may be unavailable during initialization; use the supplied
      // default so cached navigation reads can still complete.
    }
    return defaultValue
  }

  // writeCachedBool attempts to persist a navigation switch as a boolean string. Storage
  // failures are suppressed because reactive navigation state has already been updated
  // by the calling action.
  const writeCachedBool = (key: string, value: boolean) => {
    try {
      localStorage.setItem(key, value ? 'true' : 'false')
    } catch {
      // Reactive switches are already published by the caller; ignore storage
      // failure so navigation keeps the locally selected state.
    }
  }

  // removeCachedBool deletes a cached switch key when resetting the store on logout.
  const removeCachedBool = (key: string) => {
    try {
      localStorage.removeItem(key)
    } catch {
      // Ignore unavailable storage during session cleanup.
    }
  }

  // Navigation switches initialize from browser storage before network loading;
  // customMenuItems is populated from administrator settings after the combined request
  // succeeds.
  const opsMonitoringEnabled = ref(readCachedBool(OPS_MONITORING_CACHE_KEY, true))
  const opsRealtimeMonitoringEnabled = ref(readCachedBool(OPS_REALTIME_CACHE_KEY, true))
  const paymentEnabled = ref(readCachedBool(PAYMENT_ENABLED_CACHE_KEY, false))
  const customMenuItems = ref<CustomMenuItem[]>([])

  // fetch loads administrator settings and payment availability via Promise.allSettled.
  // Ordinary concurrent calls share the active promise; force starts a new generation
  // that supersedes any in-flight request. Each fulfilled response publishes on its own,
  // while loaded becomes true only when both requests succeed.
  async function fetch(force = false): Promise<void> {
    if (loaded.value && !force) return
    if (activePromise && !force) return activePromise

    const currentGeneration = ++generation
    loading.value = true
    const requestPromise = Promise.allSettled([
      adminAPI.settings.getSettings(),
      adminAPI.payment.getConfig(),
    ])
      .then(([settingsResult, paymentResult]) => {
        if (currentGeneration !== generation) return

        if (settingsResult.status === 'fulfilled') {
          const settings = settingsResult.value
          opsMonitoringEnabled.value = settings.ops_monitoring_enabled ?? true
          writeCachedBool(OPS_MONITORING_CACHE_KEY, opsMonitoringEnabled.value)

          opsRealtimeMonitoringEnabled.value = settings.ops_realtime_monitoring_enabled ?? true
          writeCachedBool(OPS_REALTIME_CACHE_KEY, opsRealtimeMonitoringEnabled.value)

          customMenuItems.value = Array.isArray(settings.custom_menu_items)
            ? settings.custom_menu_items
            : []
        } else {
          console.error('[adminSettings] Failed to fetch settings:', settingsResult.reason)
        }

        if (paymentResult.status === 'fulfilled') {
          paymentEnabled.value = paymentResult.value.data?.enabled ?? false
          writeCachedBool(PAYMENT_ENABLED_CACHE_KEY, paymentEnabled.value)
        } else {
          console.error('[adminSettings] Failed to fetch payment config:', paymentResult.reason)
        }

        if (settingsResult.status === 'fulfilled' && paymentResult.status === 'fulfilled') {
          loaded.value = true
        }
      })
      .finally(() => {
        if (currentGeneration === generation) {
          loading.value = false
          activePromise = null
        }
      })

    activePromise = requestPromise
    return requestPromise
  }

  // setOpsMonitoringEnabledLocal publishes operations monitoring and attempts to persist
  // the switch without marking customMenuItems loaded.
  function setOpsMonitoringEnabledLocal(value: boolean) {
    opsMonitoringEnabled.value = value
    writeCachedBool(OPS_MONITORING_CACHE_KEY, value)
  }

  // setOpsRealtimeMonitoringEnabledLocal publishes realtime monitoring and attempts to
  // persist the switch without marking customMenuItems loaded.
  function setOpsRealtimeMonitoringEnabledLocal(value: boolean) {
    opsRealtimeMonitoringEnabled.value = value
    writeCachedBool(OPS_REALTIME_CACHE_KEY, value)
  }

  // reset invalidates in-flight fetches, clears administrator menus and flags, and
  // removes the three cached switch keys so a subsequent user starts cleanly.
  function reset() {
    generation++
    activePromise = null
    loaded.value = false
    loading.value = false
    opsMonitoringEnabled.value = true
    opsRealtimeMonitoringEnabled.value = true
    paymentEnabled.value = false
    customMenuItems.value = []
    removeCachedBool(OPS_MONITORING_CACHE_KEY)
    removeCachedBool(OPS_REALTIME_CACHE_KEY)
    removeCachedBool(PAYMENT_ENABLED_CACHE_KEY)
  }

  // eventHandlerCleanup retains the installed handler closure for this store lifetime
  // and acts as the marker that prevents duplicate listener registration.
  let eventHandlerCleanup: (() => void) | null = null

  // initializeEventListeners registers the operations-disabled event once for this store
  // instance. Its retained cleanup closure also acts as the installation marker; window-access failures are suppressed for environments lacking browser events.
  function initializeEventListeners() {
    if (eventHandlerCleanup) return

    try {
      // handler disables operations navigation after the interceptor reports unavailable
      // monitoring.
      const handler = () => {
        setOpsMonitoringEnabledLocal(false)
      }
      window.addEventListener('ops-monitoring-disabled', handler)
      eventHandlerCleanup = () => {
        window.removeEventListener('ops-monitoring-disabled', handler)
      }
    } catch {
      // A browser event target may be unavailable in this environment; leave the
      // installation marker empty so later initialization can retry.
    }
  }

  if (typeof window !== 'undefined') {
    initializeEventListeners()
  }

  onScopeDispose(() => {
    eventHandlerCleanup?.()
    eventHandlerCleanup = null
  })

  return {
    loaded,
    loading,
    opsMonitoringEnabled,
    opsRealtimeMonitoringEnabled,
    paymentEnabled,
    customMenuItems,
    fetch,
    reset,
    setOpsMonitoringEnabledLocal,
    setOpsRealtimeMonitoringEnabledLocal,
  }
})
