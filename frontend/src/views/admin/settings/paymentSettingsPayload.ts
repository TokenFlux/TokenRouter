import {
  DEFAULT_PAYMENT_CURRENCY,
  isExplicitPaymentCurrency,
  normalizeExchangeRateSettings,
  normalizePaymentCurrency,
} from '@/utils/payment/currency'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import type { SettingsForm } from './settingsState'
import type { UpdateSettingsRequest } from '@/api/admin/settings.types'

/**
 * paymentSettingsPayload.ts validates currency exchange-rate drafts and builds
 * the payment fields in the bulk settings request from the shared draft.
 * Numeric controls are coerced with field-specific defaults, base currency and
 * foreign exchange rates are normalized to uppercase three-letter ISO codes,
 * and legacy CNY subscription rate fields stay synchronized with USD entries.
 */

/**
 * createPaymentSettingsValidation creates setup-bound validation for payment
 * base currency and foreign settlement exchange rates before bulk submission.
 */
export function createPaymentSettingsValidation(
  form: Pick<
    SettingsForm,
    | 'payment_enabled'
    | 'payment_base_currency'
    | 'payment_exchange_rate_auto_currencies'
    | 'payment_exchange_rates'
  >,
) {
  const { t } = useI18n()
  const appStore = useAppStore()

  /**
   * validateExchangeRates verifies that the configured base currency and every
   * active foreign-rate row hold distinct valid three-letter ISO codes and
   * finite positive rate values. Invalid rows report an error toast and return
   * false so incomplete drafts are not silently dropped on save.
   */
  function validateExchangeRates(): boolean {
    const rawBase = String(form.payment_base_currency || DEFAULT_PAYMENT_CURRENCY).trim()
    if (!isExplicitPaymentCurrency(rawBase)) {
      appStore.showError(t('payment.errors.INVALID_PAYMENT_BASE_CURRENCY'))
      return false
    }
    const base = normalizePaymentCurrency(rawBase)
    form.payment_base_currency = base
    const rates = form.payment_exchange_rates
    if (!rates || typeof rates !== 'object') {
      form.payment_exchange_rates = {}
      return true
    }
    for (const [rawCode, rawRate] of Object.entries(rates)) {
      const code = rawCode.trim().toUpperCase()
      if (!isExplicitPaymentCurrency(code) || code === base) {
        appStore.showError(
          t('admin.settings.payment.exchangeRateCurrencyInvalid', { baseCurrency: base }),
        )
        return false
      }
      if (form.payment_exchange_rate_auto_currencies.includes(code)) continue
      const rate = Number(rawRate)
      if (!Number.isFinite(rate) || rate <= 0) {
        appStore.showError(
          t('admin.settings.payment.exchangeRatePositiveRequired', { currency: code }),
        )
        return false
      }
    }
    return true
  }

  return { validateExchangeRates }
}

/**
 * buildPaymentSettingsPayload returns payment request fields with numeric
 * defaults and normalized multi-currency exchange rates applied. Falsy or
 * nonnumeric amounts become zero, recharge multiplier and cancellation window
 * become one, and cancellation count becomes ten; method fees and enabled
 * types remain shared references.
 */
export function buildPaymentSettingsPayload(
  form: Pick<
    SettingsForm,
    | 'payment_enabled'
    | 'payment_base_currency'
    | 'payment_exchange_rate_auto_currencies'
    | 'payment_exchange_rates'
    | 'payment_min_amount'
    | 'payment_max_amount'
    | 'payment_daily_limit'
    | 'payment_max_pending_orders'
    | 'payment_order_timeout_minutes'
    | 'payment_balance_disabled'
    | 'payment_balance_recharge_multiplier'
    | 'payment_subscription_usd_to_cny_rate'
    | 'payment_recharge_fee_rate'
    | 'payment_method_fees'
    | 'payment_enabled_types'
    | 'payment_load_balance_strategy'
    | 'payment_cancel_rate_limit_enabled'
    | 'payment_cancel_rate_limit_max'
    | 'payment_cancel_rate_limit_window'
    | 'payment_cancel_rate_limit_unit'
    | 'payment_cancel_rate_limit_window_mode'
    | 'payment_alipay_force_qrcode'
    | 'payment_alipay_mobile_precreate_deep_link'
  >,
  includeRates: boolean,
): Pick<
  UpdateSettingsRequest,
  | 'payment_enabled'
  | 'payment_base_currency'
  | 'payment_exchange_rate_auto_currencies'
  | 'payment_exchange_rates'
  | 'payment_min_amount'
  | 'payment_max_amount'
  | 'payment_daily_limit'
  | 'payment_max_pending_orders'
  | 'payment_order_timeout_minutes'
  | 'payment_balance_disabled'
  | 'payment_balance_recharge_multiplier'
  | 'payment_subscription_usd_to_cny_rate'
  | 'payment_recharge_fee_rate'
  | 'payment_method_fees'
  | 'payment_enabled_types'
  | 'payment_load_balance_strategy'
  | 'payment_cancel_rate_limit_enabled'
  | 'payment_cancel_rate_limit_max'
  | 'payment_cancel_rate_limit_window'
  | 'payment_cancel_rate_limit_unit'
  | 'payment_cancel_rate_limit_window_mode'
  | 'payment_alipay_force_qrcode'
  | 'payment_alipay_mobile_precreate_deep_link'
> {
  const baseCurrency = normalizePaymentCurrency(form.payment_base_currency)
  const exchangeRates = normalizeExchangeRateSettings(form.payment_exchange_rates, baseCurrency)
  // Automatic USD is resolved by the server from the effective table, never the draft.
  const syncedLegacyUsdToCnyRate =
    baseCurrency === DEFAULT_PAYMENT_CURRENCY ? Number(exchangeRates.USD) || 0 : 0

  return {
    // Numeric controls can contain input strings; each coercion applies the
    // request default for that field when conversion is falsy.
    payment_enabled: form.payment_enabled,

    ...(includeRates
      ? {
          payment_base_currency: baseCurrency,
          payment_exchange_rates: exchangeRates,
          payment_exchange_rate_auto_currencies: [...form.payment_exchange_rate_auto_currencies],
          payment_subscription_usd_to_cny_rate: syncedLegacyUsdToCnyRate,
        }
      : {}),

    payment_min_amount: Number(form.payment_min_amount) || 0,

    payment_max_amount: Number(form.payment_max_amount) || 0,

    payment_daily_limit: Number(form.payment_daily_limit) || 0,

    payment_max_pending_orders: Number(form.payment_max_pending_orders) || 0,

    payment_order_timeout_minutes: Number(form.payment_order_timeout_minutes) || 0,

    payment_balance_disabled: form.payment_balance_disabled,

    payment_balance_recharge_multiplier: Number(form.payment_balance_recharge_multiplier) || 1,

    payment_recharge_fee_rate: Number(form.payment_recharge_fee_rate) || 0,

    payment_method_fees: form.payment_method_fees,

    payment_enabled_types: form.payment_enabled_types,

    payment_load_balance_strategy: form.payment_load_balance_strategy,

    payment_cancel_rate_limit_enabled: form.payment_cancel_rate_limit_enabled,

    payment_cancel_rate_limit_max: Number(form.payment_cancel_rate_limit_max) || 10,

    payment_cancel_rate_limit_window: Number(form.payment_cancel_rate_limit_window) || 1,

    payment_cancel_rate_limit_unit: form.payment_cancel_rate_limit_unit,

    payment_cancel_rate_limit_window_mode: form.payment_cancel_rate_limit_window_mode,

    payment_alipay_force_qrcode: form.payment_alipay_force_qrcode,

    payment_alipay_mobile_precreate_deep_link: form.payment_alipay_mobile_precreate_deep_link,
  }
}
