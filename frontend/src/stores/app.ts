import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import type { Toast, ToastType } from '@/types/ui'
import type { PublicSettings } from '@/api/settings.types'
import { resolveAPIEndpoints } from '@/utils/apiEndpoints'
import { getLocale } from '@/i18n'
import {
  checkUpdates as checkUpdatesAPI,
  type VersionInfo,
  type ReleaseInfo,
} from '@/api/admin/system'
import { getPublicSettings as fetchPublicSettingsAPI } from '@/api/auth'

// app.ts manages shared layout state, toast notifications, release information, and
// public site settings. Toast identifiers increase monotonically, letting delayed
// dismissals address the notification that created them.
//
// Public settings requests share one active promise, including forced refreshes.
// Completed settings are cached by locale and copied into the browser's injected
// configuration for later consumers. Clearing cached settings does not cancel a running
// request, which can still publish its result. Version requests use a separate busy flag
// and return null to callers that need a request while another version read is busy.

// useAppStore exposes application presentation state and shared settings caches to Pinia
// consumers. Install Pinia before requesting the store; settings initialization and
// remote loading remain separate actions controlled by application startup.
export const useAppStore = defineStore('app', () => {
  // Layout refs belong to the application shell and retain shared sidebar and
  // notification state across route component changes.
  const sidebarCollapsed = ref<boolean>(false)
  const adminNavOpen = ref<boolean>(false)
  const mobileOpen = ref<boolean>(false)
  const sidebarScrollTop = ref<number>(0)
  const toasts = ref<Toast[]>([])

  // Public settings refs hold branding and locale-tagged configuration;
  // publicSettingsRequest owns the single active read shared by normal and forced
  // callers.
  const publicSettingsLoaded = ref<boolean>(false)
  const publicSettingsLoading = ref<boolean>(false)
  const defaultSiteName = ref<string>('TokenRouter')
  const siteLogo = ref<string>('')
  const siteVersion = ref<string>('')
  const contactInfo = ref<string>('')
  const docUrl = ref<string>('')
  const cachedPublicSettings = ref<PublicSettings | null>(null)
  // Keep stale branding during a refresh, but never use stale addresses for a
  // credential-bearing export. Undefined means loading and null permits retry.
  const publicSettingsFailed = ref(false)
  const apiEndpoints = computed(() => {
    if (publicSettingsLoading.value) return undefined
    if (publicSettingsFailed.value) return null
    return resolveAPIEndpoints(cachedPublicSettings.value?.api_endpoints)
  })
  let publicSettingsRequest: Promise<PublicSettings | null> | null = null
  let publicSettingsGeneration = 0

  // Version refs retain the last successful release response and track whether callers
  // can reuse it or a request is currently active.
  const versionLoaded = ref<boolean>(false)
  const versionLoading = ref<boolean>(false)
  const currentVersion = ref<string>('')
  const latestVersion = ref<string>('')
  const hasUpdate = ref<boolean>(false)
  const buildType = ref<string>('source')
  const versionCheckFailed = ref(false)
  const releaseInfo = ref<ReleaseInfo | null>(null)
  let versionGeneration = 0

  // toastIdCounter increases monotonically so a delayed toast dismissal cannot
  // accidentally address a later notification.
  let toastIdCounter = 0

  // Presentation selectors derive backend restrictions and site branding from
  // the current shared settings.
  const backendModeEnabled = computed(
    () => cachedPublicSettings.value?.backend_mode_enabled ?? false,
  )
  const siteName = computed(
    () => cachedPublicSettings.value?.site_name || defaultSiteName.value || 'TokenRouter',
  )

  // toggleMobileSidebar toggles the shared mobile sidebar between open and closed
  // states.
  function toggleMobileSidebar(): void {
    mobileOpen.value = !mobileOpen.value
  }

  // setMobileOpen assigns mobile sidebar visibility from the supplied open flag.
  function setMobileOpen(open: boolean): void {
    mobileOpen.value = open
  }

  // showToast appends a notification and returns its identifier for manual dismissal. A
  // supplied duration schedules removal in milliseconds, while undefined keeps the
  // notification until callers dismiss it.
  function showToast(type: ToastType, message: string, duration?: number): string {
    const id = `toast-${++toastIdCounter}`
    const toast: Toast = {
      id,
      type,
      message,
      duration,
    }

    toasts.value.push(toast)
    if (duration !== undefined) {
      // Each timeout retains its own notification identifier, so later removal is
      // harmless when manual dismissal has already cleared that notification.
      setTimeout(() => {
        hideToast(id)
      }, duration)
    }

    return id
  }

  // showSuccess creates a success notification and returns its dismissal identifier. The
  // default duration is 3000 milliseconds; callers can pass another duration for the
  // shared toast timer.
  function showSuccess(message: string, duration: number = 3000): string {
    return showToast('success', message, duration)
  }

  // showError creates an error notification and returns its dismissal identifier. The
  // default duration is 5000 milliseconds; callers can pass another duration for the
  // shared toast timer.
  function showError(message: string, duration: number = 5000): string {
    return showToast('error', message, duration)
  }

  // showInfo creates an info notification and returns its dismissal identifier. The
  // default duration is 3000 milliseconds; callers can pass another duration for the
  // shared toast timer.
  function showInfo(message: string, duration: number = 3000): string {
    return showToast('info', message, duration)
  }

  // showWarning creates a warning notification and returns its dismissal identifier. The
  // default duration is 4000 milliseconds; callers can pass another duration for the
  // shared toast timer.
  function showWarning(message: string, duration: number = 4000): string {
    return showToast('warning', message, duration)
  }

  // hideToast removes the notification with the supplied identifier when it exists.
  function hideToast(id: string): void {
    const index = toasts.value.findIndex((t) => t.id === id)
    if (index !== -1) {
      toasts.value.splice(index, 1)
    }
  }

  // fetchVersion returns cached release data for an ordinary read after a successful
  // load. Cache admission precedes the busy check, so ordinary callers can receive a
  // cached snapshot during a forced refresh. Force bypasses that cache check and is
  // forwarded to the API, but any caller reaching the busy check returns null while a
  // request is active.
  //
  // A failed refresh can still carry display metadata. Do not cache that result
  // as a successful check or claim that the installed version is current.
  async function fetchVersion(force = false): Promise<VersionInfo | null> {
    if (versionLoaded.value && !force) {
      return {
        current_version: currentVersion.value,
        latest_version: latestVersion.value,
        has_update: hasUpdate.value,
        build_type: buildType.value,
        release_info: releaseInfo.value || undefined,
        cached: true,
      }
    }
    if (versionLoading.value) {
      return null
    }

    const currentGeneration = ++versionGeneration
    versionLoading.value = true
    try {
      const data = await checkUpdatesAPI(force)
      if (currentGeneration !== versionGeneration) {
        return null
      }
      currentVersion.value = data.current_version
      latestVersion.value = data.latest_version
      hasUpdate.value = data.has_update
      buildType.value = data.build_type || 'source'
      releaseInfo.value = data.release_info || null
      versionCheckFailed.value = Boolean(data.warning)
      versionLoaded.value = !versionCheckFailed.value
      return data
    } catch (error) {
      // Retain the last displayed release details on request failure and return null,
      // allowing callers to distinguish failure from cached success.
      if (currentGeneration === versionGeneration) {
        versionCheckFailed.value = true
        versionLoaded.value = false
        console.error('Failed to fetch version:', error)
      }
      return null
    } finally {
      if (currentGeneration === versionGeneration) {
        versionLoading.value = false
      }
    }
  }

  // clearVersionCache invalidates release freshness and clears the update-available
  // flag. Cached version strings and release details remain available until a later
  // successful fetch replaces those values for consumers.
  function clearVersionCache(): void {
    // Invalidate the release freshness marker while retaining displayed version details,
    // so the next idle read fetches a replacement without clearing current labels.
    versionLoaded.value = false
    hasUpdate.value = false
  }

  // resetVersionState clears cached release details and invalidates any in-flight
  // update check when the authenticated session ends or changes account.
  function resetVersionState(): void {
    versionGeneration++
    versionLoaded.value = false
    versionLoading.value = false
    currentVersion.value = ''
    latestVersion.value = ''
    hasUpdate.value = false
    buildType.value = 'source'
    versionCheckFailed.value = false
    releaseInfo.value = null
  }

  // applySettings publishes public configuration to the injected browser object and
  // reactive store. The injected value is a shallow copy; cachedPublicSettings retains
  // the supplied object, and missing branding fields receive display defaults before
  // loaded becomes true.
  function applySettings(config: PublicSettings): void {
    if (typeof window !== 'undefined') {
      window.__APP_CONFIG__ = { ...config }
    }
    publicSettingsFailed.value = false
    cachedPublicSettings.value = config
    defaultSiteName.value = config.site_name || 'TokenRouter'
    siteLogo.value = config.site_logo || ''
    siteVersion.value = config.version || ''
    contactInfo.value = config.contact_info || ''
    docUrl.value = config.doc_url || ''
    publicSettingsLoaded.value = true
  }

  // fetchPublicSettings returns public configuration for the current locale. Ordinary
  // concurrent callers share the active request, while force starts a new generation
  // that supersedes any in-flight request so stale pre-mutation data cannot overwrite
  // newer settings.
  function fetchPublicSettings(force = false): Promise<PublicSettings | null> {
    if (publicSettingsRequest && !force) {
      return publicSettingsRequest
    }

    const language = getLocale()
    if (!publicSettingsLoaded.value && !force && window.__APP_CONFIG__?.locale === language) {
      // Reuse injected settings only when their locale matches the active language;
      // otherwise a network read supplies translated configuration.
      applySettings(window.__APP_CONFIG__)
      return Promise.resolve(window.__APP_CONFIG__)
    }

    if (
      publicSettingsLoaded.value &&
      !force &&
      !publicSettingsFailed.value &&
      cachedPublicSettings.value?.locale === language
    ) {
      return Promise.resolve({ ...cachedPublicSettings.value })
    }

    const currentGeneration = ++publicSettingsGeneration
    // Mark the public-settings request active before invoking the API, and clear that
    // flag even when the API throws synchronously.
    publicSettingsLoading.value = true
    publicSettingsFailed.value = false
    let apiRequest: Promise<PublicSettings>
    try {
      apiRequest = fetchPublicSettingsAPI()
    } catch (error) {
      console.error('Failed to fetch public settings:', error)
      if (currentGeneration === publicSettingsGeneration) {
        publicSettingsFailed.value = true
        publicSettingsRequest = null
        publicSettingsLoading.value = false
      }
      return Promise.resolve(null)
    }

    const request = apiRequest
      // Only the latest generation publishes to reactive state and injected config so
      // an earlier superseded response cannot overwrite a forced refresh.
      .then((data) => {
        if (currentGeneration === publicSettingsGeneration) {
          applySettings(data)
        }
        return data
      })
      .catch((error) => {
        if (currentGeneration === publicSettingsGeneration) publicSettingsFailed.value = true
        // Preserve the last successfully published configuration when the request fails,
        // and resolve null so all joined callers observe the same unavailable result.
        console.error('Failed to fetch public settings:', error)
        return null
      })
      .finally(() => {
        // Only the promise still recorded as active clears request ownership, preventing
        // an older completion from releasing another request's busy state.
        if (publicSettingsRequest === request) {
          publicSettingsRequest = null
          publicSettingsLoading.value = false
        }
      })

    publicSettingsRequest = request
    return request
  }

  // initFromInjectedConfig applies browser-injected public settings synchronously and
  // reports whether they existed. Startup calls it after installing Pinia and before
  // mounting, with locale freshness checked separately during bootstrap.
  function initFromInjectedConfig(): boolean {
    if (window.__APP_CONFIG__) {
      applySettings(window.__APP_CONFIG__)
      return true
    }
    return false
  }

  return {
    sidebarCollapsed,
    adminNavOpen,
    mobileOpen,
    sidebarScrollTop,
    toasts,
    publicSettingsLoaded,
    publicSettingsLoading,
    siteName,
    siteLogo,
    siteVersion,
    contactInfo,
    docUrl,
    cachedPublicSettings,
    apiEndpoints,
    publicSettingsFailed,
    versionLoaded,
    versionLoading,
    currentVersion,
    latestVersion,
    hasUpdate,
    buildType,
    versionCheckFailed,
    releaseInfo,
    backendModeEnabled,
    toggleMobileSidebar,
    setMobileOpen,
    showSuccess,
    showError,
    showInfo,
    showWarning,
    hideToast,
    fetchVersion,
    clearVersionCache,
    resetVersionState,
    fetchPublicSettings,
    initFromInjectedConfig,
  }
})
