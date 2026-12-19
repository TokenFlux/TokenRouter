/**
 * redirect.ts validates application-relative redirect destinations supplied
 * through OAuth callback fragments or route query parameters. Non-strings,
 * empty paths, protocol-relative URLs (`//`), backslash-prefixed paths (`/\`),
 * embedded scheme separators (`://`), and line breaks fall back to the caller's
 * safe local destination (defaulting to `/dashboard`).
 */

/**
 * sanitizeRedirectPath returns `value` when it is a safe application-relative
 * path, or `fallback` (default `/dashboard`) otherwise.
 */
export function sanitizeRedirectPath(value: unknown, fallback = '/dashboard'): string {
  if (typeof value !== 'string' || !value.startsWith('/') || value.startsWith('//')) {
    return fallback
  }
  if (
    value.startsWith('/\\') ||
    value.includes('://') ||
    value.includes('\n') ||
    value.includes('\r')
  ) {
    return fallback
  }
  return value
}
