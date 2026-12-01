import { customRef, type Ref } from 'vue'
import type { MarketplaceModelPricing } from '@/api/marketplace.types'

/**
 * marketplacePricing.ts classifies public quotes, lists available video units, and
 * caches locale-aware decimal formatters for repeated marketplace price rendering.
 * Explicit zero amounts remain visible as free prices, while absent or invalid amounts
 * cannot make a media quote priced. Named video resolutions remain separate from the
 * optional default price so consumers can identify each row's applicability.
 *
 * Classification combines price status, pricing mode, and valid media amounts. Video
 * entries filter blank labels and invalid amounts before numeric label sorting, then
 * append a valid default with a distinct row key so a resolution literally named
 * default stays addressable. Decimal formatters and the resolved default number locale
 * stay cached across repeated lookups, while browser languagechange events and test
 * constructor swaps clear cached formatters and notify reactive subscribers together.
 */

/**
 * VideoPriceEntry represents one available per-second public video quote row.
 */
export interface VideoPriceEntry {
  key: string // stable price row identifier
  resolution: string | null // null denotes default price
  price: number // quoted amount per second
}

/**
 * hasImagePricing reports an available finite nonnegative image unit price.
 */
function hasImagePricing(pricing: MarketplaceModelPricing): boolean {
  return [pricing.image_price_1k, pricing.image_price_2k, pricing.image_price_4k].some(isUnitPrice)
}

/**
 * isUnitPrice recognizes finite nonnegative quotes, including explicitly free units.
 */
function isUnitPrice(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0
}

/**
 * requestPricingEntries lists per-request units with a valid amount in card order. A
 * unit without a label bills by request context. Negative, missing, and nonfinite
 * amounts are omitted so a quote without a usable unit stays unpriced.
 */
export function requestPricingEntries(
  pricing: MarketplaceModelPricing,
): { key: string; label?: string; price: number }[] {
  return (pricing.request_units ?? []).flatMap((unit, index) =>
    isUnitPrice(unit.usd_per_unit)
      ? [{ key: unit.label ?? `context-${index}`, label: unit.label, price: unit.usd_per_unit }]
      : [],
  )
}

/**
 * videoPricingEntries lists valid named resolutions followed by the optional default
 * quote. It retains zero prices, rejects blank resolution labels, and sorts surviving
 * labels with numeric locale comparison.
 *
 * Each resolution receives a prefixed row key while the default uses its own distinct
 * key, so a resolution named default remains independently addressable. The row retains
 * the quoted amount and original resolution spelling. Missing tables supply no named
 * rows, and a valid default can appear by itself.
 */
export function videoPricingEntries(pricing: MarketplaceModelPricing): VideoPriceEntry[] {
  const entries: VideoPriceEntry[] = Object.entries(pricing.video_prices ?? {})
    .filter(([resolution, price]) => resolution.trim() !== '' && isUnitPrice(price))
    .sort(([left], [right]) => left.localeCompare(right, undefined, { numeric: true }))
    .map(([resolution, price]) => ({ key: `video:resolution:${resolution}`, resolution, price }))
  if (isUnitPrice(pricing.video_price_per_second)) {
    entries.push({
      key: 'video:default-price',
      resolution: null,
      price: pricing.video_price_per_second,
    })
  }
  return entries
}

/**
 * pricingKind selects a display unit from quote status, mode, and available amounts. An
 * unavailable status returns unpriced even when amount fields remain populated, and
 * token mode is accepted directly after the status check.
 *
 * Image and video modes additionally require at least one finite nonnegative unit
 * price. This distinguishes zero-cost quotes from missing or invalid amounts: a free
 * media unit is priced, while a media mode with no usable quote remains unpriced.
 * Per-request mode requires at least one finite nonnegative unit amount for the same
 * reason. Unknown modes also remain unpriced.
 */
export function pricingKind(
  pricing: MarketplaceModelPricing,
): 'token' | 'image' | 'video' | 'per_request' | 'unpriced' {
  if (pricing.price_status !== 'priced') return 'unpriced'
  if (pricing.pricing_mode === 'video' && videoPricingEntries(pricing).length > 0) return 'video'
  if (pricing.pricing_mode === 'image' && hasImagePricing(pricing)) return 'image'
  if (pricing.pricing_mode === 'per_request' && requestPricingEntries(pricing).length > 0) {
    return 'per_request'
  }
  if (pricing.pricing_mode === 'token') return 'token'
  return 'unpriced'
}

// Formatter cache state bounds stored Intl.NumberFormat instances, tracks constructor
// identity and the active runtime default locale, and wires browser languagechange
// notifications into reactive subscribers without per-call formatter construction.
const MAX_CACHED_NUMBER_FORMATTERS = 32
const numberFormatCache = new Map<string, Intl.NumberFormat>()
let cachedNumberFormatCtor: typeof Intl.NumberFormat | null = null
let cachedDefaultNumberLocale: string | null = null
let languageChangeListenerAttached = false
let trackDefaultLocale: (() => void) | null = null
let triggerDefaultLocale: (() => void) | null = null

/**
 * handleBrowserLanguageChange clears cached decimal formatters and drops the cached
 * default locale when system language preferences change. Clearing the entire map
 * also invalidates empty or unsupported locale lists that fell back to default locale.
 */
function handleBrowserLanguageChange(): void {
  numberFormatCache.clear()
  cachedNumberFormatCtor = Intl.NumberFormat
  cachedDefaultNumberLocale = null
  triggerDefaultLocale?.()
}

/**
 * ensureLanguageChangeListener attaches one window languagechange listener in browser
 * and DOM environments so cached formatters and reactive consumers refresh together.
 * Non-DOM contexts skip registration without throwing, and repeated calls remain a no-op.
 */
function ensureLanguageChangeListener(): void {
  if (languageChangeListenerAttached || typeof window === 'undefined') {
    return
  }
  languageChangeListenerAttached = true
  window.addEventListener('languagechange', handleBrowserLanguageChange)
}

/**
 * syncNumberFormatConstructor clears cached formatters and invalidates the cached
 * default locale whenever tests or shims replace Intl.NumberFormat. Existing reactive
 * subscribers are notified when a previously observed constructor changes.
 */
function syncNumberFormatConstructor(): void {
  if (cachedNumberFormatCtor === Intl.NumberFormat) {
    return
  }
  const hadPriorConstructor = cachedNumberFormatCtor !== null
  // Clear cached formatters when tests or runtime shims replace Intl.NumberFormat so subsequent calls invoke the active constructor.
  numberFormatCache.clear()
  cachedNumberFormatCtor = Intl.NumberFormat
  cachedDefaultNumberLocale = null
  if (hadPriorConstructor) {
    triggerDefaultLocale?.()
  }
}

/**
 * readCachedDefaultNumberLocale resolves the runtime default number locale once per
 * constructor or languagechange epoch. Subsequent reads reuse the cached locale tag
 * until browser language preferences or the Intl.NumberFormat constructor change.
 */
function readCachedDefaultNumberLocale(): string {
  ensureLanguageChangeListener()
  syncNumberFormatConstructor()
  if (cachedDefaultNumberLocale === null) {
    cachedDefaultNumberLocale = new Intl.NumberFormat().resolvedOptions().locale
  }
  return cachedDefaultNumberLocale
}

/**
 * defaultNumberLocale exposes the cached runtime default number locale as a shared
 * reactive ref. Computed summaries and detail panels reading this ref recompute
 * together on browser languagechange events and Intl.NumberFormat constructor swaps.
 */
export const defaultNumberLocale: Readonly<Ref<string>> = customRef<string>((track, trigger) => {
  trackDefaultLocale = track
  triggerDefaultLocale = trigger
  return {
    get() {
      track()
      return readCachedDefaultNumberLocale()
    },
    set() {
      // Callers consume defaultNumberLocale as readonly state; invalidation runs through
      // languagechange events and constructor synchronization.
    },
  }
})

/**
 * resolveDefaultNumberLocale returns the cached runtime default Intl.NumberFormat
 * locale. Reactive callers reading through this helper subscribe to default-locale
 * invalidation without constructing a fresh formatter on repeated lookups.
 */
export function resolveDefaultNumberLocale(): string {
  return defaultNumberLocale.value
}

/**
 * numberFormatLocaleKey builds a collision-free cache prefix for explicit or default
 * locale inputs. Undefined locales share the single active default slot cleared on
 * languagechange, while locale lists are JSON-encoded to preserve array boundaries.
 */
function numberFormatLocaleKey(locales: string | string[] | undefined): string {
  if (locales === undefined) {
    return 'default'
  }
  if (typeof locales === 'string') {
    return `locale:${locales}`
  }
  return `locales:${JSON.stringify(locales)}`
}

/**
 * getCachedNumberFormat returns a shared decimal Intl.NumberFormat for the requested
 * locale selection and fraction-digit bounds. Accepting explicit minimum and maximum
 * fraction digits instead of an arbitrary options bag prevents currency, unit, or sign
 * settings from colliding with plain decimal formatters in the cache.
 *
 * Reactive callers subscribe to browser languagechange and constructor-swap invalidation
 * across undefined, string, and array locale inputs so unsupported locale tags that fall
 * back to the runtime default locale recompute alongside explicit default lookups. Cache
 * overflow evicts the oldest entry.
 */
export function getCachedNumberFormat(
  locales: string | string[] | undefined,
  minimumFractionDigits: number,
  maximumFractionDigits: number,
): Intl.NumberFormat {
  ensureLanguageChangeListener()
  trackDefaultLocale?.()
  syncNumberFormatConstructor()
  const key = `${numberFormatLocaleKey(locales)}:${minimumFractionDigits}:${maximumFractionDigits}`
  const existing = numberFormatCache.get(key)
  if (existing) {
    return existing
  }
  const created = new Intl.NumberFormat(locales, {
    minimumFractionDigits,
    maximumFractionDigits,
  })
  if (locales === undefined && cachedDefaultNumberLocale === null) {
    // Seed the cached default locale from the newly constructed formatter so subsequent locale reads avoid a separate zero-argument probe.
    cachedDefaultNumberLocale = created.resolvedOptions().locale
  }
  if (numberFormatCache.size >= MAX_CACHED_NUMBER_FORMATTERS) {
    // Evict the earliest cached formatter before inserting a new entry so repeated locale switches keep cache memory bounded.
    const oldestKey = numberFormatCache.keys().next().value
    if (oldestKey !== undefined) {
      numberFormatCache.delete(oldestKey)
    }
  }
  numberFormatCache.set(key, created)
  return created
}

/**
 * formatPriceNumber formats a quote in the browser's numeric locale using cached
 * Intl.NumberFormat instances. Absolute values at least one use two decimals; smaller
 * amounts retain four to six decimal places according to their magnitude.
 */
export function formatPriceNumber(value: number): string {
  const abs = Math.abs(value)

  /**
   * Small unit amounts need extra precision to remain distinguishable.
   */
  const maximumFractionDigits = abs >= 1 ? 2 : abs >= 0.01 ? 4 : 6
  const minimumFractionDigits = abs >= 1 ? 2 : 4
  return getCachedNumberFormat(undefined, minimumFractionDigits, maximumFractionDigits).format(
    value,
  )
}
