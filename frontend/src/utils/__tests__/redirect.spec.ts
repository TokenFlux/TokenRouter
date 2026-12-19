import { describe, expect, it } from 'vitest'
import { sanitizeRedirectPath } from '@/utils/redirect'

// redirect.spec.ts checks validation of application-relative redirect paths used
// by OAuth callbacks and Google One Tap.

describe('sanitizeRedirectPath', () => {
  // Keeps valid application-relative paths with queries and fragments intact.
  it('accepts safe application-relative paths', () => {
    expect(sanitizeRedirectPath('/dashboard')).toBe('/dashboard')
    expect(sanitizeRedirectPath('/profile?tab=security#oauth')).toBe('/profile?tab=security#oauth')
  })

  // Rejects non-strings, empty strings, relative/external URLs, protocol-relative
  // paths, backslash prefixes, embedded schemes, and control line breaks.
  it.each([
    null,
    undefined,
    '',
    ['/', '/dashboard'],
    123,
    'dashboard',
    'https://evil.example/dashboard',
    '//evil.example/dashboard',
    '/\\evil.example/dashboard',
    '/redirect?next=https://evil.example',
    '/dashboard\nSet-Cookie: a=b',
    '/dashboard\r\n',
  ])('rejects unsafe redirect %j', (value) => {
    expect(sanitizeRedirectPath(value)).toBe('/dashboard')
    expect(sanitizeRedirectPath(value, '/home')).toBe('/home')
  })
})
