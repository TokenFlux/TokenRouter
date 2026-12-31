import type { APIEndpoint } from '@/api/settings.types'

// apiEndpoints.ts validates browser destinations and derives client protocol
// paths without changing the copyable endpoint or guessing an unconfigured URL.

// resolveEndpointAddress preserves absolute addresses and resolves site paths
// at display time. Recheck the parsed origin before using a relative address.
// @project-doc docs/interfaces/configuration.md#site_link_addresses
export function resolveEndpointAddress(
  raw: string,
  origin = window.location.origin,
): string | null {
  const value = raw.trim()
  if (!value || /[\s\\?#]|%(?![\da-f]{2})|%(?:0[\da-f]|1[\da-f]|7f)/i.test(value)) return null
  const relative = value.startsWith('/')
  if (relative ? value.startsWith('//') : !/^https?:\/\/[^/]/i.test(value)) return null
  try {
    const url = new URL(value, origin)
    if (url.username || url.password || (relative && url.origin !== origin)) return null
    if (!relative) {
      const authority = value.split('/')[2]
      if (!/^(?:\[[\da-f:.]+\]|[\p{L}\p{N}_.-]+)(?::\d+)?$/iu.test(authority)) return null
    }
    return relative ? url.href : value
  } catch {
    return null
  }
}

// resolveAPIEndpoints never filters a broken list down to a different automatic
// choice. A missing or invalid response is unavailable, not an empty list.
export function resolveAPIEndpoints(items: APIEndpoint[] | null | undefined): APIEndpoint[] | null {
  if (!Array.isArray(items)) return null
  const resolved: APIEndpoint[] = []
  const seen = new Set<string>()
  for (const item of items) {
    if (
      !item?.id ||
      typeof item.id !== 'string' ||
      seen.has(item.id) ||
      typeof item.name !== 'string' ||
      !item.name.trim() ||
      typeof item.endpoint !== 'string'
    )
      return null
    const endpoint = resolveEndpointAddress(item.endpoint)
    if (!endpoint) return null
    seen.add(item.id)
    resolved.push({ ...item, endpoint })
  }
  return resolved
}

// gatewayRoot removes one terminal API version and keeps any deployment prefix.
export function gatewayRoot(address: string): string {
  return address
    .replace(/\/+$/, '')
    .replace(/\/v1(?:beta)?$/, '')
    .replace(/\/+$/, '')
}
