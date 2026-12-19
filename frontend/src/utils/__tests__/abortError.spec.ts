import { describe, expect, it } from 'vitest'
import { isAbortError } from '../abortError'

/**
 * abortError.spec.ts checks recognition of browser abort and Axios cancellation
 * rejections across standard DOMException, plain object, and unrelated errors.
 */

describe('isAbortError', () => {
  it('recognizes AbortError, CanceledError, and ERR_CANCELED', () => {
    expect(isAbortError(new DOMException('aborted', 'AbortError'))).toBe(true)
    expect(isAbortError({ name: 'CanceledError', code: 'ERR_CANCELED' })).toBe(true)
    expect(isAbortError({ code: 'ERR_CANCELED' })).toBe(true)
  })

  it('rejects nullish, primitive, and unrelated errors', () => {
    expect(isAbortError(null)).toBe(false)
    expect(isAbortError(undefined)).toBe(false)
    expect(isAbortError('AbortError')).toBe(false)
    expect(isAbortError(new Error('network failure'))).toBe(false)
    expect(isAbortError({ name: 'AxiosError', code: 'ECONNABORTED' })).toBe(false)
  })
})
