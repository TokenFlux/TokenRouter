import { shallowMount, enableAutoUnmount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick, reactive } from 'vue'
import postcss from 'postcss'
import ts from 'typescript'
import {
  applyTokens,
  attribute,
  classes,
  cssRules,
  declarations,
  directive,
  nodes,
  parseScript,
  parseVue,
  readSource,
  variableInitializer,
} from '@/__tests__/helpers/sourceSyntax'
import AppSidebar from '../AppSidebar.vue'
import type { PluginUI } from '@/api/plugins.types'

// AppSidebar.spec.ts exercises navigation visibility, width selection, and
// scroll restoration using mounted sidebar instances. Styles and the parent
// layout are checked through parsed rules and template elements because jsdom
// does not compile Tailwind utilities or calculate responsive page geometry.

// state supplies independent navigation fixtures and inert settings fetches for each mounted sidebar.
const state = vi.hoisted(() => ({
  plugins: [] as PluginUI[], // Accepted plugin contribution fixtures.
  isAdmin: false, // Administrator navigation fixture switch.
  collapsed: false, // Sidebar width fixture switch.
  scrollTop: 0,
  permissions: [] as string[],
  backendMode: false,
  paymentEnabled: false,
  adminLinks: [] as { id: string; label: string; sort_order: number; visibility: string }[],
  settings: {} as Record<string, boolean>, // Public navigation feature flags.
  publicSettingsLoaded: true, // Whether public settings snapshot is loaded.
  closeMobile: vi.fn(), // Shared mobile-drawer close observation.
}))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
const route = reactive({ path: '/dashboard', fullPath: '/dashboard' })
const sidebarState = reactive({ adminNavOpen: false })

function navigate(path: string) {
  route.path = path
  route.fullPath = path
}
vi.mock('vue-router', () => ({ useRoute: () => route }))
vi.mock('@/stores/plugins', () => ({ usePluginsStore: () => ({ plugins: state.plugins }) }))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    sidebarCollapsed: state.collapsed,
    get adminNavOpen() {
      return sidebarState.adminNavOpen
    },
    set adminNavOpen(value: boolean) {
      sidebarState.adminNavOpen = value
    },
    mobileOpen: true,
    cachedPublicSettings: state.settings,
    // publicSettingsLoaded reports whether the fixture public settings have finished loading.
    get publicSettingsLoaded() {
      return state.publicSettingsLoaded
    },
    get sidebarScrollTop() {
      return state.scrollTop
    },
    set sidebarScrollTop(value: number) {
      state.scrollTop = value
    },
    backendModeEnabled: state.backendMode,
    setMobileOpen: state.closeMobile,
  }),
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    isAdmin: state.isAdmin,
    user: {
      role: state.isAdmin ? 'admin' : 'user',
      admin_access: { permissions: state.permissions },
    },
  }),
}))

vi.mock('@/stores/onboarding', () => ({
  useOnboardingStore: () => ({ isCurrentStep: () => false }),
}))

vi.mock('@/stores/adminSettings', () => ({
  useAdminSettingsStore: () => ({
    customMenuItems: state.adminLinks,
    paymentEnabled: state.paymentEnabled,
    opsMonitoringEnabled: false,
    fetch: vi.fn(),
  }),
}))
enableAutoUnmount(afterEach)
beforeEach(() => {
  state.plugins = []
  state.isAdmin = false
  state.collapsed = false
  sidebarState.adminNavOpen = false
  state.scrollTop = 0
  state.permissions = []
  state.backendMode = false
  state.paymentEnabled = false
  state.adminLinks = []
  navigate('/dashboard')
  state.settings = {}
  state.publicSettingsLoaded = true
  state.closeMobile.mockClear()
})

// Parsed production sources expose stylesheet ownership and parent layout structure to these assertions.
const sidebar = parseVue('components/layout/AppSidebar.vue')
const layout = parseVue('components/layout/AppLayout.vue')
const styles = postcss.parse(readSource('style.css'))

// Keep the real disclosure and its retained slot to exercise visibility and inert state.
function mountSidebar() {
  return shallowMount(AppSidebar, {
    attachTo: document.body,
    global: {
      renderStubDefaultSlot: true,
      stubs: {
        RouterLink: true,
        SidebarCreativeLink: false,
        Collapse: false,
        RetainedContent: false,
        transition: false,
      },
    },
  })
}

describe('AppSidebar layout controls', () => {
  // Selecting a different administrator page can unmount the current sidebar before
  // its route watcher runs. The click must close shared mobile state immediately.
  it('closes the mobile drawer when selecting the MCP management route', async () => {
    state.isAdmin = true
    navigate('/admin/dashboard')
    const wrapper = mountSidebar()
    await wrapper.get('[aria-controls="sidebar-admin"]').trigger('click')
    expect(state.closeMobile).not.toHaveBeenCalled()
    await wrapper.get('[to="/admin/mcp"]').trigger('click')
    expect(state.closeMobile).toHaveBeenCalledWith(false)
  })
  // Expanded and collapsed sidebars use the shared width tokens. The content
  // column references the corresponding margin tokens so the two widths agree.
  it.each([false, true])('uses shared widths when collapsed=%s', (collapsed) => {
    state.collapsed = collapsed
    const wrapper = mountSidebar()
    expect(wrapper.get('aside').classes()).toContain(
      collapsed ? 'w-[var(--sidebar-w-collapsed)]' : 'w-[var(--sidebar-w)]',
    )
    const column = layout.elements.find((element) => classes(element).includes('duration-layout'))!
    const binding = parseScript(`const binding = ${directive(column, 'bind', 'class')}`)
    expect(nodes(binding, ts.isStringLiteral).map((node) => node.text)).toEqual(
      expect.arrayContaining(['lg:ml-[var(--sidebar-w-collapsed)]', 'lg:ml-[var(--sidebar-w)]']),
    )
    expect(cssRules(styles, '.sidebar').flatMap((rule) => declarations(rule, 'width'))).toContain(
      'var(--sidebar-w)',
    )
    expect(
      sidebar.elements.some((element) =>
        ['toggleTheme', 'toggleSidebar'].includes(directive(element, 'on', 'click') ?? ''),
      ),
    ).toBe(false)
  })

  // Sidebar branding stays in the global header, where it shares the fixed
  // header layer. No sidebar element should introduce a decorative glow class.
  it('keeps branding and outer glows out of the sidebar', () => {
    expect(sidebar.elements.flatMap(classes)).not.toContain('sidebar-header')
    expect(sidebar.elements.flatMap(classes)).not.toContain('sidebar-brand')
    expect(sidebar.elements.flatMap(classes)).not.toContain('shadow-glow')
    const tags = layout.elements.map((element) => element.tag)
    expect(tags.indexOf('AppHeader')).toBeGreaterThanOrEqual(0)
    expect(tags.indexOf('AppSidebar')).toBeGreaterThan(tags.indexOf('AppHeader'))
  })

  // The mobile scrim begins below the fixed header, and content scrolls under
  // its higher layer. The overlay uses the shared fade transition's timing rules.
  it('keeps the mobile overlay and content below the header', () => {
    const overlay = sidebar.elements.find((element) =>
      classes(element).includes('z-sidebar-overlay'),
    )!
    expect(classes(overlay)).toEqual(
      expect.arrayContaining([
        'fixed',
        'inset-x-0',
        'bottom-0',
        'top-[var(--header-h)]',
        'bg-[var(--overlay-bg)]',
        'lg:hidden',
      ]),
    )
    expect(classes(overlay)).not.toContain('inset-0')
    const transition = sidebar.elements.find((element) => element.tag === 'MotionTransition')!
    expect(attribute(transition, 'name')).toBe('fade')
    expect(transition.children).toContain(overlay)
    const column = layout.elements.find((element) => classes(element).includes('duration-layout'))!
    expect(classes(column)).toEqual(
      expect.arrayContaining([
        'relative',
        'z-10',
        'flex',
        'min-w-0',
        'flex-col',
        'pt-[var(--header-h)]',
        'transition-[margin-left]',
      ]),
    )
    expect(layout.elements.flatMap(classes)).not.toContain('lg:z-50')
    const branches = nodes(variableInitializer(layout.script, 'columnClass'), ts.isIfStatement)
    const lockedBranch = branches.find((branch) =>
      nodes(branch.thenStatement, ts.isStringLiteral).some(
        (node) => node.text === 'h-full min-h-0',
      ),
    )
    expect(lockedBranch).toBeDefined()
    if (!lockedBranch || !ts.isBinaryExpression(lockedBranch.expression))
      throw new Error('Missing combined locked-height condition')
    expect(lockedBranch.expression.operatorToken.kind).toBe(ts.SyntaxKind.BarBarToken)
    expect(nodes(lockedBranch.expression, ts.isIdentifier).map((node) => node.text)).toEqual(
      expect.arrayContaining(['fullViewport', 'value', 'props', 'fitViewport']),
    )
    expect(nodes(lockedBranch.expression, ts.isStringLiteral).map((node) => node.text)).toContain(
      'all',
    )
    expect(
      cssRules(styles, '.fade-enter-active').flatMap((rule) => declarations(rule, 'transition')),
    ).toContain('opacity var(--motion-fast) var(--motion-ease)')
    expect(
      cssRules(styles, '.fade-leave-active').flatMap((rule) => declarations(rule, 'transition')),
    ).toContain('opacity var(--motion-exit) var(--motion-ease-exit)')
  })

  // Route changes remount navigation, so saved scroll position must reach the
  // real nav element. Unmounting records the user's latest offset for restoration.
  it('restores and saves the navigation scroll offset', async () => {
    state.scrollTop = 120
    const wrapper = mountSidebar()
    await nextTick()
    expect(wrapper.get('nav.sidebar-nav').element.scrollTop).toBe(120)
    wrapper.get('nav.sidebar-nav').element.scrollTop = 260
    wrapper.unmount()
    expect(state.scrollTop).toBe(260)
  })
})

describe('AppSidebar styling', () => {
  // Navigation labels use the semantic UI-chrome ink token in both themes. The light-only
  // compatibility bridge maps muted gray-500 text onto the secondary ink variable.
  it('uses semantic chrome ink labels and the light-only secondary ink bridge', () => {
    const tokens = cssRules(styles, '.sidebar-link').flatMap(applyTokens)
    expect(tokens).toEqual(expect.arrayContaining(['text-ink-ui']))
    // check-ui-allow: negative regression assertion checks retired token absence
    expect(tokens).not.toContain('text-primary-900/75')
    const lightBridgeColors: string[] = []
    styles.walkRules((rule) => {
      if (rule.selector.trim() === ':where(html:not(.dark)) .text-gray-500') {
        lightBridgeColors.push(...declarations(rule, 'color'))
      }
    })
    expect(lightBridgeColors).toContain('var(--ink-secondary)')
  })

  // Uploaded SVG icons may carry their own fills and strokes. Their wrapper
  // inherits currentColor while the nested SVG receives block layout without recoloring.
  it('keeps uploaded SVG colors intact', () => {
    expect(
      cssRules(sidebar.styles, '.sidebar-svg-icon').flatMap((rule) => declarations(rule, 'color')),
    ).toEqual(['currentColor'])
    expect(
      cssRules(sidebar.styles, '.sidebar-svg-icon :deep(svg)').flatMap((rule) =>
        declarations(rule, 'display'),
      ),
    ).toEqual(['block'])
    const overrides: string[] = []
    sidebar.styles.walkDecls(/^(fill|stroke)$/, (declaration) => {
      overrides.push(declaration.value)
    })
    expect(overrides).toEqual([])
  })
})

describe('AppSidebar navigation', () => {
  it.each([false, true])(
    'places a single studio shortcut above all groups for admin=%s',
    async (isAdmin) => {
      state.isAdmin = isAdmin
      const wrapper = mountSidebar()
      const nav = wrapper.get('nav')
      expect(nav.element.firstElementChild?.getAttribute('to')).toBe('/creative')
      expect(nav.findAll('[to="/creative"]')).toHaveLength(1)
      const studio = nav.get('[to="/creative"]')
      expect(studio.get('icon-stub').attributes('name')).toBe('creative')
      await studio.trigger('click')
      expect(state.closeMobile).toHaveBeenCalledWith(false)
    },
  )

  it('starts with the first available group when the studio is disabled', () => {
    state.settings.creative_enabled = false
    const wrapper = mountSidebar()
    expect(wrapper.find('[to="/creative"]').exists()).toBe(false)
    expect(wrapper.get('nav').element.firstElementChild?.getAttribute('role')).toBe('group')
  })

  it('places management directly after the personal group in the scrolling menu', () => {
    state.isAdmin = true
    const wrapper = mountSidebar()
    const groups = wrapper.findAll('[role="group"]')
    expect(groups.map((group) => group.attributes('aria-label'))).toEqual([
      'nav.myAccount',
      'nav.admin',
    ])
    expect(groups[1].classes()).not.toContain('sticky')
    expect(groups[1].classes()).not.toContain('mt-auto')
  })

  it('keeps personal links visible when toggling all management sections together', async () => {
    state.isAdmin = true
    state.paymentEnabled = true
    state.settings.affiliate_enabled = true
    navigate('/admin/dashboard')
    const wrapper = mountSidebar()
    const toggle = wrapper.get('[aria-controls="sidebar-admin"]')
    expect(wrapper.findAll('button')).toHaveLength(1)
    expect(toggle.attributes('aria-expanded')).toBe('false')
    expect(toggle.classes()).toContain('sidebar-link-active')
    expect(wrapper.get('#sidebar-admin').isVisible()).toBe(false)
    expect(wrapper.get('#sidebar-admin').attributes('aria-hidden')).toBe('true')
    expect(wrapper.get('[to="/creative"]').isVisible()).toBe(true)
    expect(wrapper.get('[to="/keys"]').isVisible()).toBe(true)
    await toggle.trigger('click')
    expect(toggle.attributes('aria-expanded')).toBe('true')
    expect(toggle.classes()).not.toContain('sidebar-link-active')
    expect(wrapper.get('[to="/admin/dashboard"]').classes()).toContain('sidebar-link-active')
    expect(wrapper.findAll('h2').map((heading) => heading.text())).toEqual([
      'nav.sections.workspace',
      'nav.sections.billing',
      'nav.sections.personal',
      'nav.sections.overview',
      'nav.sections.gateway',
      'nav.sections.access',
      'nav.sections.payments',
      'nav.sections.marketing',
      'nav.affiliateManagement',
      'nav.sections.system',
    ])
    for (const link of wrapper.findAll('router-link-stub')) expect(link.isVisible()).toBe(true)
    expect(wrapper.get('[to="/admin/settings"]').isVisible()).toBe(true)
    await toggle.trigger('click')
    expect(wrapper.get('[to="/admin/settings"]').isVisible()).toBe(false)
    expect(wrapper.get('[to="/keys"]').isVisible()).toBe(true)
  })

  it('keeps the chosen management visibility when navigating between layouts', async () => {
    state.isAdmin = true
    const first = mountSidebar()
    await first.get('[aria-controls="sidebar-admin"]').trigger('click')
    first.unmount()
    navigate('/admin/providers')
    const second = mountSidebar()
    expect(second.get('[to="/admin/providers"]').isVisible()).toBe(true)
    await second.get('[aria-controls="sidebar-admin"]').trigger('click')
    second.unmount()
    navigate('/dashboard')
    expect(mountSidebar().get('#sidebar-admin').isVisible()).toBe(false)
  })

  it('reveals a hidden admin onboarding target without folding personal links', async () => {
    state.isAdmin = true
    const wrapper = mountSidebar()
    const groups = wrapper.get('#sidebar-group-manage')
    expect(groups.isVisible()).toBe(false)
    await groups.trigger('onboarding-reveal')
    expect(groups.isVisible()).toBe(true)
    expect(wrapper.get('[data-tour="sidebar-my-keys"]').isVisible()).toBe(true)
  })

  it('highlights only the most specific destination when several paths match', async () => {
    state.isAdmin = true
    state.paymentEnabled = true
    navigate('/admin/orders/plans')
    const wrapper = mountSidebar()
    await wrapper.get('[aria-controls="sidebar-admin"]').trigger('click')
    expect(wrapper.findAll('.sidebar-link-active').map((link) => link.attributes('to'))).toEqual([
      '/admin/orders/plans',
    ])
    navigate('/admin/plugins/sources')
    await nextTick()
    expect(wrapper.get('.sidebar-link-active').attributes('to')).toBe('/admin/plugins')
    navigate('/dashboard')
    await nextTick()
    expect(wrapper.get('.sidebar-link-active').attributes('to')).toBe('/dashboard')
  })

  it('removes empty sections and inaccessible siblings in backend mode for staff', async () => {
    state.permissions = ['payment.plans.list', 'providers.list']
    state.backendMode = true
    state.settings.payment_enabled = true
    const wrapper = mountSidebar()
    expect(wrapper.get('#sidebar-admin').isVisible()).toBe(false)
    await wrapper.get('[aria-controls="sidebar-admin"]').trigger('click')
    expect(wrapper.get('[to="/admin/orders/plans"]').isVisible()).toBe(true)
    expect(wrapper.findAll('section').map((section) => section.attributes('aria-label'))).toEqual([
      'nav.sections.gateway',
      'nav.sections.payments',
    ])
    expect(wrapper.findAll('[to]').map((link) => link.attributes('to'))).toEqual([
      '/admin/providers',
      '/admin/orders/plans',
    ])
  })

  it('keeps custom pages in their own area and orders extensions by configuration', async () => {
    state.isAdmin = true
    state.adminLinks = [
      { id: 'b', label: 'B', sort_order: 2, visibility: 'admin' },
      { id: 'a', label: 'A', sort_order: 1, visibility: 'admin' },
    ]
    navigate('/custom/b')
    const wrapper = mountSidebar()
    expect(wrapper.get('[to="/custom/b"]').isVisible()).toBe(false)
    await wrapper.get('[aria-controls="sidebar-admin"]').trigger('click')
    expect(
      wrapper
        .get('[aria-label="nav.admin"] [aria-label="common.more"] [to="/custom/b"]')
        .isVisible(),
    ).toBe(true)
    expect(wrapper.findAll('[to^="/custom/"]').map((link) => link.attributes('to'))).toEqual([
      '/custom/a',
      '/custom/b',
    ])
    expect(wrapper.get('.sidebar-link-active').attributes('to')).toBe('/custom/b')
  })

  it('keeps personal links directly accessible and omits empty extensions', () => {
    const wrapper = mountSidebar()
    expect(wrapper.find('button').exists()).toBe(false)
    expect(wrapper.findAll('section').map((section) => section.attributes('aria-label'))).toEqual([
      'nav.sections.workspace',
      'nav.sections.billing',
      'nav.sections.personal',
    ])
  })

  it('places the personal dashboard before models for administrators', () => {
    state.isAdmin = true
    const paths = mountSidebar()
      .findAll('router-link-stub')
      .map((link) => link.attributes('to'))
    expect(paths.indexOf('/dashboard')).toBeGreaterThanOrEqual(0)
    expect(paths.indexOf('/models')).toBeGreaterThan(paths.indexOf('/dashboard'))
  })

  // Team visibility uses the public switch for both ordinary and administrator
  // entries. Missing settings retain team access, while an explicit false hides it.
  it.each([undefined, false, true])('applies team_enabled=%s to both menus', (flag) => {
    if (flag !== undefined) state.settings.team_enabled = flag
    state.isAdmin = true
    const paths = mountSidebar()
      .findAll('router-link-stub')
      .map((link) => link.attributes('to'))
    expect(paths.includes('/team')).toBe(flag !== false)
    expect(paths.includes('/admin/teams')).toBe(flag !== false)
    state.isAdmin = false
    expect(
      mountSidebar()
        .findAll('router-link-stub')
        .some((link) => link.attributes('to') === '/team'),
    ).toBe(flag !== false)
  })

  // User and administrator personal menus share distinct icons for common routes.
  // Enabling affiliate access makes all four entries available for rendered inspection.
  it.each([false, true])('uses distinct personal icons for admin=%s', (isAdmin) => {
    state.isAdmin = isAdmin
    state.settings.affiliate_enabled = true
    const wrapper = mountSidebar()
    for (const [path, icon] of [
      ['/usage-ranking', 'ranking'],
      ['/usage', 'chart'],
      ['/team', 'users'],
      ['/affiliate', 'affiliate'],
    ]) {
      const link = wrapper
        .findAll('router-link-stub')
        .find((item) => item.attributes('to') === path)!
      expect(link.get('icon-stub').attributes('name')).toBe(icon)
    }
  })

  // Risk-control navigation follows its independent public feature flag. An
  // administrator sees the entry exactly when that flag is explicitly enabled.
  it.each([false, true])('gates risk control when enabled=%s', (enabled) => {
    state.isAdmin = true
    state.settings.risk_control_enabled = enabled
    expect(
      mountSidebar()
        .findAll('router-link-stub')
        .some((link) => link.attributes('to') === '/admin/risk-control'),
    ).toBe(enabled)
  })

  // Before public settings finish loading, resolveFeatureEnabled applies each flag's
  // explicit default instead of reading unloaded snapshot values.
  it('applies fail-open and fail-close defaults while public settings are unloaded', () => {
    state.isAdmin = true
    state.publicSettingsLoaded = false
    state.settings = {
      team_enabled: false,
      creative_enabled: false,
      usage_ranking_enabled: false,
      payment_enabled: true,
      affiliate_enabled: true,
      risk_control_enabled: true,
    }
    const paths = mountSidebar()
      .findAll('router-link-stub')
      .map((link) => link.attributes('to'))
    expect(paths).toContain('/team')
    expect(paths).toContain('/creative')
    expect(paths).toContain('/usage-ranking')
    expect(paths).not.toContain('/purchase')
    expect(paths).not.toContain('/orders')
    expect(paths).not.toContain('/affiliate')
    expect(paths).not.toContain('/admin/risk-control')
  })
})

// Different plugins declare tied priorities and both user and administrator menus.
// The sidebar preserves audience boundaries and stable plugin identity ordering in the ordinary user section.
it('filters and orders accepted plugin menu contributions', () => {
  state.plugins = ['test.zeta', 'test.alpha'].map((id): PluginUI => ({
    id,
    version: '1.0.0',
    name: id,
    script: { url: '/asset', integrity: 'hash' },
    styles: [],
    pages: [],
    menus: [
      {
        page: 'home',
        audience: 'user',
        route: `/ext/${id}`,
        label: id,
        order: 10,
        icon_svg: '<svg onload="alert(1)"><path /></svg>',
      },
      {
        page: 'admin',
        audience: 'admin',
        route: `/admin/ext/${id}`,
        label: 'Admin only',
        order: 0,
        icon_svg: '',
      },
    ],
  }))
  const wrapper = mountSidebar()
  expect(wrapper.get('[aria-label="common.more"] h2').text()).toBe('common.more')
  const links = wrapper.findAll('[to]').map((link) => link.attributes('to'))
  expect(links.indexOf('/ext/test.alpha')).toBeLessThan(links.indexOf('/ext/test.zeta'))
  expect(links).not.toContain('/admin/ext/test.alpha')
  expect(wrapper.html()).not.toContain('onload=')
})
