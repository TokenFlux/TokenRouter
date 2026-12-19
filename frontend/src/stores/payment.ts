import { defineStore } from 'pinia'
import { ref } from 'vue'
import { paymentAPI } from '@/api/payment'
import type { PaymentConfig, PaymentOrder, CreateOrderRequest } from '@/api/payment.types'

// payment.ts caches payment configuration and coordinates checkout order creation
// and status polling. Configuration reads reuse loaded values and share an in-flight
// promise across concurrent callers.
//
// Generation counters discard responses that settle after reset or a forced refresh
// so another authenticated session cannot observe stale configuration or order data.

// usePaymentStore exposes payment configuration caching and checkout order helpers
// to Pinia consumers.
export const usePaymentStore = defineStore('payment', () => {
  // Payment state holds the cached configuration used by checkout screens across
  // route transitions.
  const config = ref<PaymentConfig | null>(null)

  // configPromise coordinates concurrent configuration reads; generation counters
  // discard responses from before a reset or forced refresh.
  const configLoaded = ref(false)
  let configGeneration = 0
  let configPromise: Promise<PaymentConfig | null> | null = null
  let orderGeneration = 0

  // fetchConfig returns loaded payment configuration for an ordinary read, shares
  // any active request across concurrent callers (never returning null while loading),
  // and starts a superseding request when force is true.
  async function fetchConfig(force = false): Promise<PaymentConfig | null> {
    if (configLoaded.value && !force) return config.value
    if (configPromise && !force) return configPromise

    const currentGeneration = ++configGeneration
    const requestPromise = paymentAPI
      .getConfig()
      .then((response) => {
        if (currentGeneration !== configGeneration) return null
        config.value = response.data
        configLoaded.value = true
        return config.value
      })
      .catch((error: unknown) => {
        if (currentGeneration === configGeneration) {
          console.error('[payment] Failed to fetch config:', error)
        }
        return null
      })
      .finally(() => {
        if (currentGeneration === configGeneration) {
          configPromise = null
        }
      })

    configPromise = requestPromise
    return requestPromise
  }

  // createOrder submits the supplied checkout parameters and returns the created order
  // data.
  async function createOrder(params: CreateOrderRequest) {
    const response = await paymentAPI.createOrder(params)
    return response.data
  }

  // pollOrderStatus reads the stored server order by identifier and returns its
  // response when the session generation has not been reset while awaiting the
  // request. A failed read logs its error and returns null so checkout can continue
  // its own polling or recovery flow.
  async function pollOrderStatus(orderId: number): Promise<PaymentOrder | null> {
    const currentGeneration = orderGeneration
    try {
      const response = await paymentAPI.getOrder(orderId)
      return currentGeneration === orderGeneration ? response.data : null
    } catch (error: unknown) {
      // A failed status read returns null so checkout can continue its own polling
      // or recovery flow.
      if (currentGeneration === orderGeneration) {
        console.error('[payment] Failed to poll order status:', error)
      }
      return null
    }
  }

  // reset clears cached configuration and invalidates in-flight requests so another
  // authenticated user cannot observe stale state.
  function reset() {
    configGeneration++
    orderGeneration++
    configPromise = null
    config.value = null
    configLoaded.value = false
  }

  return {
    config,
    configLoaded,
    fetchConfig,
    createOrder,
    pollOrderStatus,
    reset,
  }
})
