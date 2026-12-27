import type { HttpMethod, RequestOptions } from './types.js'

// standalone.ts binds an independently bundled browser application to the
// current installation. Neither its public path nor its versioned asset base
// needs to be embedded into the application at build time.

interface ApplicationBridge {
  request<T>(method: HttpMethod, path: string, options?: RequestOptions): Promise<T>
}

/** standalone exposes addresses for sharing and routing and a scoped JSON client.
 * Public documents use anonymous endpoints; protected documents use the host
 * client's authenticated request and refresh handling. No credential is returned.
 */
export function standalone() {
  const meta = document.querySelector<HTMLMetaElement>('meta[name="tokenrouter-plugin"]')
  if (!meta?.content || !meta.dataset.page || !meta.dataset.mount)
    throw new Error('Missing TokenRouter application context')
  const pluginId = meta.content
  const base = new URL(meta.dataset.mount, location.origin)
  const api = new URL('/api/v1/plugins/' + encodeURIComponent(pluginId) + '/api/', location.origin)
  const bridge = (window as Window & { __TR_STANDALONE__?: ApplicationBridge }).__TR_STANDALONE__
  const audience = meta.dataset.audience
  function link(relative = '') {
    const url = new URL(relative, base)
    if (url.origin !== base.origin || !url.pathname.startsWith(base.pathname))
      throw new Error('Invalid application link')
    return url.href
  }
  async function request<T>(
    method: HttpMethod,
    path: string,
    options: RequestOptions = {},
  ): Promise<T> {
    if (!path.startsWith('/') || /[?#\\]/.test(path)) throw new Error('Invalid plugin API path')
    const url = new URL(path.slice(1), api)
    if (url.origin !== api.origin || !url.pathname.startsWith(api.pathname))
      throw new Error('Invalid plugin API path')
    if (bridge) return bridge.request<T>(method, path, options)
    if (audience !== 'public') throw new Error('Missing authenticated plugin client')
    url.search = new URLSearchParams(options.query).toString()
    const response = await fetch(url, {
      method,
      signal: options.signal,
      credentials: 'omit',
      redirect: 'error',
      headers: options.body === undefined ? {} : { 'Content-Type': 'application/json' },
      body: JSON.stringify(options.body),
    })
    if (!response.ok) throw new Error('Plugin request failed (' + response.status + ')')
    return (await response.json()) as T
  }
  return Object.freeze({
    pluginId,
    pageId: meta.dataset.page,
    audience,
    mount: base.pathname,
    assetBase: document.baseURI,
    link,
    request,
  })
}
