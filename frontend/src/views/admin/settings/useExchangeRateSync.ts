import { computed, ref, watch, type Ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { ExchangeRateResult } from '@/api/admin/payment'
import type { SystemSettings } from '@/api/admin/settings.types'
import { useDirtyTracker } from '@/composables/useDirtyTracker'
import { useAppStore } from '@/stores/app'
import { extractI18nErrorMessage } from '@/utils/apiError'
import type { SettingsTab } from './useNavigationSettings'
import type { PaymentSettingsForm } from './usePaymentSettings'

/**
 * useExchangeRateSync.ts separates saved automatic quotes from the bulk settings
 * draft. A background read can update the display but cannot make the page dirty
 * or transfer an amount to a different base currency.
 */

/** useExchangeRateSync owns automatic row display, mode changes and refresh requests. */
export function useExchangeRateSync(form: PaymentSettingsForm, activeTab: Ref<SettingsTab>) {
  const { t } = useI18n()
  const appStore = useAppStore()
  const saved = ref<ExchangeRateResult>()
  const syncingRates = ref(false)
  const { dirty: ratesDirty, markClean } = useDirtyTracker({
    rates: () => ({
      enabled: form.payment_enabled,
      base: form.payment_base_currency,
      automatic: form.payment_exchange_rate_auto_currencies,
      manual: form.payment_exchange_rates,
    }),
  })
  const hasAutomaticRates = computed(() => form.payment_exchange_rate_auto_currencies.length > 0)
  const current = computed(() =>
    saved.value?.base_currency === form.payment_base_currency ? saved.value : undefined,
  )
  const exchangeRateEntries = computed(() =>
    Object.entries(form.payment_exchange_rates).map(([currency, manual]) => {
      const automatic = form.payment_exchange_rate_auto_currencies.includes(currency)
      const status = automatic ? current.value?.exchange_rate_sync_state[currency] : undefined
      const rate = automatic ? (current.value?.exchange_rates[currency] ?? 0) : manual
      const cutoff = new Date(Date.now() - 7 * 86400000).toISOString().slice(0, 10)
      return {
        currency,
        automatic,
        rate,
        status,
        stale: !!status?.quote_date && status.quote_date < cutoff,
      }
    }),
  )
  const lastRateSync = computed(() =>
    exchangeRateEntries.value.reduce((latest, entry) => {
      const timestamp = Date.parse(entry.status?.last_success_at ?? '')
      return timestamp > latest ? timestamp : latest
    }, 0),
  )
  let generation = 0

  /** acceptExchangeRates establishes a new baseline after load, save or discard. */
  function acceptExchangeRates(response: SystemSettings) {
    generation++
    saved.value = {
      base_currency: form.payment_base_currency,
      exchange_rates: { ...response.payment_exchange_rates },
      exchange_rate_auto_currencies: [...form.payment_exchange_rate_auto_currencies],
      exchange_rate_sync_state: response.payment_exchange_rate_sync_state ?? {},
    }
    markClean()
  }

  /** setAutomaticRate freezes the displayed quote for manual editing, never a different pair. */
  function setAutomaticRate(currency: string, automatic: boolean) {
    const codes = form.payment_exchange_rate_auto_currencies
    if (codes.includes(currency) === automatic) return
    form.payment_exchange_rates[currency] = automatic
      ? 0
      : (current.value?.exchange_rates[currency] ?? 0)
    form.payment_exchange_rate_auto_currencies = automatic
      ? [...codes, currency].sort()
      : codes.filter((code) => code !== currency)
  }

  /** refreshRates publishes only current automatic observations, not unrelated persisted settings. */
  async function refreshRates(force: boolean) {
    if (ratesDirty.value || syncingRates.value || !hasAutomaticRates.value) return
    const request = ++generation
    if (force) syncingRates.value = true
    try {
      const { data } = force
        ? await adminAPI.payment.syncExchangeRates()
        : await adminAPI.payment.getConfig()
      if (request !== generation || ratesDirty.value || !saved.value) return
      if (
        data.base_currency !== saved.value.base_currency ||
        data.exchange_rate_auto_currencies?.join(',') !==
          saved.value.exchange_rate_auto_currencies.join(',')
      ) {
        if (force) appStore.showError(t('admin.settings.payment.exchangeConfigChanged'))
        return
      }
      const state = data.exchange_rate_sync_state ?? {}
      saved.value = {
        ...saved.value,
        exchange_rates: data.exchange_rates ?? {},
        exchange_rate_sync_state: state,
      }
      if (force) {
        if (Object.values(state).some((item) => item.error))
          appStore.showWarning(t('admin.settings.payment.exchangeSyncPartial'))
        else appStore.showSuccess(t('admin.settings.payment.exchangeSyncSuccess'))
      }
    } catch (error) {
      if (force)
        appStore.showError(extractI18nErrorMessage(error, t, 'payment.errors', t('common.error')))
    } finally {
      if (force) syncingRates.value = false
    }
  }

  // Poll local status briefly after enabling new currencies, then once a minute
  // while this tab is visible. A new baseline cancels the previous timer.
  watch(
    [activeTab, hasAutomaticRates, ratesDirty, () => form.payment_enabled],
    ([tab, , dirty], _, onCleanup) => {
      if (tab !== 'payment' || dirty || !form.payment_enabled || !hasAutomaticRates.value) return
      let timer: ReturnType<typeof setTimeout>
      let stopped = false
      let attempts = 0
      /** schedule starts another read only after the prior one completes. */
      function schedule() {
        if (stopped) return
        const pending = exchangeRateEntries.value.some(
          (row) => row.automatic && !row.status?.last_attempt_at,
        )
        timer = setTimeout(
          async () => {
            await refreshRates(false)
            schedule()
          },
          pending && attempts++ < 10 ? 2000 : 60000,
        )
      }
      schedule()
      onCleanup(() => {
        stopped = true
        clearTimeout(timer)
      })
    },
  )

  return {
    acceptExchangeRates,
    exchangeRateEntries,
    setAutomaticRate,
    hasAutomaticRates,
    ratesDirty,
    syncingRates,
    lastRateSync,
    syncExchangeRates: () => refreshRates(true),
  }
}
