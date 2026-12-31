<template>
  <aside
    class="sidebar"
    :class="[
      sidebarCollapsed ? 'w-[var(--sidebar-w-collapsed)]' : 'w-[var(--sidebar-w)]',
      { '-translate-x-full lg:translate-x-0': !mobileOpen },
    ]"
  >
    <nav ref="sidebarNavRef" class="sidebar-nav scrollbar-hide">
      <router-link
        v-if="creative"
        :to="creative.path"
        class="btn mb-4 w-full bg-ink text-surface-canvas hover:bg-ink/90"
        :aria-label="creative.label"
        :title="sidebarCollapsed ? creative.label : undefined"
        @click="handleMenuItemClick(creative.path)"
      >
        <Icon :name="creative.icon" size="sm" class="shrink-0" />
        <span v-if="!sidebarCollapsed">{{ creative.label }}</span>
      </router-link>

      <div
        v-for="(area, index) in sidebarAreas"
        :key="area.id"
        role="group"
        :aria-label="area.label"
        @onboarding-reveal="showTourTarget($event, area.id === 'admin')"
      >
        <div
          v-if="index && !sidebarCollapsed"
          class="mx-4 my-4 border-t border-black/6 dark:border-dark-700"
        ></div>
        <button
          v-if="area.id === 'admin'"
          type="button"
          class="sidebar-link w-full"
          :class="{
            'sidebar-link-active': !appStore.adminNavOpen && active?.area === area.id,
            'sidebar-link-collapsed': sidebarCollapsed,
          }"
          :aria-expanded="appStore.adminNavOpen"
          aria-controls="sidebar-admin"
          :aria-label="area.label"
          :title="sidebarCollapsed ? area.label : undefined"
          @click="appStore.adminNavOpen = !appStore.adminNavOpen"
        >
          <Icon name="shield" size="md" class="shrink-0" />
          <template v-if="!sidebarCollapsed">
            <span>{{ area.label }}</span>
            <Icon
              name="chevronRight"
              size="sm"
              :animate-on-hover="false"
              class="ml-auto shrink-0 transition-transform duration-normal"
              :class="{ 'rotate-90': appStore.adminNavOpen }"
            />
          </template>
        </button>
        <Collapse :id="`sidebar-${area.id}`" :open="area.id === 'account' || appStore.adminNavOpen">
          <div class="space-y-4" :class="{ 'pt-4': area.id === 'admin' }">
            <section v-for="section in area.sections" :key="section.id" :aria-label="section.label">
              <h2 v-if="!sidebarCollapsed" class="sidebar-section-title mb-1">{{
                section.label
              }}</h2>
              <div v-else class="mx-3 mb-2 border-t border-black/6 dark:border-dark-700"></div>
              <router-link
                v-for="item in section.items"
                :key="item.path"
                :to="item.path"
                class="sidebar-link pl-6 pr-2"
                :class="{
                  'sidebar-link-active':
                    active?.path === item.path && (area.id === 'account' || appStore.adminNavOpen),
                  'sidebar-link-collapsed': sidebarCollapsed,
                }"
                :title="sidebarCollapsed ? item.label : undefined"
                :id="tourTargets[item.path]?.id"
                :data-tour="tourTargets[item.path]?.name"
                @click="handleMenuItemClick(item.path)"
              >
                <span
                  v-if="item.iconSvg"
                  class="flex-shrink-0 sidebar-svg-icon"
                  v-html="sanitizeSvg(item.iconSvg)"
                ></span>
                <Icon v-else :name="item.icon ?? 'home'" size="md" class="flex-shrink-0" />
                <span
                  class="sidebar-label"
                  :class="{ 'sidebar-label-collapsed': sidebarCollapsed }"
                >
                  {{ item.label }}
                </span>
              </router-link>
            </section>
          </div>
        </Collapse>
      </div>
    </nav>
  </aside>

  <MotionTransition name="fade">
    <div
      v-if="mobileOpen"
      class="mobile-overlay fixed inset-x-0 bottom-0 top-[var(--header-h)] z-sidebar-overlay bg-[var(--overlay-bg)] lg:hidden"
      @click="appStore.setMobileOpen(false)"
    ></div>
  </MotionTransition>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import Collapse from '@/components/common/Collapse.vue'
import MotionTransition from '@/components/common/MotionTransition.vue'
import Icon from '@/components/icons/Icon.vue'
import { MEDIA_MIN_LG } from '@/constants/layout'
import { useAdminSettingsStore } from '@/stores/adminSettings'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { useOnboardingStore } from '@/stores/onboarding'
import { sanitizeSvg } from '@/utils/sanitize'
import { useNavigationItems } from './navigationItems'

// AppSidebar.vue groups all authorized management links under one disclosure.
// Its state survives page changes while personal sections remain visible.
const route = useRoute()
const appStore = useAppStore()
const authStore = useAuthStore()
const onboardingStore = useOnboardingStore()
const adminSettingsStore = useAdminSettingsStore()
const { areas, creative } = useNavigationItems()
// Search prioritizes management pages. The sidebar puts personal links first.
const sidebarAreas = computed(() =>
  [...areas.value].sort((a, b) => Number(a.id === 'admin') - Number(b.id === 'admin')),
)
const sidebarCollapsed = computed(() => appStore.sidebarCollapsed)
const mobileOpen = computed(() => appStore.mobileOpen)
const sidebarNavRef = ref<HTMLElement | null>(null)

// Prefer the deepest matching destination. For instance, plans live under the
// orders URL but must never also highlight the orders list.
const active = computed(() => {
  let match: { area: string; path: string } | undefined
  for (const area of areas.value) {
    for (const section of area.sections) {
      for (const { path } of section.items) {
        if (route.path === path) return { area: area.id, path }
        if (route.path.startsWith(path + '/') && path.length > (match?.path.length ?? 0)) {
          match = { area: area.id, path }
        }
      }
    }
  }
  return match
})

async function showTourTarget(event: Event, admin: boolean) {
  if (admin) appStore.adminNavOpen = true
  if (window.matchMedia?.(MEDIA_MIN_LG).matches === false) appStore.setMobileOpen(true)
  await nextTick()
  if (event.target instanceof HTMLElement) event.target.scrollIntoView?.({ block: 'nearest' })
}

const tourTargets: Record<string, { id?: string; name?: string }> = {
  '/admin/groups': { id: 'sidebar-group-manage' },
  '/admin/providers': { id: 'sidebar-channel-manage' },
  '/admin/redeem': { id: 'sidebar-wallet' },
  '/keys': { name: 'sidebar-my-keys' },
  '/usage': { name: 'sidebar-usage' },
}

function handleMenuItemClick(path: string) {
  // Selecting even the current page must dismiss the drawer before a possible remount.
  if (mobileOpen.value) appStore.setMobileOpen(false)
  const target = tourTargets[path]
  if (!target) return
  const selector = target.id ? `#${target.id}` : `[data-tour="${target.name}"]`
  if (onboardingStore.isCurrentStep(selector)) onboardingStore.nextStep(500)
}

watch(
  () => route.fullPath,
  () => {
    if (mobileOpen.value) appStore.setMobileOpen(false)
  },
)
watch(
  () => authStore.isAdmin,
  (isAdmin) => {
    if (isAdmin) void adminSettingsStore.fetch()
  },
  { immediate: true },
)

// Keep the saved position on remount unless the active page is outside the
// visible part of the list, for example after a jump from global search.
function showActiveLink() {
  sidebarNavRef.value
    ?.querySelector<HTMLElement>('.sidebar-link-active')
    ?.scrollIntoView?.({ block: 'nearest' })
}

watch(() => active.value?.path, showActiveLink, { flush: 'post' })
onMounted(() => {
  if (sidebarNavRef.value) sidebarNavRef.value.scrollTop = appStore.sidebarScrollTop
  showActiveLink()
})
onBeforeUnmount(() => {
  if (sidebarNavRef.value) appStore.sidebarScrollTop = sidebarNavRef.value.scrollTop
})
</script>

<style scoped>
.sidebar-link-collapsed {
  gap: 0;
  justify-content: center;
  padding-inline: 0;
}

.sidebar-label {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  transition:
    max-width var(--motion-layout) var(--motion-ease),
    opacity var(--motion-fast) var(--motion-ease);
  max-width: 12rem;
}

.sidebar-label-collapsed {
  max-width: 0;
  opacity: 0;
}

.sidebar-svg-icon {
  width: 1.125rem;
  height: 1.125rem;
  color: currentColor;
}

.sidebar-svg-icon :deep(svg) {
  display: block;
  width: 100%;
  height: 100%;
}
</style>
