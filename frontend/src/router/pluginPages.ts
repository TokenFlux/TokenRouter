import type { RouteLocationNormalized } from 'vue-router'
import { getPluginDocument, requestPlugin } from '@/api/plugins'
import type { PluginUI } from '@/api/plugins.types'
import { useAuthStore } from '@/stores/auth'
import { usePluginsStore } from '@/stores/plugins'

// pluginPages.ts resolves fallback locations against authorized host descriptions.
// Built-in routes never ask plugins to interpret their paths. A deep link belongs
// to the same installation and audience as its application root.

export function matchPluginPage(plugins: readonly PluginUI[], path: string) {
  const address = path.replace(/\/$/, '')
  for (const plugin of plugins) {
    for (const page of plugin.pages) {
      if (!page.route) continue
      for (const base of [page.route, ...(page.aliases ?? [])]) {
        if (address !== base && !(page.standalone && address.startsWith(base + '/'))) continue
        const suffix = path.slice(base.length)
        const target = page.route + (page.standalone ? suffix || '/' : '')
        return { plugin, page, target }
      }
    }
  }
  return undefined
}

// resolvePluginPage returns a redirect, an intercepted full-page launch, or
// allows the normal guard chain to run with resolved access metadata.
export async function resolvePluginPage(to: RouteLocationNormalized, initial: boolean) {
  const auth = useAuthStore()
  const store = usePluginsStore()
  const account = auth.user?.id
  const role = auth.user?.role
  const items = await store.ensureUi(true).catch(() => [])
  const selected = matchPluginPage(items, to.path)
  if (!selected) return
  const { plugin, page, target } = selected
  if (target !== to.path) return { path: target, query: to.query, hash: to.hash, replace: true }
  if (page.standalone) {
    if (!initial) {
      window.location.assign(to.fullPath)
      return false
    }
    let entry
    try {
      entry = await getPluginDocument(plugin.id, page.id, !auth.isAuthenticated)
    } catch {
      // Stale discovery after a disable or revocation must not launch a cached document.
      return
    }
    if (entry.route !== page.route || account !== auth.user?.id || role !== auth.user?.role) return
    // Complete the initial router transition before replacing the application
    // document. Aborting an initial transition rejects router.isReady().
    to.meta.openDocument = () => {
      if (account !== auth.user?.id || role !== auth.user?.role) {
        window.location.reload()
        return
      }
      const request = async (
        method: string,
        path: string,
        options?: Parameters<typeof requestPlugin>[3],
      ) => {
        if (account !== auth.user?.id || role !== auth.user?.role)
          throw new Error('Plugin session changed')
        const data = await requestPlugin(plugin.id, method, path, options)
        if (account !== auth.user?.id || role !== auth.user?.role)
          throw new Error('Plugin session changed')
        return data
      }
      // Only the authorized, integrity-checked installation entry is trusted
      // here. The HTML never comes from a plugin's dynamic API or URL input.
      document.open()
      Object.defineProperty(window, '__TR_STANDALONE__', { value: { request }, configurable: true })
      document.write(entry.html)
      document.close()
      // Replacing the document clears the shell's cross-tab session listeners.
      window.addEventListener('storage', (event) => {
        if (event.storageArea === localStorage && (event.key === null || event.key === 'auth_user'))
          window.location.reload()
      })
      window.addEventListener('pageshow', (event) => {
        if (event.persisted) window.location.reload()
      })
    }
  }
  to.meta.pluginEntry = { id: plugin.id, pageId: page.id, path: page.path, audience: page.audience }
  to.meta.requiresAuth = page.audience !== 'public'
  to.meta.requiresAdmin = page.audience === 'admin'
  to.meta.title = page.title
  return undefined
}
