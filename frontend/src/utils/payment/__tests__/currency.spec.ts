import { describe, expect, it } from 'vitest'
import {
  canConvertPaymentCurrency,
  convertPaymentCurrency,
  currencySymbol,
  formatExchangeRateRelation,
  formatPaymentAmount,
  paymentCurrencyFractionDigits,
  paymentFeeBreakdown,
  resolveEffectiveExchangeRates,
  resolvePlanPricingCurrency,
} from '../currency'

/**
 * currency.spec.ts checks currency normalization, symbols, and decimal precision shared by
 * checkout and order display. The fixtures exercise Intl behavior and deterministic symbol
 * lookup with supplied numeric amounts, without payment API calls.
 */

describe('formatPaymentAmount', () => {
  // Currency display receives values with zero, two, and three fractional digits. The formatted
  // output must follow each currency's Intl precision rather than a fixed decimal count.
  it('uses the currency default fraction digits', () => {
    expect(formatPaymentAmount(100, 'JPY', 'en-US')).not.toContain('.00')
    expect(formatPaymentAmount(100, 'KRW', 'en-US')).not.toContain('.00')
    expect(formatPaymentAmount(100, 'HKD', 'en-US')).toContain('.00')
  })

  // Fee computation requests precision for currencies with different minor units. The returned
  // digit counts must match the precision used by payment amount display.
  it('exposes currency fraction digits for fee calculation', () => {
    expect(paymentCurrencyFractionDigits('JPY')).toBe(0)
    expect(paymentCurrencyFractionDigits('HKD')).toBe(2)
    expect(paymentCurrencyFractionDigits('KWD')).toBe(3)
  })

  // Fee-inclusive expectations must agree with decimal rounding on the server.
  it('rounds fixed fees and rounds percentage charges up to the currency unit', () => {
    expect(paymentFeeBreakdown(13.79, 0.3, 2.9, 'USD').payAmount).toBe(14.49)
    expect(paymentFeeBreakdown(100, 0.5, 0.01, 'JPY').payAmount).toBe(102)
    expect(paymentFeeBreakdown(1.005, 0.01, 2.5, 'KWD').payAmount).toBe(1.041)
  })

  // Currency labels can be absent or malformed at display time. Formatting must normalize those
  // values to the configured default while still producing a readable amount.
  it('normalizes invalid currencies to the default display currency', () => {
    expect(formatPaymentAmount(108, '', 'en-US')).toBe('¥108.00')
    expect(formatPaymentAmount(108, 'USD', 'en-US')).toBe('$108.00')
  })

  // Known symbols and an unmapped currency code enter the same lookup. Known currencies must use
  // deterministic configured symbols, while the unknown symbol remains its currency code.
  it('returns deterministic configured currency symbols', () => {
    expect(currencySymbol('CNY')).toBe('¥')
    expect(currencySymbol('USD')).toBe('$')
    expect(currencySymbol('NZD')).toBe('NZ$')
    expect(currencySymbol('KWD')).toBe('KWD')
  })

  // Cross-currency conversions pivot through the base currency using exact decimal rounding.
  // Missing foreign rates return null instead of charging 1:1, and eight-decimal low-unit
  // foreign rates preserve their significant digits in summary hints.
  it('converts across base and foreign currencies and rejects missing rates', () => {
    const rates = { USD: 7.25, EUR: 7.85, JPY: 0.048, VND: 0.00003937 }
    expect(convertPaymentCurrency(99, 'CNY', 'USD', 'CNY', rates)?.converted).toBe(13.66)
    expect(convertPaymentCurrency(100, 'CNY', 'USD', 'CNY', rates)?.converted).toBe(13.79)
    expect(convertPaymentCurrency(9.99, 'USD', 'CNY', 'CNY', { USD: 7.15 })?.converted).toBe(71.43)
    expect(convertPaymentCurrency(100, 'CNY', 'JPY', 'CNY', rates)?.converted).toBe(2083)
    expect(convertPaymentCurrency(100, 'EUR', 'USD', 'CNY', rates)?.converted).toBe(108.28)
    expect(convertPaymentCurrency(99, 'CNY', 'USD', 'CNY', {})).toBeNull()
    expect(canConvertPaymentCurrency('CNY', 'USD', 'CNY', {})).toBe(false)
    expect(canConvertPaymentCurrency('USD', 'USD', 'CNY', {})).toBe(true)
    expect(formatExchangeRateRelation('CNY', 'USD', 'CNY', rates)).toBe('1 USD = 7.25 CNY')
    expect(formatExchangeRateRelation('USD', 'VND', 'USD', { VND: 0.00003937 })).toBe(
      '1 VND = 0.00003937 USD',
    )
  })

  // Unlabeled plans inherit the payment base currency on modern deployments. Unmigrated
  // installations with only subscription_usd_to_cny_rate configured retain legacy implicit USD
  // pricing and synthesize the matching USD exchange-rate entry.
  it('resolves unlabeled plan currencies and legacy exchange-rate fallbacks', () => {
    expect(
      resolvePlanPricingCurrency('', {
        baseCurrency: 'CNY',
        hasExplicitExchangeRates: true,
        subscriptionUsdToCnyRate: 7.25,
      }),
    ).toBe('CNY')
    expect(
      resolvePlanPricingCurrency('', {
        baseCurrency: 'CNY',
        hasExplicitExchangeRates: false,
        subscriptionUsdToCnyRate: 7.25,
      }),
    ).toBe('USD')
    expect(
      resolveEffectiveExchangeRates({
        baseCurrency: 'CNY',
        exchangeRates: undefined,
        subscriptionUsdToCnyRate: 7.25,
      }),
    ).toEqual({ USD: 7.25 })
  })
})
