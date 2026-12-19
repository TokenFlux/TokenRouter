/**
 * abortError.ts recognizes aborted fetch and canceled HTTP client rejections so
 * views and composables can suppress expected request cancellations uniformly.
 */

/**
 * isAbortError reports whether an unknown rejection represents a browser
 * AbortError or an Axios request cancellation (CanceledError / ERR_CANCELED).
 */
export function isAbortError(error: unknown): boolean {
  if (!error || typeof error !== 'object') return false
  const record = error as {
    name?: unknown // Error constructor or DOMException name.
    code?: unknown // HTTP client cancellation code.
  }
  return (
    record.name === 'AbortError' ||
    record.name === 'CanceledError' ||
    record.code === 'ERR_CANCELED'
  )
}
