/**
 * currency.ts normalizes ISO 4217 currency codes, formats amounts, and converts
 * prices across pricing and settlement currencies for checkout, orders, and
 * administration. Invalid or empty currency labels resolve to CNY for display,
 * while valid three-letter ASCII codes preserve their identity even when the
 * symbol lookup table omits an entry.
 *
 * Cross-currency conversion pivots through a configured base currency using
 * exact integer-scaled decimal arithmetic before rounding to the target
 * currency's accepted fractional digits. Same-currency inputs bypass the rate
 * table so checkout stays usable when no foreign rates are configured, whereas
 * cross-currency pairs return null whenever either currency lacks a positive
 * finite rate relative to the base currency.
 */

// Shared default currency, common selector options, symbol mappings, and
// minor-unit tables govern precision and display across buyer and admin views.
export const DEFAULT_PAYMENT_CURRENCY = 'CNY'

export const PAYMENT_CURRENCY_OPTIONS = [
  'CNY',
  'USD',
  'EUR',
  'GBP',
  'HKD',
  'SGD',
  'JPY',
  'KRW',
  'CAD',
  'AUD',
  'NZD',
  'TWD',
  'MYR',
  'THB',
] as const

const PAYMENT_CURRENCY_SYMBOLS: Record<string, string> = {
  USD: '$',
  CNY: '¥',
  RMB: '¥',
  EUR: '€',
  GBP: '£',
  JPY: '¥',
  HKD: 'HK$',
  TWD: 'NT$',
  KRW: '₩',
  AUD: 'A$',
  CAD: 'C$',
  SGD: 'S$',
  NZD: 'NZ$',
  MOP: 'MOP$',
  MYR: 'RM',
  THB: '฿',
  PHP: '₱',
  INR: '₹',
}

const ZERO_DECIMAL_CURRENCIES = new Set([
  'BIF',
  'CLP',
  'DJF',
  'GNF',
  'ISK',
  'JPY',
  'KMF',
  'KRW',
  'MGA',
  'PYG',
  'RWF',
  'UGX',
  'VND',
  'VUV',
  'XAF',
  'XOF',
  'XPF',
])

const THREE_DECIMAL_CURRENCIES = new Set(['BHD', 'IQD', 'JOD', 'KWD', 'LYD', 'OMR', 'TND'])

/**
 * ExchangeRateSettings maps normalized three-letter ISO currency codes to how
 * many units of the payment base currency equal one unit of that currency.
 */
export type ExchangeRateSettings = Record<string, number>

/**
 * CurrencyConversionResult pairs the rounded target-currency amount with the
 * effective multiplier from source currency to target currency.
 */
export interface CurrencyConversionResult {
  converted: number // rounded target-currency amount
  effectiveRate: number // eight-decimal effective multiplier
}

/**
 * ParsedDecimal represents a finite decimal value as digits * 10^(-scale) for
 * exact rational multiplication and division without binary float drift.
 */
interface ParsedDecimal {
  digits: bigint // signed integer significand
  scale: number // decimal places after point
}

/**
 * isExplicitPaymentCurrency reports whether currency trims and uppercases to a
 * three-letter ASCII currency code. Empty or malformed labels return false so
 * callers can distinguish explicit codes from inherited defaults.
 */
export function isExplicitPaymentCurrency(currency?: string | null): boolean {
  const normalized = String(currency || '')
    .trim()
    .toUpperCase()
  return /^[A-Z]{3}$/.test(normalized)
}

/**
 * normalizePaymentCurrency trims and uppercases a supplied currency label. Empty or
 * malformed labels become CNY; any three-letter ASCII label remains available for Intl
 * formatting or textual display by callers.
 */
export function normalizePaymentCurrency(currency?: string | null): string {
  const normalized = String(currency || '')
    .trim()
    .toUpperCase()
  return /^[A-Z]{3}$/.test(normalized) ? normalized : DEFAULT_PAYMENT_CURRENCY
}

/**
 * currencySymbol returns the configured symbol for a normalized payment currency. A valid
 * code absent from the symbol table is displayed as its own label, while malformed input
 * uses the shared CNY default.
 */
export function currencySymbol(currency?: string | null): string {
  const normalized = normalizePaymentCurrency(currency)
  return PAYMENT_CURRENCY_SYMBOLS[normalized] || normalized
}

/**
 * paymentCurrencyFractionDigits returns the accepted decimal precision for a
 * payment currency, matching backend CurrencyMaxFractionDigits across zero-,
 * two-, and three-decimal ISO currency presets.
 */
export function paymentCurrencyFractionDigits(currency: string): number {
  const normalized = normalizePaymentCurrency(currency)
  if (ZERO_DECIMAL_CURRENCIES.has(normalized)) return 0
  if (THREE_DECIMAL_CURRENCIES.has(normalized)) return 3
  return 2
}

/**
 * formatPaymentAmount formats a finite amount using the normalized payment currency.
 * Nonfinite amounts display as zero, and invalid locale or currency formatter inputs produce
 * a currency-code prefix with fixed decimals.
 */
export function formatPaymentAmount(
  amount: number,
  currency?: string | null,
  locale?: string,
): string {
  const normalized = normalizePaymentCurrency(currency)
  const fractionDigits = paymentCurrencyFractionDigits(normalized)
  try {
    return new Intl.NumberFormat(locale || undefined, {
      style: 'currency',
      currency: normalized,
      currencyDisplay: 'narrowSymbol',
      minimumFractionDigits: fractionDigits,
      maximumFractionDigits: fractionDigits,
    }).format(Number.isFinite(amount) ? amount : 0)
  } catch {
    // Keep the currency code visible when Intl rejects a locale or currency, so the amount
    // remains identifiable.
    return `${normalized} ${(Number.isFinite(amount) ? amount : 0).toFixed(fractionDigits)}`
  }
}

/**
 * parseFiniteDecimal decomposes a finite JavaScript number into an exact signed
 * BigInt significand and non-negative decimal scale. Nonfinite inputs return
 * null so callers reject NaN and Infinity before arithmetic.
 */
function parseFiniteDecimal(value: number): ParsedDecimal | null {
  if (!Number.isFinite(value)) return null
  const text = value.toString().trim().toLowerCase()
  const negative = text.startsWith('-')
  const unsigned = negative || text.startsWith('+') ? text.slice(1) : text
  const [mantissaPart, expPart] = unsigned.split('e')
  const exponent = expPart ? Number.parseInt(expPart, 10) : 0
  const [wholePart, fracPart = ''] = mantissaPart.split('.')
  const rawDigits = `${wholePart}${fracPart}`.replace(/^0+(?=\d)/, '') || '0'
  const rawScale = fracPart.length - exponent
  if (rawScale >= 0) {
    const digits = BigInt(rawDigits)
    return { digits: negative ? -digits : digits, scale: rawScale }
  }
  // Positive scientific exponents append trailing zeros so scale stays non-negative for integer division.
  const shiftedDigits = BigInt(rawDigits) * 10n ** BigInt(-rawScale)
  return { digits: negative ? -shiftedDigits : shiftedDigits, scale: 0 }
}

/**
 * divideAndRoundDecimal computes (numerator * 10^(-numScale)) / (denominator *
 * 10^(-denScale)) and rounds half away from zero at targetDigits fractional
 * places, matching shopspring/decimal Round semantics on the backend.
 */
function divideAndRoundDecimal(
  numerator: bigint,
  numScale: number,
  denominator: bigint,
  denScale: number,
  targetDigits: number,
): number {
  if (numerator === 0n || denominator === 0n) return 0
  const negative = numerator < 0n !== denominator < 0n
  const absNumerator = numerator < 0n ? -numerator : numerator
  const absDenominator = denominator < 0n ? -denominator : denominator
  const shift = targetDigits + denScale - numScale
  // Align decimal exponents before integer division so rounding inspects the exact remainder once.
  const scaledNum = shift >= 0 ? absNumerator * 10n ** BigInt(shift) : absNumerator
  const scaledDen = shift < 0 ? absDenominator * 10n ** BigInt(-shift) : absDenominator
  let quotient = scaledNum / scaledDen
  const remainder = scaledNum % scaledDen
  // Round half away from zero so frontend previews match backend decimal.Round charges at midpoints.
  if (remainder * 2n >= scaledDen) {
    quotient += 1n
  }
  const signedQuotient = negative ? -quotient : quotient
  if (targetDigits <= 0) {
    return Number(signedQuotient)
  }
  return Number(signedQuotient) / 10 ** targetDigits
}

/**
 * roundPaymentAmount rounds a finite amount half away from zero at the target
 * currency's accepted fractional digits. Nonfinite inputs return zero so display
 * and fee helpers degrade safely without propagating NaN.
 */
export function roundPaymentAmount(amount: number, currency?: string | null): number {
  const parsed = parseFiniteDecimal(amount)
  if (!parsed) return 0
  return divideAndRoundDecimal(
    parsed.digits,
    parsed.scale,
    1n,
    0,
    paymentCurrencyFractionDigits(normalizePaymentCurrency(currency)),
  )
}

/**
 * paymentFeeBreakdown mirrors server rounding in integer currency units. A binary
 * rounding artifact on a fee must not cause a perpetual quote-change conflict.
 */
export function paymentFeeBreakdown(
  base: number,
  fixed: number,
  feeRate: number,
  currency: string,
) {
  const precision = paymentCurrencyFractionDigits(currency)
  const scale = 10 ** precision
  /** units rounds a decimal to the selected currency's accepted precision. */
  function units(value: number) {
    const parsed = parseFiniteDecimal(value)
    if (!parsed || parsed.digits <= 0n) return 0n
    const denominator = 10n ** BigInt(parsed.scale)
    return (parsed.digits * BigInt(scale) + denominator / 2n) / denominator
  }
  const amount = units(base)
  const fixedUnits = units(fixed)
  const percentage = parseFiniteDecimal(feeRate)
  let rateUnits = 0n
  if (percentage && percentage.digits > 0n) {
    const denominator = 100n * 10n ** BigInt(percentage.scale)
    rateUnits = (amount * percentage.digits + denominator - 1n) / denominator
  }
  return {
    feeRate,
    fixedFee: Number(fixedUnits) / scale,
    rateFee: Number(rateUnits) / scale,
    totalFee: Number(fixedUnits + rateUnits) / scale,
    payAmount: Number(amount + fixedUnits + rateUnits) / scale,
  }
}

/**
 * currencyUnitInBase resolves how many base-currency units equal one unit of a
 * normalized three-letter currency code. The base currency equals one, while
 * foreign currencies require a finite positive entry in rates.
 */
function currencyUnitInBase(
  currency: string,
  baseCurrency: string,
  rates?: ExchangeRateSettings | null,
): ParsedDecimal | null {
  if (currency === baseCurrency) {
    return { digits: 1n, scale: 0 }
  }
  if (!rates) return null
  let rawValue = rates[currency]
  if (rawValue === undefined) {
    for (const [key, value] of Object.entries(rates)) {
      if (key.trim().toUpperCase() === currency) {
        rawValue = value
        break
      }
    }
  }
  const numeric = Number(rawValue)
  if (!Number.isFinite(numeric) || numeric <= 0) return null
  return parseFiniteDecimal(numeric)
}

/**
 * normalizeExchangeRateSettings filters an exchange-rate map to uppercase
 * three-letter foreign currencies with finite positive values, omitting invalid
 * keys and redundant entries matching baseCurrency.
 */
export function normalizeExchangeRateSettings(
  rates?: ExchangeRateSettings | null,
  baseCurrency?: string | null,
): ExchangeRateSettings {
  if (!rates || typeof rates !== 'object') return {}
  const base = normalizePaymentCurrency(baseCurrency)
  const normalized: ExchangeRateSettings = {}
  for (const [rawKey, rawRate] of Object.entries(rates)) {
    if (!isExplicitPaymentCurrency(rawKey)) continue
    const code = normalizePaymentCurrency(rawKey)
    if (code === base) continue
    const numeric = Number(rawRate)
    if (!Number.isFinite(numeric) || numeric <= 0) continue
    normalized[code] = numeric
  }
  return normalized
}

/**
 * resolveEffectiveExchangeRates returns normalized payment exchange rates,
 * falling back to legacy subscription_usd_to_cny_rate only when no explicit
 * exchange_rates object was supplied and the base currency is CNY. Explicit
 * empty rate maps return an empty object without reviving legacy USD rates.
 */
export function resolveEffectiveExchangeRates(options: {
  baseCurrency?: string | null // configured base currency code
  exchangeRates?: ExchangeRateSettings | null // explicit exchange rate map
  subscriptionUsdToCnyRate?: number | null // legacy USD-to-CNY rate
}): ExchangeRateSettings {
  const base = normalizePaymentCurrency(options.baseCurrency)
  if (options.exchangeRates != null) {
    return normalizeExchangeRateSettings(options.exchangeRates, base)
  }
  const legacyRate = Number(options.subscriptionUsdToCnyRate)
  // Unmigrated replies without exchange_rates synthesize a USD entry when legacy CNY conversion is positive.
  if (base === DEFAULT_PAYMENT_CURRENCY && Number.isFinite(legacyRate) && legacyRate > 0) {
    return { USD: legacyRate }
  }
  return {}
}

/**
 * resolvePlanPricingCurrency resolves the pricing currency of a subscription
 * plan. Explicit three-letter plan currencies take precedence; blank labels
 * inherit baseCurrency unless legacy implicit-USD compatibility applies.
 */
export function resolvePlanPricingCurrency(
  planCurrency?: string | null,
  options?: {
    baseCurrency?: string | null // configured base currency code
    hasExplicitExchangeRates?: boolean // whether exchange_rates was provided
    subscriptionUsdToCnyRate?: number | null // legacy USD-to-CNY rate
  },
): string {
  if (isExplicitPaymentCurrency(planCurrency)) {
    return normalizePaymentCurrency(planCurrency)
  }
  const base = normalizePaymentCurrency(options?.baseCurrency)
  const legacyRate = Number(options?.subscriptionUsdToCnyRate)
  // Blank plans on unmigrated CNY sites with a positive legacy rate retain their historical USD price meaning.
  if (
    !options?.hasExplicitExchangeRates &&
    base === DEFAULT_PAYMENT_CURRENCY &&
    Number.isFinite(legacyRate) &&
    legacyRate > 0
  ) {
    return 'USD'
  }
  return base
}

/**
 * canConvertPaymentCurrency reports whether positive amounts in fromCurrency
 * can be converted into toCurrency through baseCurrency using rates. Identical
 * normalized currencies return true without requiring an entry in rates.
 */
export function canConvertPaymentCurrency(
  fromCurrency?: string | null,
  toCurrency?: string | null,
  baseCurrency?: string | null,
  rates?: ExchangeRateSettings | null,
): boolean {
  const from = normalizePaymentCurrency(fromCurrency)
  const to = normalizePaymentCurrency(toCurrency)
  if (from === to) return true
  const base = normalizePaymentCurrency(baseCurrency)
  return (
    currencyUnitInBase(from, base, rates) !== null && currencyUnitInBase(to, base, rates) !== null
  )
}

/**
 * convertPaymentCurrency converts a finite amount from fromCurrency into
 * toCurrency through baseCurrency and rounds to toCurrency's fractional digits.
 *
 * Same-currency inputs round directly with effectiveRate 1 without consulting
 * rates. Cross-currency conversions multiply by unitInBase(fromCurrency) before
 * dividing by unitInBase(toCurrency) in exact decimal arithmetic so reciprocal
 * rates never introduce intermediate float error. Missing or nonpositive rates
 * return null so checkout callers can disable ineligible methods and block
 * unconvertible submissions.
 */
export function convertPaymentCurrency(
  amount: number,
  fromCurrency?: string | null,
  toCurrency?: string | null,
  baseCurrency?: string | null,
  rates?: ExchangeRateSettings | null,
): CurrencyConversionResult | null {
  const parsedAmount = parseFiniteDecimal(amount)
  if (!parsedAmount) return null
  const from = normalizePaymentCurrency(fromCurrency)
  const to = normalizePaymentCurrency(toCurrency)
  const fractionDigits = paymentCurrencyFractionDigits(to)
  if (from === to) {
    return {
      converted: divideAndRoundDecimal(
        parsedAmount.digits,
        parsedAmount.scale,
        1n,
        0,
        fractionDigits,
      ),
      effectiveRate: 1,
    }
  }
  const base = normalizePaymentCurrency(baseCurrency)
  const fromUnit = currencyUnitInBase(from, base, rates)
  const toUnit = currencyUnitInBase(to, base, rates)
  if (!fromUnit || !toUnit) return null
  const converted = divideAndRoundDecimal(
    parsedAmount.digits * fromUnit.digits,
    parsedAmount.scale + fromUnit.scale,
    toUnit.digits,
    toUnit.scale,
    fractionDigits,
  )
  const effectiveRate = divideAndRoundDecimal(
    fromUnit.digits,
    fromUnit.scale,
    toUnit.digits,
    toUnit.scale,
    8,
  )
  return { converted, effectiveRate }
}

/**
 * formatRateNumber formats a positive exchange-rate figure with up to eight
 * fractional places while trimming trailing zeros after the decimal point.
 * Nonpositive or nonfinite figures format as literal zero text.
 */
function formatRateNumber(rate: number): string {
  if (!Number.isFinite(rate) || rate <= 0) return '0'
  // Match backend eight-decimal FX storage precision so low-unit currencies stay legible.
  return rate.toFixed(8).replace(/\.?0+$/, '')
}

/**
 * formatExchangeRateRelation formats the active conversion relation between
 * fromCurrency and toCurrency for checkout summaries. Pairs involving
 * baseCurrency display as "1 FOREIGN = X BASE" to match configured rate tables,
 * while foreign-to-foreign pairs display their derived cross rate.
 */
export function formatExchangeRateRelation(
  fromCurrency?: string | null,
  toCurrency?: string | null,
  baseCurrency?: string | null,
  rates?: ExchangeRateSettings | null,
): string {
  const from = normalizePaymentCurrency(fromCurrency)
  const to = normalizePaymentCurrency(toCurrency)
  const base = normalizePaymentCurrency(baseCurrency)
  if (from === to) return `1 ${from} = 1 ${to}`
  const normalizedRates = normalizeExchangeRateSettings(rates, base)
  if (from === base && normalizedRates[to]) {
    return `1 ${to} = ${formatRateNumber(normalizedRates[to])} ${base}`
  }
  if (to === base && normalizedRates[from]) {
    return `1 ${from} = ${formatRateNumber(normalizedRates[from])} ${base}`
  }
  const conversion = convertPaymentCurrency(1, from, to, base, normalizedRates)
  if (!conversion || conversion.effectiveRate <= 0) return ''
  return `1 ${from} = ${formatRateNumber(conversion.effectiveRate)} ${to}`
}
