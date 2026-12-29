import { enableAutoUnmount, flushPromises, RouterLinkStub, shallowMount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { createI18n } from 'vue-i18n'
import { routeLocationKey } from 'vue-router'
import zh from '@/i18n/locales/zh'
import { useAppStore } from '@/stores/app'
import HomeView from '../HomeView.vue'

// HomeView.spec.ts checks how public settings control the homepage model section.

enableAutoUnmount(afterEach)

// A nonempty catalog can populate both the independent model count and featured cards.
vi.mock('@/api/marketplace', () => ({
  getMarketplaceModels: async () => [
    { id: 1, name: 'OpenAI', models: [{ id: 'gpt-4o', display_name: 'GPT-4o' }] },
  ],
  getMarketplaceStats: async () => ({ today_tokens: 0, total_tokens: 0, total_users: 0 }),
}))

describe('Homepage model section', () => {
  // Visitors should see the section only while the administrator has selected models.
  it('stays hidden during loading and after clearing the featured list', async () => {
    const pinia = createPinia()
    const app = useAppStore(pinia)
    app.$patch({ publicSettingsLoaded: true, cachedPublicSettings: {} })
    const wrapper = shallowMount(HomeView, {
      global: {
        plugins: [pinia, createI18n({ legacy: false, locale: 'zh', messages: { zh } })],
        provide: { [routeLocationKey]: { path: '/' } },
        stubs: { RouterLink: RouterLinkStub },
      },
    })

    expect(wrapper.find('[data-loading-skeleton]').exists()).toBe(false)
    await flushPromises()
    expect(wrapper.text()).not.toContain(zh.home.providers.title)
    expect(wrapper.text()).toContain(zh.home.exploreMarketplace)

    app.$patch({ cachedPublicSettings: { home_featured_models: ['gpt-4o'] } })
    await nextTick()
    expect(wrapper.text()).toContain(zh.home.providers.title)
    expect(wrapper.text()).toContain(zh.home.viewAll)
    expect(wrapper.text()).toContain('GPT-4o')

    app.$patch({ cachedPublicSettings: { home_featured_models: [] } })
    await nextTick()
    expect(wrapper.text()).not.toContain(zh.home.providers.title)
    expect(wrapper.text()).not.toContain(zh.home.viewAll)
    expect(wrapper.text()).not.toContain('GPT-4o')
  })
})
