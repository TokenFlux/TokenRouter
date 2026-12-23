import { sanitizeUrl } from '@/utils/url'

// branding.ts mirrors the server's icon choice after public settings refresh.
// Only a custom logo awaiting its PNG needs to override the template link.

const faviconPath = '/api/v1/settings/favicon'

// updateFavicon leaves unsafe input untouched and drops the MIME hint for
// legacy logos, whose data or URL may represent any browser image format.
export function updateFavicon(logoUrl: string, ready = false): void {
  const usePNG = ready || !logoUrl.trim()
  const href = usePNG
    ? faviconPath
    : sanitizeUrl(logoUrl, {
        allowRelative: true,
        allowDataUrl: true,
      })
  if (!href) return

  let link = document.querySelector<HTMLLinkElement>('link[rel="icon"]')
  if (!link) {
    link = document.createElement('link')
    link.rel = 'icon'
    document.head.appendChild(link)
  }

  if (usePNG) link.type = 'image/png'
  else link.removeAttribute('type')
  link.href = href
}
