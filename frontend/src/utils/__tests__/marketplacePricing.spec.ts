import { afterEach, describe, expect, it, vi } from 'vitest'
import { computed } from 'vue'
import {
  formatPriceNumber,
  getCachedNumberFormat,
  pricingKind,
  requestPricingEntries,
  resolveDefaultNumberLocale,
  videoPricingEntries,
} from '../marketplacePricing'

/**
 * marketplacePricing.spec.ts tests availability of public video quotes, their row
 * identities, and cached decimal number formatting. Fixtures distinguish free amounts
 * from unavailable or invalid prices, keep named resolution entries separate from the
 * optional default-price row, and verify formatter reuse, plain-decimal isolation, and
 * runtime default-locale invalidation.
 */

describe('video marketplace prices', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  /**
   * A video quote combines named resolutions, a free resolution, and a free default.
   * All rows remain visible with distinct keys and the default appears last.
   */
  it('keeps free dimensions and a default in separate rows', () => {
    const quote = {
      pricing_mode: 'video' as const,
      price_status: 'priced' as const,
      video_prices: { '768p': 0.12, '2k': 0, 'default-price': 0.3 },
      video_price_per_second: 0,
    }
    expect(pricingKind(quote)).toBe('video')
    const entries = videoPricingEntries(quote)
    expect(entries).toHaveLength(4)
    expect(new Set(entries.map((item) => item.key)).size).toBe(4)
    expect(entries.at(-1)).toMatchObject({ resolution: null, price: 0 })
  })
  /**
   * Video quotes include a free default, missing amounts, invalid named amounts, and an
   * unavailable status. Classification accepts the free quote and rejects the unusable
   * combinations.
   */
  it('recognizes default-only video prices and rejects absent or invalid prices', () => {
    const base = { pricing_mode: 'video' as const, price_status: 'priced' as const }
    expect(pricingKind({ ...base, video_price_per_second: 0 })).toBe('video')
    expect(pricingKind(base)).toBe('unpriced')
    expect(pricingKind({ ...base, video_prices: { '2k': -1, '768p': Infinity } })).toBe('unpriced')
    expect(pricingKind({ ...base, price_status: 'unpriced', video_price_per_second: 1 })).toBe(
      'unpriced',
    )
  })

  /**
   * Per-request quotes list labeled units and a context-priced unit without a label.
   * Valid amounts, including a free unit, become rows; invalid amounts and an
   * unavailable status leave the quote unpriced.
   */
  it('classifies per-request units and keeps context pricing distinct', () => {
    const quote = {
      pricing_mode: 'per_request' as const,
      price_status: 'priced' as const,
      request_units: [
        { label: 'page', usd_per_unit: 0.0015 },
        { label: 'call', usd_per_unit: 0 },
        { usd_per_unit: 0.005 },
      ],
    }
    expect(pricingKind(quote)).toBe('per_request')
    const entries = requestPricingEntries(quote)
    expect(entries).toHaveLength(3)
    expect(entries[0]).toMatchObject({ label: 'page', price: 0.0015 })
    expect(entries[1]).toMatchObject({ label: 'call', price: 0 })
    expect(entries[2].label).toBeUndefined()
    expect(new Set(entries.map((item) => item.key)).size).toBe(3)

    expect(pricingKind({ ...quote, request_units: [] })).toBe('unpriced')
    expect(pricingKind({ ...quote, request_units: [{ label: 'x', usd_per_unit: -1 }] })).toBe(
      'unpriced',
    )
    expect(
      pricingKind({ ...quote, price_status: 'unpriced', request_units: quote.request_units }),
    ).toBe('unpriced')
  })

  /**
   * Repeated calls format amounts across the two-decimal, four-decimal, and up-to-six-decimal
   * magnitude tiers. Total Intl.NumberFormat constructions, including zero-argument probes,
   * occur once per precision tier and remain at zero across repeated warm-cache calls.
   */
  it('reuses cached Intl.NumberFormat instances across repeated price formatting calls', () => {
    const OriginalNumberFormat = Intl.NumberFormat
    const expectedFirst = new OriginalNumberFormat(undefined, {
      minimumFractionDigits: 2,
      maximumFractionDigits: 2,
    }).format(12.5)
    const spy = vi.spyOn(Intl, 'NumberFormat').mockImplementation(function (locales, options) {
      return new OriginalNumberFormat(locales, options)
    })

    expect(formatPriceNumber(12.5)).toBe(expectedFirst)
    expect(spy.mock.calls.length).toBe(1)

    formatPriceNumber(3)
    formatPriceNumber(99.95)
    expect(spy.mock.calls.length).toBe(1)

    formatPriceNumber(0.25)
    formatPriceNumber(0.05)
    expect(spy.mock.calls.length).toBe(2)

    formatPriceNumber(0.000125)
    formatPriceNumber(0)
    expect(spy.mock.calls.length).toBe(3)

    const expectedWarm = new OriginalNumberFormat(undefined, {
      minimumFractionDigits: 2,
      maximumFractionDigits: 2,
    }).format(1234.5)
    const countAfterWarmup = spy.mock.calls.length
    for (let index = 0; index < 1000; index++) {
      expect(formatPriceNumber(1234.5)).toBe(expectedWarm)
      resolveDefaultNumberLocale()
    }
    expect(spy.mock.calls.length).toBe(countAfterWarmup)
  })

  /**
   * Plain decimal formatters share precision bounds with currency formatters in the same
   * locale, and explicit locale tags or lists vary independently. Cached formatters must
   * construct decimal-only options and keep each locale and precision pair isolated.
   */
  it('keeps cached decimal formatters isolated from currency formatting and distinct locales', () => {
    const usd = new Intl.NumberFormat('en-US', {
      style: 'currency',
      currency: 'USD',
      minimumFractionDigits: 2,
      maximumFractionDigits: 2,
    }).format(12.5)
    const eur = new Intl.NumberFormat('en-US', {
      style: 'currency',
      currency: 'EUR',
      minimumFractionDigits: 2,
      maximumFractionDigits: 2,
    }).format(12.5)
    const usDecimal = getCachedNumberFormat('en-US', 2, 2)
    const deDecimal = getCachedNumberFormat('de-DE', 2, 2)
    const listDecimal = getCachedNumberFormat(['de-DE', 'en-US'], 2, 2)
    const usSingleDecimal = getCachedNumberFormat('en-US', 0, 1)

    expect(usd).toBe('$12.50')
    expect(eur).toBe('€12.50')
    expect(usDecimal.format(12.5)).toBe('12.50')
    expect(getCachedNumberFormat('en-US', 2, 2)).toBe(usDecimal)
    expect(deDecimal.format(1234.5)).toBe('1.234,50')
    expect(listDecimal.format(1234.5)).toBe('1.234,50')
    expect(usSingleDecimal.format(90)).toBe('90')
  })

  /**
   * Browser languagechange events switch the runtime default locale while keeping the same
   * Intl.NumberFormat constructor reference. Undefined locales, empty locale arrays, and
   * unsupported string or array locales that fell back to the default locale all clear and
   * trigger Vue computed consumers to reformat.
   */
  it('invalidates default-fallback cached formatters when languagechange fires', () => {
    const OriginalNumberFormat = Intl.NumberFormat
    let activeDefaultLocale = 'en-US'
    vi.spyOn(Intl, 'NumberFormat').mockImplementation(function (locales, options) {
      const hasSupportedExplicitLocale =
        locales !== undefined && OriginalNumberFormat.supportedLocalesOf(locales).length > 0
      return new OriginalNumberFormat(
        hasSupportedExplicitLocale ? locales : activeDefaultLocale,
        options,
      )
    })

    const unsupportedStringComputed = computed(() =>
      getCachedNumberFormat('tlh', 2, 2).format(1234.5),
    )

    expect(resolveDefaultNumberLocale()).toBe('en-US')
    expect(formatPriceNumber(1234.5)).toBe('1,234.50')
    expect(getCachedNumberFormat(undefined, 0, 1).format(12.5)).toBe('12.5')
    expect(getCachedNumberFormat([], 2, 2).format(1234.5)).toBe('1,234.50')
    expect(getCachedNumberFormat(['tlh'], 2, 2).format(1234.5)).toBe('1,234.50')
    expect(unsupportedStringComputed.value).toBe('1,234.50')

    activeDefaultLocale = 'de-DE'
    window.dispatchEvent(new Event('languagechange'))

    expect(resolveDefaultNumberLocale()).toBe('de-DE')
    expect(formatPriceNumber(1234.5)).toBe('1.234,50')
    expect(getCachedNumberFormat(undefined, 0, 1).format(12.5)).toBe('12,5')
    expect(getCachedNumberFormat([], 2, 2).format(1234.5)).toBe('1.234,50')
    expect(getCachedNumberFormat(['tlh'], 2, 2).format(1234.5)).toBe('1.234,50')
    expect(unsupportedStringComputed.value).toBe('1.234,50')
  })
})
