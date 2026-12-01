import { describe, expect, it } from 'vitest'
import { useBalanceDisplay } from '../useBalanceDisplay'

// useBalanceDisplay.spec.ts checks how balance symbols attach to formatted amounts.
// Each case passes the symbol as an override, so no Pinia store or injected startup
// configuration is involved, and compares the exact strings that templates render.

// WJ is the invisible U+2060 word joiner the formatter places between line-breakable
// symbol characters and the amount.
const WJ = '\u2060'

describe('useBalanceDisplay symbol attachment', () => {
  // An ASCII or currency-sign symbol already stays attached to digits in browsers. The
  // test protects the plain output, so default "$" deployments see no hidden characters.
  it('keeps ASCII and currency-sign symbols as plain text', () => {
    expect(useBalanceDisplay({ unitSymbol: '$' }).formatBalanceAmount(79.96)).toBe('$79.96')
    expect(useBalanceDisplay({ unitSymbol: '¥' }).formatBalanceAmount(79.96)).toBe('¥79.96')
    expect(useBalanceDisplay({ unitSymbol: 'pts' }).formatBalanceAmount(1)).toBe('pts1.00')
  })

  // An emoji symbol allows a line break before the digits, which split the dashboard
  // distribution table onto two lines. The test protects the joiner before the amount.
  it('joins an emoji symbol to the amount', () => {
    const { formatBalanceAmount, prefixBalanceSymbol } = useBalanceDisplay({ unitSymbol: '🍥' })

    expect(formatBalanceAmount(719.66)).toBe(`🍥${WJ}719.66`)
    expect(formatBalanceAmount(null)).toBe(`🍥${WJ}0.00`)
    expect(prefixBalanceSymbol('1.25K')).toBe(`🍥${WJ}1.25K`)
  })

  // A multi-character CJK symbol also breaks between its own characters. The test
  // protects joiners between graphemes while keeping a ZWJ emoji sequence intact.
  it('joins every grapheme of a multi-character symbol', () => {
    expect(useBalanceDisplay({ unitSymbol: '积分' }).formatBalanceAmount(12.5)).toBe(
      `积${WJ}分${WJ}12.50`,
    )
    expect(useBalanceDisplay({ unitSymbol: '👨‍👩‍👧' }).formatBalanceAmount(1)).toBe(`👨‍👩‍👧${WJ}1.00`)
  })

  // History lists show signed adjustments such as "-🍥12.50", and "-" also allows a
  // break before an emoji. The test protects sign placement and its joiner.
  it('places an always-displayed sign before the symbol', () => {
    const emoji = useBalanceDisplay({ unitSymbol: '🍥' })
    const usd = useBalanceDisplay({ unitSymbol: '$' })

    expect(emoji.formatBalanceAmount(-12.5, { signDisplay: 'always' })).toBe(`-${WJ}🍥${WJ}12.50`)
    expect(emoji.formatBalanceAmount(0, { signDisplay: 'always' })).toBe(`+${WJ}🍥${WJ}0.00`)
    expect(usd.formatBalanceAmount(-12.5, { signDisplay: 'always' })).toBe('-$12.50')
    expect(usd.formatBalanceAmount(3, { signDisplay: 'always', withSymbol: false })).toBe('+3.00')
  })
})
