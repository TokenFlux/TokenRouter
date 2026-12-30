<script setup lang="ts">
import { RouterView, useRouter, useRoute } from 'vue-router'
import { computed, onMounted, onBeforeUnmount, watch } from 'vue'
import Toast from '@/components/common/Toast.vue'
import NavigationProgress from '@/components/common/NavigationProgress.vue'
import { applyDocumentTitle } from '@/router/title'
import AnnouncementPopup from '@/components/announcements/AnnouncementPopup.vue'
import GlobalSearchPalette from '@/components/layout/search/GlobalSearchPalette.vue'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { useSubscriptionStore } from '@/stores/subscriptions'
import { useAnnouncementStore } from '@/stores/announcements'
import { useAdminSettingsStore } from '@/stores/adminSettings'
import { usePaymentStore } from '@/stores/payment'
import { getSetupStatus } from '@/api/setup'
import { resetProtocolCapabilitiesCache } from '@/api/admin/protocolCapabilities'
import { clearRuntimeMetricsCache } from '@/components/marketplace/modelRuntimeMetrics'
import { sanitizeUrl } from '@/utils/url'
import { updateFavicon } from '@/utils/branding'
import { adminStart, canVisitAdmin, hasAdminAccess } from '@/utils/adminAccess'
import { usePluginsStore } from '@/stores/plugins'

// App.vue renders the routed page and shared progress, toast, announcement, and global
// search surfaces. The search palette is mounted once here; header triggers on each page
// open it through shared state.
// It updates branding and document titles from reactive configuration, and refreshes
// shared translated data when the locale changes. Announcement popups stay hidden on the
// root destination and Home page.
//
// Authentication changes start subscription polling and announcement reads, while logout
// or account switches clear user-scoped stores and module caches and cancel the delayed
// fresh-login announcement timer. A restored session reads announcements immediately; a
// fresh login schedules a delayed forced read guarded by isAuthenticated. Mounting
// checks installation status before loading public settings, and unmounting removes the
// window/document listeners and pending announcement timer owned by this shell.

// The root shell shares router and store instances across page changes so global
// branding, notifications, and session-driven refreshes follow application state.
const router = useRouter()
const route = useRoute()
const appStore = useAppStore()
const authStore = useAuthStore()
const subscriptionStore = useSubscriptionStore()
const announcementStore = useAnnouncementStore()
const adminSettingsStore = useAdminSettingsStore()
const paymentStore = usePaymentStore()
const pluginsStore = usePluginsStore()

// A profile refresh with changed authorization remounts restricted views to
// release old response data and subscriptions before the next request.
const personalEnabled = computed(() => !appStore.backendModeEnabled || authStore.isAdmin)
const authorizationKey = computed(
  () =>
    authStore.user?.id +
    '-' +
    authStore.user?.role +
    '-' +
    (authStore.user?.admin_access?.version ?? 0),
)
let refreshingGrants = false
async function refreshGrants() {
  if (refreshingGrants || !authStore.isAuthenticated) return
  refreshingGrants = true
  try {
    await authStore.refreshUser()
  } catch {
    // Session invalidation belongs to the auth store. Never promote on a failed read.
  } finally {
    refreshingGrants = false
  }
}
watch(authorizationKey, () => {
  if (!route.path.startsWith('/admin/') || !authStore.isAuthenticated) return
  if (!canVisitAdmin(authStore.user, route.path)) {
    const destination =
      appStore.backendModeEnabled && !hasAdminAccess(authStore.user)
        ? '/login'
        : adminStart(authStore.user)
    void router.replace(destination)
  }
})

let announcementTimerId: ReturnType<typeof setTimeout> | null = null

// shouldShowAnnouncementPopup gates the global popup surface to console destinations
// while leaving the root and named Home page without popup rendering.
const shouldShowAnnouncementPopup = computed(
  () => personalEnabled.value && route.path !== '/' && route.name !== 'Home',
)

// onLocaleChanged refreshes public settings after a language-change event and then
// refreshes authenticated shared data. Announcement and subscription requests settle
// independently before the document title is recalculated; component drafts remain owned
// by their mounted pages.
async function onLocaleChanged() {
  await appStore.fetchPublicSettings(true)
  if (authStore.isAuthenticated && personalEnabled.value) {
    const tasks: Promise<unknown>[] = [
      announcementStore.fetchAnnouncements(true),
      subscriptionStore.fetchActiveSubscriptions(true),
    ]
    if (authStore.isAdmin) {
      tasks.push(adminSettingsStore.fetch(true))
    }
    await Promise.allSettled(tasks)
  }
  updateDocumentTitle()
}

// updateDocumentTitle applies route, site, custom-menu, and accepted plugin page titles
// to the browser tab. Discovery updates preserve the selected audience when descriptions
// arrive after navigation or another branding refresh completes.
function updateDocumentTitle() {
  applyDocumentTitle(route)
}

watch(
  [
    () => sanitizeUrl(appStore.siteLogo || '', { allowRelative: true, allowDataUrl: true }),
    () => appStore.cachedPublicSettings?.site_favicon_ready,
  ],
  ([logo, ready]) => updateFavicon(logo, ready),
  { immediate: true },
)

watch(
  [
    () => route.fullPath,
    () => route.meta.title,
    () => route.meta.titleKey,
    () => appStore.siteName,
    () => appStore.cachedPublicSettings?.custom_menu_items,
    () => authStore.isAdmin,
    () => adminSettingsStore.customMenuItems,
    () => pluginsStore.plugins,
  ],
  updateDocumentTitle,
  { deep: true },
)

// onVisibilityChange requests announcements when the authenticated document becomes
// visible again. The announcement store controls throttling so repeated visibility
// events reuse its existing fetch-admission window instead of forcing reads.
function onVisibilityChange() {
  if (
    document.visibilityState === 'visible' &&
    authStore.isAuthenticated &&
    personalEnabled.value
  ) {
    announcementStore.fetchAnnouncements()
  }
}

// clearAnnouncementTimer cancels any pending fresh-login announcement fetch.
function clearAnnouncementTimer() {
  if (announcementTimerId !== null) {
    clearTimeout(announcementTimerId)
    announcementTimerId = null
  }
}

// resetAuthenticatedCaches clears user- and admin-scoped stores and module-level caches
// on logout or account switch so a subsequent user never observes stale data.
function resetAuthenticatedCaches() {
  subscriptionStore.clear()
  announcementStore.reset()
  adminSettingsStore.reset()
  paymentStore.reset()
  appStore.resetVersionState()
  resetProtocolCapabilitiesCache()
  clearRuntimeMetricsCache()
}

watch(
  () =>
    authStore.isAuthenticated && personalEnabled.value
      ? (authStore.user?.id ?? 'authenticated')
      : null,
  (sessionKey, oldSessionKey) => {
    clearAnnouncementTimer()
    if (sessionKey === null) {
      // Logout clears authenticated caches and ends the shell's visibility-driven reads.
      resetAuthenticatedCaches()
      document.removeEventListener('visibilitychange', onVisibilityChange)
      return
    }
    if (oldSessionKey !== undefined && oldSessionKey !== null) {
      // Switching directly between two accounts clears the prior account's cached data.
      resetAuthenticatedCaches()
    }
    // Authentication starts subscription loading and polling; a failed initial read is
    // logged while the periodic poller can perform later refreshes.
    subscriptionStore.fetchActiveSubscriptions().catch((error) => {
      console.error('Failed to preload subscriptions:', error)
    })
    subscriptionStore.startPolling()
    if (oldSessionKey === null) {
      // A fresh sign-in delays forced announcement loading by three seconds; logging out
      // or unmounting cancels the timer, and the callback rechecks authentication.
      announcementTimerId = setTimeout(() => {
        announcementTimerId = null
        if (authStore.isAuthenticated && personalEnabled.value) {
          announcementStore.fetchAnnouncements(true)
        }
      }, 3000)
    } else if (oldSessionKey !== undefined) {
      announcementStore.fetchAnnouncements(true)
    } else {
      announcementStore.fetchAnnouncements()
    }
    document.addEventListener('visibilitychange', onVisibilityChange)
  },
  { immediate: true },
)

router.afterEach(() => {
  if (authStore.isAuthenticated && personalEnabled.value) {
    announcementStore.fetchAnnouncements()
  }
})

onBeforeUnmount(() => {
  // Unmount releases the shell-owned timer and locale/visibility listeners so later
  // callbacks cannot invoke handlers attached by this component instance.
  clearAnnouncementTimer()
  window.removeEventListener('locale-changed', onLocaleChanged)
  window.removeEventListener('admin-access-denied', refreshGrants)
  document.removeEventListener('visibilitychange', onVisibilityChange)
})

onMounted(async () => {
  window.addEventListener('locale-changed', onLocaleChanged)
  window.addEventListener('admin-access-denied', refreshGrants)
  try {
    const status = await getSetupStatus()
    if (status.needs_setup && route.path !== '/setup') {
      router.replace('/setup')
      return
    }
  } catch {
    // Setup status is unknown after a failed request; continue loading public
    // settings so the normal shell remains usable during that endpoint failure.
  }
  await appStore.fetchPublicSettings()
  updateDocumentTitle()
})
</script>

<template>
  <NavigationProgress />
  <RouterView :key="route.path.startsWith('/admin/') ? authorizationKey : undefined" />
  <GlobalSearchPalette />
  <Toast />
  <AnnouncementPopup v-if="shouldShowAnnouncementPopup" />
</template>
