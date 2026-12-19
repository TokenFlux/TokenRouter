import { describe, expect, it } from 'vitest'

import { numericRequestTypeKind, requestTypeLabelKey } from '@/utils/errorBadges'
import {
  fromNumericRequestType,
  isUsageRequestType,
  requestTypeToLegacyStream,
  resolveNumericRequestType,
  resolveUsageRequestType,
} from '@/utils/usageRequestType'

/**
 * usageRequestType.spec.ts tests the live request category across string and
 * numeric usage helpers. The cases retain live despite a false legacy stream
 * flag and leave its reverse mapping to the legacy boolean unspecified.
 */

describe('usage request type utils', () => {
  /**
   * Live is supplied through current string and numeric request-type forms. Recognition
   * and label helpers retain the live category even when a legacy stream flag is false.
   */
  it('识别并展示 Live 请求类型', () => {
    expect(isUsageRequestType('live')).toBe(true)
    expect(resolveUsageRequestType({ request_type: 'live', stream: false })).toBe('live')
    expect(numericRequestTypeKind(5, false)).toBe('live')
    expect(requestTypeLabelKey('live')).toBe('usage.live')
  })

  /**
   * A live request category is converted into the legacy stream-filter dimension. The
   * result is null, leaving that boolean unspecified for a category with separate
   * display meaning.
   */
  it('不把 Live 回填为旧版流式维度', () => {
    expect(requestTypeToLegacyStream('live')).toBeNull()
  })

  /**
   * All backend numeric request_type values (0..5) map through the single helper,
   * including cyber (4) and read-only historical live (5). Unrecognized values
   * return null without falling back to the legacy stream flag.
   */
  it('maps all numeric request_type codes 0..5 consistently', () => {
    expect(fromNumericRequestType(0)).toBe('unknown')
    expect(fromNumericRequestType(1)).toBe('sync')
    expect(fromNumericRequestType(2)).toBe('stream')
    expect(fromNumericRequestType(3)).toBe('ws_v2')
    expect(fromNumericRequestType(4)).toBe('cyber')
    expect(fromNumericRequestType(5)).toBe('live')
    expect(fromNumericRequestType(99)).toBeNull()
    expect(fromNumericRequestType(null)).toBeNull()
    expect(fromNumericRequestType(undefined)).toBeNull()

    expect(numericRequestTypeKind(0, true)).toBeNull()
    expect(numericRequestTypeKind(4, false)).toBe('cyber')
    expect(numericRequestTypeKind(5, false)).toBe('live')
    expect(numericRequestTypeKind(null, true)).toBe('stream')
    expect(numericRequestTypeKind(undefined, false)).toBe('sync')
    expect(numericRequestTypeKind(null, null)).toBeNull()
    expect(resolveNumericRequestType(42, true)).toBeNull()
  })
})
