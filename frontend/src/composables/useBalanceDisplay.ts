import { computed, unref, type ComputedRef, type Ref } from 'vue'
import { getActivePinia } from 'pinia'
import { getLocale } from '@/i18n'
import { useAppStore } from '@/stores/app'

// useBalanceDisplay.ts resolves balance labels and formats amounts using the active
// locale. Overrides take precedence over public settings and injected startup
// configuration, with blank resolved labels replaced by USD defaults. Formatting also
// supports a fixed USD symbol for displays that must identify that unit.
//
// Operators can configure emoji or CJK balance symbols, such as a single emoji or a
// two-character Chinese word for points. Browsers may break a line between those
// characters and the following digits, so a narrow table cell would show the symbol
// and the number on separate lines. Every symbol prefix produced here therefore goes
// through prefixUnitSymbol, which joins such symbols to the amount with invisible word
// joiners. ASCII and currency-sign symbols already stay attached and keep their plain
// text.

// MaybeRef accepts a plain value or a Vue reactive value.
type MaybeRef<T> = T | Ref<T> | ComputedRef<T>

// BalanceDisplayOverrides supplies optional reactive replacements for configured balance
// presentation.
interface BalanceDisplayOverrides {
  // unitName, unitSymbol, and iconSvg accept reactive overrides. Nullish overrides defer
  // to settings and startup configuration; empty strings remain selected values before
  // trimming and display defaults apply.
  unitName?: MaybeRef<string | null | undefined> // balance unit name override
  unitSymbol?: MaybeRef<string | null | undefined> // balance unit symbol override
  iconSvg?: MaybeRef<string | null | undefined> // balance icon SVG override
}

// BalanceFormatOptions controls precision, grouping, symbols, and missing amount text.
interface BalanceFormatOptions {
  // fractionDigits sets both minimum and maximum fractional precision; omission uses
  // amount magnitude to choose the default.
  fractionDigits?: number // fixed fractional digit count
  // withSymbol omits the prefix only when false, including when displaying the default
  // missing-value placeholder.
  withSymbol?: boolean // currency symbol inclusion switch
  // fallback replaces absent or nonfinite amounts verbatim; the formatter adds no currency
  // symbol to that supplied text.
  fallback?: string // missing amount display text
  // useGrouping controls locale-specific grouping in Intl.NumberFormat and defaults to
  // true when no value is supplied.
  useGrouping?: boolean // numeric digit grouping switch
  // signDisplay 'always' writes "+" or "-" before the symbol, as in "-$1.00", and formats
  // the magnitude; the default 'auto' leaves the locale minus sign after the symbol.
  signDisplay?: 'auto' | 'always'
}

// USD_UNIT_NAME and USD_UNIT_SYMBOL provide the default labels and fixed currency
// formatting symbols.
const USD_UNIT_NAME = 'USD'
const USD_UNIT_SYMBOL = '$'

// WORD_JOINER and LINE_BREAK_SAFE_SYMBOL decide how prefixUnitSymbol attaches a symbol.
// U+2060 is invisible and forbids line breaks on both sides. Symbols made only of
// printable ASCII and currency signs never break before digits, so they skip the
// joiner and keep copied text and string comparisons unchanged.
const WORD_JOINER = '\u2060'
const LINE_BREAK_SAFE_SYMBOL = /^[\x21-\x7E\p{Sc}]*$/u

// graphemeSegmenter splits a symbol into user-perceived characters so joiners never land
// inside emoji sequences; it is null on engines without Intl.Segmenter.
const graphemeSegmenter =
  typeof Intl.Segmenter === 'function'
    ? new Intl.Segmenter(undefined, { granularity: 'grapheme' })
    : null

// prefixUnitSymbol places a unit symbol before preformatted amount text and keeps the
// pair on one line. Symbols outside LINE_BREAK_SAFE_SYMBOL get a word joiner between
// each grapheme and before the amount, because emoji and CJK characters allow breaks
// both between themselves and before digits. Without Intl.Segmenter only the joiner
// before the amount is added, which still covers single-character symbols.
function prefixUnitSymbol(unitSymbol: string, amountText: string): string {
  if (LINE_BREAK_SAFE_SYMBOL.test(unitSymbol)) {
    return `${unitSymbol}${amountText}`
  }
  const symbolParts = graphemeSegmenter
    ? Array.from(graphemeSegmenter.segment(unitSymbol), (part) => part.segment)
    : [unitSymbol]
  return [...symbolParts, amountText].join(WORD_JOINER)
}

// normalizeDisplayText trims a display label and replaces an empty result with the
// supplied default. Null and undefined values follow the same replacement path as
// whitespace.
function normalizeDisplayText(value: string | null | undefined, fallback: string): string {
  const normalized = value?.trim() ?? ''
  return normalized || fallback
}

// useBalanceDisplay exposes reactive currency labels and locale-aware amount formatters.
// Create it after Pinia activation to read store settings; otherwise its configuration
// comes from the captured startup object and supplied overrides.
export function useBalanceDisplay(overrides: BalanceDisplayOverrides = {}) {
  const appStore = getActivePinia() ? useAppStore() : null
  const injectedConfig = typeof window !== 'undefined' ? window.__APP_CONFIG__ : undefined

  // balanceUnitName, balanceUnitSymbol, and balanceIconSvg react to supplied overrides and
  // store settings; startup configuration is captured when the composable is created.
  const balanceUnitName = computed(() =>
    normalizeDisplayText(
      unref(overrides.unitName) ??
        appStore?.cachedPublicSettings?.balance_unit_name ??
        injectedConfig?.balance_unit_name,
      USD_UNIT_NAME,
    ),
  )

  const balanceUnitSymbol = computed(() =>
    normalizeDisplayText(
      unref(overrides.unitSymbol) ??
        appStore?.cachedPublicSettings?.balance_unit_symbol ??
        injectedConfig?.balance_unit_symbol,
      USD_UNIT_SYMBOL,
    ),
  )

  const balanceIconSvg = computed(() => {
    const svg =
      unref(overrides.iconSvg) ??
      appStore?.cachedPublicSettings?.balance_icon_svg ??
      injectedConfig?.balance_icon_svg ??
      ''
    return svg.trim()
  })

  const hasCustomBalanceIcon = computed(() => balanceIconSvg.value.length > 0)

  // formatAmount formats finite amounts with the selected unit symbol and locale. Missing
  // or nonfinite amounts use caller replacement text or a two-decimal zero; small nonzero
  // amounts default to six fractional digits. Symbol prefixes go through
  // prefixUnitSymbol, so the result never wraps between the symbol and the number.
  function formatAmount(
    value: number | null | undefined,
    unitSymbol: string,
    options: BalanceFormatOptions = {},
  ): string {
    const includeSymbol = options.withSymbol !== false
    if (value == null) {
      return options.fallback ?? (includeSymbol ? prefixUnitSymbol(unitSymbol, '0.00') : '0.00')
    }

    const amount = Number(value)
    // Invalid numeric inputs use the same display placeholder as absent amounts so amount
    // labels remain renderable for unavailable data.
    if (!Number.isFinite(amount)) {
      return options.fallback ?? (includeSymbol ? prefixUnitSymbol(unitSymbol, '0.00') : '0.00')
    }

    // Amounts below one cent retain additional visible precision.
    const fractionDigits =
      options.fractionDigits ?? (Math.abs(amount) > 0 && Math.abs(amount) < 0.01 ? 6 : 2)
    const alwaysSigned = options.signDisplay === 'always'
    const formatted = new Intl.NumberFormat(getLocale(), {
      minimumFractionDigits: fractionDigits,
      maximumFractionDigits: fractionDigits,
      useGrouping: options.useGrouping ?? true,
    }).format(alwaysSigned ? Math.abs(amount) : amount)
    const sign = alwaysSigned ? (amount < 0 ? '-' : '+') : ''

    if (!includeSymbol) {
      return `${sign}${formatted}`
    }
    // The sign joins the symbol before attachment because "-" also permits a line break
    // before emoji and CJK symbols.
    return prefixUnitSymbol(`${sign}${unitSymbol}`, formatted)
  }

  // prefixBalanceSymbol attaches the resolved balance symbol to amount text that a
  // caller formatted itself, such as compact "1.25K" chart values. Use it instead of
  // concatenating balanceUnitSymbol so the symbol cannot wrap away from the number.
  function prefixBalanceSymbol(amountText: string): string {
    return prefixUnitSymbol(balanceUnitSymbol.value, amountText)
  }

  // formatBalanceAmount formats an amount using the currently resolved balance symbol.
  // Precision, missing-value text, grouping, and symbol omission are delegated to
  // formatAmount with the supplied options.
  function formatBalanceAmount(
    value: number | null | undefined,
    options: BalanceFormatOptions = {},
  ): string {
    return formatAmount(value, balanceUnitSymbol.value, options)
  }

  // formatUsdAmount formats an amount using the fixed dollar currency symbol. It accepts
  // the same precision and missing-value options as balance formatting, independent of
  // configured balance labels.
  function formatUsdAmount(
    value: number | null | undefined,
    options: BalanceFormatOptions = {},
  ): string {
    return formatAmount(value, USD_UNIT_SYMBOL, options)
  }

  return {
    balanceUnitName,
    balanceUnitSymbol,
    usdUnitName: USD_UNIT_NAME,
    usdUnitSymbol: USD_UNIT_SYMBOL,
    balanceIconSvg,
    hasCustomBalanceIcon,
    formatBalanceAmount,
    formatUsdAmount,
    prefixBalanceSymbol,
  }
}
