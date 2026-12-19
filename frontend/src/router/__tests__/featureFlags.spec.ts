import { describe, expect, it } from 'vitest'
import { resolveFeatureEnabled } from '@/router/featureFlags'

// featureFlags.spec.ts checks fail-open and fail-close feature resolution when
// settings are unloaded, explicitly boolean, null, or omitted.

describe('resolveFeatureEnabled', () => {
  // Returns defaultWhenUnloaded whenever settings have not finished loading,
  // regardless of any residual cached value.
  it('returns defaultWhenUnloaded before settings load', () => {
    expect(resolveFeatureEnabled(false, { loaded: false, defaultWhenUnloaded: true })).toBe(true)
    expect(resolveFeatureEnabled(true, { loaded: false, defaultWhenUnloaded: false })).toBe(false)
  })

  // Honors explicit booleans once loaded and applies defaultWhenOmitted or
  // defaultWhenUnloaded for omitted or null flags.
  it('honors explicit booleans and omission defaults after loading', () => {
    expect(resolveFeatureEnabled(true, { loaded: true, defaultWhenUnloaded: false })).toBe(true)
    expect(resolveFeatureEnabled(false, { loaded: true, defaultWhenUnloaded: true })).toBe(false)
    expect(resolveFeatureEnabled(undefined, { loaded: true, defaultWhenUnloaded: true })).toBe(true)
    expect(resolveFeatureEnabled(null, { loaded: true, defaultWhenUnloaded: false })).toBe(false)
    expect(
      resolveFeatureEnabled(undefined, {
        loaded: true,
        defaultWhenUnloaded: true,
        defaultWhenOmitted: false,
      }),
    ).toBe(false)
  })
})
