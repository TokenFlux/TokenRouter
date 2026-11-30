<template>
  <div
    class="ba-theme-shell relative flex min-h-screen items-center justify-center overflow-hidden p-4"
  >
    <!-- Background -->
    <div class="ba-theme-backdrop pointer-events-none fixed inset-0"></div>
    <AuthBackground />

    <!-- Content Container -->
    <div v-content-reveal="motionRoute?.path" class="relative z-10 w-full max-w-md">
      <!-- Logo/Brand -->
      <div class="mb-8 text-center">
        <!-- Custom Logo or Default Logo -->
        <template v-if="brandReady">
          <div
            class="mb-4 inline-flex h-16 w-16 items-center justify-center overflow-hidden rounded-surface shadow-lg shadow-primary-500/30"
          >
            <img
              :src="siteLogo || '/logo.svg'"
              alt="Logo"
              width="64"
              height="64"
              class="h-full w-full object-contain"
            />
          </div>
          <!-- Brand headings use the shared page-title colors in light and dark themes. -->
          <h1 class="page-title">
            {{ siteName }}
          </h1>
          <p v-if="siteSubtitle" class="mt-2 text-sm text-gray-500 dark:text-dark-400">
            {{ siteSubtitle }}
          </p>
        </template>
        <!-- Reserve the brand block's exact wrapped footprint before public settings settle so centered forms do not shift across viewports. -->
        <div
          v-else
          aria-hidden="true"
          data-testid="auth-brand-placeholder"
          class="invisible pointer-events-none select-none"
        >
          <div class="mb-4 inline-flex h-16 w-16"></div>
          <div class="page-title">
            {{ siteName }}
          </div>
          <p v-if="siteSubtitle" class="mt-2 text-sm">
            {{ siteSubtitle }}
          </p>
        </div>
      </div>

      <!-- Card Container -->
      <div class="card-glass rounded-surface p-8 shadow-glass">
        <slot />
      </div>

      <!-- Footer Links -->
      <div class="mt-6 text-center text-sm">
        <slot name="footer" />
      </div>

      <!-- Copyright -->
      <div class="mt-8 text-center text-xs text-gray-400 dark:text-dark-500">
        &copy; {{ currentYear }} {{ siteName }}. {{ t('common.rightsReserved') }}
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { vContentReveal } from '@/directives/contentReveal'
import { useRoute as useMotionRoute } from 'vue-router'
import { computed, onMounted, ref, watch } from 'vue'
import AuthBackground from '@/components/auth/AuthBackground.vue'
import { useAppStore } from '@/stores'
import { sanitizeUrl } from '@/utils/url'

// AuthLayout.vue frames authentication forms with site branding, a background, and
// footer slots. Public settings determine the displayed name, sanitized logo, and
// optional subtitle override, while mounting requests settings so the branding can
// appear when available.

// t supplies authentication layout translations using the installed application locale;
// form content and footer links arrive through the component slots.
const { t } = useI18n()

// motionRoute supplies the path used to reveal authentication content again when
// navigation changes between pages that share this layout.
const motionRoute = useMotionRoute()

// appStore supplies cached public branding and its loading status, allowing the layout
// to render branding after settings have been obtained.
const appStore = useAppStore()

// Branding values use configured public settings; the logo passes URL sanitization and
// the subtitle honors an explicit empty override when one is present.
const siteName = computed(() => appStore.siteName || 'TokenRouter')
const siteLogo = computed(() =>
  sanitizeUrl(appStore.siteLogo || '', { allowRelative: true, allowDataUrl: true }),
)
const siteSubtitle = computed(() =>
  appStore.cachedPublicSettings?.site_text_overrides?.includes('site_subtitle')
    ? appStore.cachedPublicSettings.site_subtitle || ''
    : t('home.heroDescription'),
)
// settingsLoadFailed marks a completed settings fetch that produced no configuration so
// the layout falls back to default branding instead of keeping its invisible placeholder.
const settingsLoadFailed = ref(false)
const brandReady = computed(() => appStore.publicSettingsLoaded || settingsLoadFailed.value)

watch(
  () => appStore.publicSettingsLoading,
  (loading, wasLoading) => {
    if (loading) {
      settingsLoadFailed.value = false
      return
    }
    if (wasLoading && !appStore.publicSettingsLoaded) {
      // Fall back to default brand display when an active store settings request settles without publishing settings.
      settingsLoadFailed.value = true
    }
  },
)

// currentYear evaluates the local calendar year when the computed value is first read
// for the copyright line; it has no reactive clock source.
const currentYear = computed(() => new Date().getFullYear())

// Request public settings on mount so custom branding appears on success, or fall back
// to default branding when the settings request settles without loading configuration.
onMounted(async () => {
  if (appStore.publicSettingsLoaded) return
  try {
    const result = await appStore.fetchPublicSettings()
    if (result === null && !appStore.publicSettingsLoaded && !appStore.publicSettingsLoading) {
      // Reveal default TokenRouter branding when public settings fail to load so the header never stays blank.
      settingsLoadFailed.value = true
    }
  } catch {
    if (!appStore.publicSettingsLoaded && !appStore.publicSettingsLoading) {
      // Reveal default TokenRouter branding when settings retrieval throws before store state marks configuration loaded.
      settingsLoadFailed.value = true
    }
  }
})
</script>
