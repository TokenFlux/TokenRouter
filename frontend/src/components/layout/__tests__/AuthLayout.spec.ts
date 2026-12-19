import { reactive } from 'vue'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { classes, cssRules, declarations, parseVue } from '@/__tests__/helpers/sourceSyntax'
import AuthLayout from '../AuthLayout.vue'

// AuthLayout.spec.ts checks viewport-anchored background positioning and brand-header
// space reservation on authentication pages. Source stylesheet checks confirm fixed
// stage containment and block-level SVG sizing, while mounted component assertions
// verify that branding arrival preserves vertical placeholder geometry.

// appState supplies mutable public branding and loading state shared by mounted AuthLayout instances.
const appState = reactive({
  siteName: 'TokenRouter',
  siteLogo: '',
  cachedPublicSettings: null as null | {
    site_subtitle?: string // Optional configured brand subtitle text.
    site_text_overrides?: string[] // Explicit site text override field names.
  },
  publicSettingsLoaded: false,
  publicSettingsLoading: false,
  fetchPublicSettings: vi.fn(),
})

vi.mock('vue-router', () => ({
  useRoute: () => ({ path: '/login', query: {} }),
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key,
  }),
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => appState,
}))

enableAutoUnmount(afterEach)

describe('AuthLayout and AuthBackground CLS protection', () => {
  afterEach(() => {
    appState.publicSettingsLoaded = false
    appState.publicSettingsLoading = false
    appState.cachedPublicSettings = null
    appState.fetchPublicSettings.mockReset()
  })

  // AuthBackground anchors to the viewport with fixed positioning and isolates its
  // 3840x2160 Lottie stage so form height changes or async SVG insertion cannot shift it.
  it('anchors AuthBackground to the viewport and sizes injected SVG as a contained block', () => {
    const { elements, styles } = parseVue('components/auth/AuthBackground.vue')
    expect(classes(elements[0])).toEqual(expect.arrayContaining(['fixed', 'inset-0']))
    expect(classes(elements[1])).toEqual(
      expect.arrayContaining(['auth-bg-stage', 'h-[2160px]', 'w-[3840px]']),
    )

    const stageRules = cssRules(styles, '.auth-bg-stage')
    expect(stageRules.flatMap((rule) => declarations(rule, 'contain'))).toEqual([
      'layout paint style',
    ])

    const svgRules = cssRules(styles, '.auth-bg-stage :deep(svg)')
    expect(svgRules.flatMap((rule) => declarations(rule, 'display'))).toEqual(['block'])
    expect(svgRules.flatMap((rule) => declarations(rule, 'width'))).toEqual(['100%'])
    expect(svgRules.flatMap((rule) => declarations(rule, 'height'))).toEqual(['100%'])
  })

  // Before public settings finish loading, AuthLayout renders an invisible aria-hidden
  // placeholder using the active title and subtitle typography, then swaps in real branding.
  it('reserves brand header footprint before public settings arrive and swaps to real branding', async () => {
    const wrapper = mount(AuthLayout, {
      slots: {
        default: '<div data-test="auth-form">Sign in</div>',
      },
      global: {
        stubs: {
          AuthBackground: { template: '<div data-test="auth-bg" />' },
        },
      },
    })

    expect(appState.fetchPublicSettings).toHaveBeenCalledOnce()
    expect(wrapper.find('h1').exists()).toBe(false)
    const placeholder = wrapper.get('[data-testid="auth-brand-placeholder"]')
    expect(placeholder.attributes('aria-hidden')).toBe('true')
    expect(placeholder.classes()).toContain('invisible')
    expect(placeholder.find('.h-16.w-16').exists()).toBe(true)
    expect(placeholder.get('.page-title').text()).toBe('TokenRouter')
    expect(placeholder.get('p').text()).toBe('home.heroDescription')

    appState.publicSettingsLoaded = true
    await wrapper.vm.$nextTick()

    expect(wrapper.find('[data-testid="auth-brand-placeholder"]').exists()).toBe(false)
    expect(wrapper.get('h1.page-title').text()).toBe('TokenRouter')
    expect(wrapper.get('img').attributes('width')).toBe('64')
    expect(wrapper.get('img').attributes('height')).toBe('64')
  })

  // When public settings fail to load without injected configuration, AuthLayout exits its
  // loading placeholder and renders default branding; an explicit empty subtitle override
  // omits the subtitle paragraph completely instead of keeping a dead row.
  it('falls back to default branding on settings failure and omits disabled empty subtitles', async () => {
    appState.fetchPublicSettings.mockResolvedValueOnce(null)

    const wrapper = mount(AuthLayout, {
      slots: {
        default: '<div data-test="auth-form">Sign in</div>',
      },
      global: {
        stubs: {
          AuthBackground: { template: '<div data-test="auth-bg" />' },
        },
      },
    })
    await Promise.resolve()
    await wrapper.vm.$nextTick()

    expect(wrapper.find('[data-testid="auth-brand-placeholder"]').exists()).toBe(false)
    expect(wrapper.get('h1.page-title').text()).toBe('TokenRouter')
    expect(wrapper.get('img').attributes('src')).toBe('/logo.svg')
    expect(wrapper.find('p').text()).toBe('home.heroDescription')

    appState.cachedPublicSettings = {
      site_text_overrides: ['site_subtitle'],
      site_subtitle: '',
    }
    appState.publicSettingsLoaded = true
    await wrapper.vm.$nextTick()

    expect(wrapper.find('p').exists()).toBe(false)
  })
})
