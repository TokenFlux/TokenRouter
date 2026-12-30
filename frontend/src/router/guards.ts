import { adminStart, canVisitAdmin, hasAdminAccess } from '@/utils/adminAccess'
import type { Router } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useAppStore } from '@/stores/app'
import { useRoutePrefetch } from '@/composables/useRoutePrefetch'
import { getSetupStatus } from '@/api/setup'
import { resolveFeatureEnabled } from './featureFlags'
import { resolveCompletedSetupRedirectPath } from './setupRedirect'
import { resolvePluginPage } from './pluginPages'
import { applyDocumentTitle } from './title'

// guards.ts installs access checks, successful-navigation prefetching, and chunk-load
// recovery on an application router. Session restoration runs once per installation
// before authentication and role checks. Public settings are fetched for protected
// feature routes when their availability is still unknown.
//
// Loaded false feature flags redirect to the appropriate dashboard or settings page,
// while failed settings reads leave fail-open features accessible. Affiliate access
// also triggers public-settings preloading and remains fail-close until explicitly true.
// Backend mode derives its allowed paths from route meta.allowedInBackendMode, matching
// general destinations with a slash boundary, callbacks exactly, and pending routes only
// when an incomplete authentication session is active.

// installRouteGuards attaches access, prefetch, and error handlers once to the supplied
// router. Call it after navigation-progress installation and before starting navigation.
// The installation retains its own first-navigation flag and lazily created prefetch
// controller. Access checks restore authentication before resolving the title, then
// apply public-route, role, feature, and backend-mode rules in order. Successful
// navigation schedules prefetching, while chunk failures may reload the browser using a
// session-scoped retry timestamp.
// matchesPathBoundary matches an exact path or a nested subpath delimited by '/'.
// Requiring the slash prevents sibling paths such as /models-x from matching /models.
function matchesPathBoundary(path: string, allowedPath: string): boolean {
  return path === allowedPath || path.startsWith(`${allowedPath}/`)
}

// normalizeBackendModePrefix strips dynamic parameter suffixes (for example
// /legal/:documentId -> /legal) and trailing slashes from a route pattern.
function normalizeBackendModePrefix(routePath: string): string {
  const staticPrefix = routePath.replace(/\/:[^/]+.*$/, '')
  return staticPrefix.length > 1 ? staticPrefix.replace(/\/+$/, '') : staticPrefix
}

export function installRouteGuards(router: Router): void {
  // The installation owns one authentication-restoration marker and one lazy prefetch
  // controller, preventing repeated startup work during subsequent navigation.
  let authInitialized = false
  let routePrefetch: ReturnType<typeof useRoutePrefetch> | null = null

  // deriveBackendModePaths reads route meta.allowedInBackendMode directly from the
  // registered router records so route definitions stay the single source of truth.
  function deriveBackendModePaths() {
    const allowedPrefixes: string[] = []
    const exactPaths: string[] = []
    const pendingAuthPaths: string[] = []
    for (const record of router.getRoutes()) {
      const mode = record.meta.allowedInBackendMode
      if (mode === true) {
        const prefix = normalizeBackendModePrefix(record.path)
        if (prefix && !allowedPrefixes.includes(prefix)) {
          allowedPrefixes.push(prefix)
        }
      } else if (mode === 'exact') {
        exactPaths.push(record.path)
      } else if (mode === 'pending') {
        pendingAuthPaths.push(record.path)
      }
    }
    return { allowedPrefixes, exactPaths, pendingAuthPaths }
  }

  // isBackendModePublicRouteAllowed reports whether backend mode admits a destination
  // using paths derived from route metadata.
  function isBackendModePublicRouteAllowed(path: string, hasPendingAuthSession: boolean): boolean {
    const { allowedPrefixes, exactPaths, pendingAuthPaths } = deriveBackendModePaths()
    if (allowedPrefixes.some((allowedPath) => matchesPathBoundary(path, allowedPath))) {
      return true
    }

    if (exactPaths.includes(path)) {
      return true
    }

    if (hasPendingAuthSession && pendingAuthPaths.includes(path)) {
      return true
    }

    return false
  }

  router.beforeEach(async (to, _from, next) => {
    const authStore = useAuthStore()
    // Restore browser authentication before title and permission evaluation, then retain
    // the initialization marker for later navigations on this router.
    if (!authInitialized) {
      authStore.checkAuth()
      authInitialized = true
    }
    const appStore = useAppStore()
    if (to.name === 'NotFound' || to.name === 'PluginPage' || to.name === 'AdminPluginPage') {
      const decision = await resolvePluginPage(to, _from.matched.length === 0)
      if (decision === false) {
        next(false)
        return
      }
      if (decision) {
        next(decision)
        return
      }
    }
    applyDocumentTitle(to)
    const requiresAuth = to.meta.requiresAuth !== false // Default to true
    const requiresAdmin = to.meta.requiresAdmin === true
    const staff = hasAdminAccess(authStore.user)
    const home = authStore.isAdmin ? '/admin/dashboard' : adminStart(authStore.user)
    const unavailable = staff && !authStore.isAdmin ? '/admin/access' : '/dashboard'

    if (to.path === '/setup') {
      try {
        const status = await getSetupStatus()
        if (!status.needs_setup) {
          next(resolveCompletedSetupRedirectPath(authStore.isAuthenticated, authStore.isAdmin))
          return
        }
      } catch {
        // An unavailable setup endpoint leaves installation status unknown, so allow
        // the setup page to load and present its own installation flow.
      }
    }
    if (!requiresAuth) {
      if (authStore.isAuthenticated && (to.path === '/login' || to.path === '/register')) {
        // Backend mode blocks non-administrator dashboards, so allowing the login page
        // here prevents authenticated users from entering a redirect loop.
        if (appStore.backendModeEnabled && !authStore.isAdmin && !staff) {
          next()
          return
        }
        next(home)
        return
      }
      if (appStore.backendModeEnabled && !authStore.isAuthenticated) {
        const isAllowed = isBackendModePublicRouteAllowed(to.path, authStore.hasPendingAuthSession)
        if (!isAllowed) {
          next('/login')
          return
        }
      }
      next()
      return
    }
    if (!authStore.isAuthenticated) {
      next({
        path: '/login',
        query: { redirect: to.fullPath }, // Save intended destination
      })
      return
    }
    if (requiresAdmin && !authStore.isAdmin && !canVisitAdmin(authStore.user, to.path)) {
      next(home)
      return
    }
    // Initial navigation can precede the shell settings read, so feature routes await
    // settings before evaluating availability.
    const requiresPublicFeature =
      to.meta.requiresPayment ||
      to.meta.requiresRiskControl ||
      to.meta.requiresTeam ||
      to.meta.requiresUsageRanking ||
      to.meta.requiresCreative ||
      to.meta.requiresAffiliate
    if (requiresPublicFeature && !appStore.publicSettingsLoaded) {
      try {
        await appStore.fetchPublicSettings()
      } catch (error) {
        console.warn('Failed to load public settings in route guard', error)
      }
    }
    const settings = appStore.cachedPublicSettings
    const failOpen = { loaded: appStore.publicSettingsLoaded, defaultWhenUnloaded: true }
    const failClose = { loaded: appStore.publicSettingsLoaded, defaultWhenUnloaded: false }
    if (to.meta.requiresPayment && !resolveFeatureEnabled(settings?.payment_enabled, failOpen)) {
      next(authStore.isAdmin ? '/admin/dashboard' : unavailable)
      return
    }

    if (
      to.meta.requiresRiskControl &&
      !resolveFeatureEnabled(settings?.risk_control_enabled, failOpen)
    ) {
      next(authStore.isAdmin ? '/admin/settings' : unavailable)
      return
    }

    if (to.meta.requiresTeam && !resolveFeatureEnabled(settings?.team_enabled, failOpen)) {
      next(authStore.isAdmin ? '/admin/settings' : unavailable)
      return
    }

    if (
      to.meta.requiresUsageRanking &&
      !resolveFeatureEnabled(settings?.usage_ranking_enabled, failOpen)
    ) {
      next(authStore.isAdmin ? '/admin/settings' : unavailable)
      return
    }

    if (to.meta.requiresCreative && !resolveFeatureEnabled(settings?.creative_enabled, failOpen)) {
      next(authStore.isAdmin ? '/admin/settings' : unavailable)
      return
    }

    if (
      to.meta.requiresAffiliate &&
      !resolveFeatureEnabled(settings?.affiliate_enabled, failClose)
    ) {
      next(authStore.isAdmin ? '/admin/settings' : unavailable)
      return
    }
    if (appStore.backendModeEnabled) {
      if (staff && !authStore.isAdmin) {
        if (requiresAdmin) next()
        else next(home)
        return
      }
      if (authStore.isAuthenticated && authStore.isAdmin) {
        next()
        return
      }
      const isAllowed = isBackendModePublicRouteAllowed(to.path, authStore.hasPendingAuthSession)
      if (!isAllowed) {
        next('/login')
        return
      }
    }
    next()
  })

  router.afterEach((to, _from, failure) => {
    // Cancelled and aborted destinations do not schedule prefetching because they did
    // not become the successfully displayed route for this navigation.
    if (failure) return
    if (!routePrefetch) {
      routePrefetch = useRoutePrefetch(router)
    }
    routePrefetch.triggerPrefetch(to)
  })

  router.onError((error) => {
    console.error('Router error:', error)
    const isChunkLoadError =
      error.message?.includes('Failed to fetch dynamically imported module') ||
      error.message?.includes('Loading chunk') ||
      error.message?.includes('Loading CSS chunk') ||
      error.name === 'ChunkLoadError'

    if (isChunkLoadError) {
      const reloadKey = 'chunk_reload_attempted'
      const lastReload = sessionStorage.getItem(reloadKey)
      const now = Date.now()
      // Permit one reload per ten-second session window so stale deployment chunks can
      // recover without an immediate repeated reload loop.
      if (!lastReload || now - parseInt(lastReload) > 10000) {
        sessionStorage.setItem(reloadKey, now.toString())
        console.warn('Chunk load error detected, reloading page to fetch latest version...')
        window.location.reload()
      } else {
        console.error('Chunk load error persists after reload. Please clear browser cache.')
      }
    }
  })
}
