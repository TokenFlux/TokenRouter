import { describe, expect, it } from 'vitest'

import { formatReasoningEffort, reasoningEffortValuesEqual } from '@/utils/format'

/**
 * formatReasoningEffort.spec.ts tests reasoning effort label formatting and
 * normalized effort equality across case and separator aliases.
 */

describe('reasoning effort formatting', () => {
  // Unknown non-empty effort values retain their provider spelling with an uppercased
  // leading letter so Persistent displays consistently across usage tables.
  it('displays Persistent with a capitalized label', () => {
    expect(formatReasoningEffort('persistent')).toBe('Persistent')
  })

  /**
   * Two reasoning settings differ in case and separator spelling. Their normalized
   * values compare equal, protecting compatibility between x-high and X_HIGH usage
   * fields.
   */
  it('treats compatible separators as the same value', () => {
    expect(reasoningEffortValuesEqual('x-high', 'X_HIGH')).toBe(true)
  })
})
