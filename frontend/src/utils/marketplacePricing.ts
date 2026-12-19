import { customRef, type Ref } from 'vue'
import type { MarketplaceModelPricing } from '@/api/marketplace.types'

/**
 * marketplacePricing.ts classifies public quotes, lists available video and request
 * units, and caches locale-aware decimal formatters for repeated marketplace price
 * rendering. Explicit zero amounts remain visible as free prices, while absent or
 * invalid amounts cannot make a media or unit quote priced. Named video resolutions
 * remain separate from the optional default price so consumers can identify each row's
 * applicability.
 *
 * Classification combines price status, pricing mode, and valid media or request
 * amounts. Video entries filter blank labels and invalid amounts before numeric label
 * sorting, then append a valid default with a distinct row key so a resolution literally
 * named default stays addressable. Request entries preserve server card order across
 * labeled tiers and canonical operation units. Decimal formatters and the resolved
 * default number locale stay cached across repeated lookups, while browser
 * languagechange events and test constructor swaps clear cached formatters and notify
 * reactive subscribers together.
 */

/**
 * ImagePriceEntry represents one available per-image public resolution quote row.
 */
export interface ImagePriceEntry {
  key: '1k' | '2k' | '4k' | '8k' // stable resolution tier identifier
  label: '1K' | '2K' | '4K' | '8K' // visible resolution label
  price: number // quoted amount per image
}

/**
 * VideoPriceEntry represents one available per-second public video quote row.
 */
export interface VideoPriceEntry {
  key: string // stable price row identifier
  resolution: string | null // null denotes default price
  price: number // quoted amount per second
}

/**
 * RequestPriceEntry represents one available per-request or standalone-tool unit row.
 */
export interface RequestPriceEntry {
  key: string // stable price row identifier
  label: string | null // configured tier label, or null for unlabeled/tool rows
  unit: string | null // canonical unit code ('request', '1k_calls', '1k_pages', '10k_chars', 'hour')
  price: number // quoted amount per unit
}

/**
 * imagePricingEntries lists valid per-image resolution quotes in canonical 1K–8K order.
 * Explicit zero prices remain visible as free tiers, while missing, negative, or
 * nonfinite amounts are omitted from the returned list.
 */
export function imagePricingEntries(pricing: MarketplaceModelPricing): ImagePriceEntry[] {
  const candidates: Array<{
    key: ImagePriceEntry['key'] // resolution tier key
    label: ImagePriceEntry['label'] // resolution display label
    price: number | undefined // optional price per image
  }> = [
    { key: '1k', label: '1K', price: pricing.image_price_1k },
    { key: '2k', label: '2K', price: pricing.image_price_2k },
    { key: '4k', label: '4K', price: pricing.image_price_4k },
    { key: '8k', label: '8K', price: pricing.image_price_8k },
  ]
  return candidates.flatMap((item) =>
    isUnitPrice(item.price) ? [{ key: item.key, label: item.label, price: item.price }] : [],
  )
}

/**
 * hasImagePricing reports an available finite nonnegative image unit price.
 */
function hasImagePricing(pricing: MarketplaceModelPricing): boolean {
  return imagePricingEntries(pricing).length > 0
}

/**
 * isUnitPrice recognizes finite nonnegative quotes, including explicitly free units.
 */
function isUnitPrice(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0
}

/**
 * requestPricingEntries lists valid per-request and standalone-tool unit quotes in
 * server card order. Explicit zero prices remain visible as free units, while missing,
 * negative, or nonfinite amounts are omitted from the returned list.
 */
export function requestPricingEntries(pricing: MarketplaceModelPricing): RequestPriceEntry[] {
  return (pricing.request_units ?? []).flatMap((item, index) => {
    if (!item || !isUnitPrice(item.usd_per_unit)) {
      return []
    }
    const label = item.label?.trim() || null
    const unit = item.unit?.trim() || null
    return [
      {
        key: `request:${index}:${label ?? ''}:${unit ?? 'unit'}`,
        label,
        unit,
        price: item.usd_per_unit,
      },
    ]
  })
}

/**
 * requestUnitRowLabel selects the localized row label for a request-unit quote. A
 * non-empty custom tier label takes precedence, while unlabeled entries resolve their
 * canonical DeepSeek operation unit or the default per-request label.
 */
export function requestUnitRowLabel(
  entry: Pick<RequestPriceEntry, 'label' | 'unit'>,
  translate: (key: string) => string,
): string {
  if (entry.label) {
    return entry.label
  }
  switch (entry.unit) {
    case '1k_calls':
      return translate('marketplace.unitCalls')
    case '1k_pages':
      return translate('marketplace.unitPages')
    case '10k_chars':
      return translate('marketplace.unitChars')
    case 'hour':
      return translate('marketplace.unitDuration')
    default:
      return translate('marketplace.defaultRequestPrice')
  }
}

/**
 * requestUnitSuffix selects the localized unit suffix for a request-unit quote.
 * Canonical operation codes map to their scale-specific suffixes, while custom tier
 * labels use per-unit wording and unlabeled fallbacks use per-request wording.
 */
export function requestUnitSuffix(
  entry: Pick<RequestPriceEntry, 'label' | 'unit'>,
  translate: (key: string) => string,
): string {
  switch (entry.unit) {
    case '1k_calls':
      return translate('marketplace.per1kCalls')
    case '1k_pages':
      return translate('marketplace.per1kPages')
    case '10k_chars':
      return translate('marketplace.per10kChars')
    case 'hour':
      return translate('marketplace.perHour')
    case 'request':
      return translate('marketplace.perRequest')
    default:
      return entry.label ? translate('marketplace.perUnit') : translate('marketplace.perRequest')
  }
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
 * Per-request, image, and video modes additionally require at least one finite
 * nonnegative unit price. This distinguishes zero-cost quotes from missing or invalid
 * amounts: a free unit is priced, while a mode with no usable quote remains unpriced.
 */
export function pricingKind(
  pricing: MarketplaceModelPricing,
): 'token' | 'per_request' | 'image' | 'video' | 'unpriced' {
  if (pricing.price_status !== 'priced') return 'unpriced'
  if (pricing.pricing_mode === 'per_request' && requestPricingEntries(pricing).length > 0) {
    return 'per_request'
  }
  if (pricing.pricing_mode === 'video' && videoPricingEntries(pricing).length > 0) return 'video'
  if (pricing.pricing_mode === 'image' && hasImagePricing(pricing)) return 'image'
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
