import { describe, expect, it } from 'vitest'
import postcss from 'postcss'
import tailwindConfig from '../../tailwind.config.js'
import {
  applyTokens,
  attribute,
  classes,
  cssRules,
  declarations,
  parseVue,
  readSource,
} from './helpers/sourceSyntax'

// surfaceTheme.spec.ts verifies the unified light and dark surface, neutral ink,
// border-calibration, link-underline, and empty-state contracts across Tailwind
// configuration, global and secondary stylesheets, and plugin variables. It enforces
// single declarations for every semantic surface and ink tier, preserves fixed brand
// tokens, and prevents regression of the retired dark-950 shade and high-specificity
// legacy overrides.

// parsedStyle retains the parsed global stylesheet so rule assertions read exact
// declarations and Tailwind apply tokens without fragile string matching.
const parsedStyle = postcss.parse(readSource('style.css'))
const rootRules = cssRules(parsedStyle, ':root')
const darkRules = cssRules(parsedStyle, 'html.dark')

// SURFACE_TIERS pairs Tailwind surface keys with their root CSS channel variables
// and expected channel values or aliases for both light and dark themes.
const SURFACE_TIERS = [
  ['canvas', '--surface-canvas-rgb', '--surface-canvas', '252 252 254', '10 10 11'],
  ['DEFAULT', '--surface-base-rgb', '--surface-base', '255 255 255', '15 15 16'],
  ['subtle', '--surface-subtle-rgb', '--surface-subtle', '250 250 250', '19 19 21'],
  ['hover', '--surface-hover-rgb', '--surface-hover', '244 244 245', '23 23 26'],
  ['strong', '--surface-strong-rgb', '--surface-strong', '228 228 231', '39 39 42'],
  [
    'badge',
    '--surface-badge-rgb',
    '--surface-badge',
    'var(--surface-hover-rgb)',
    'var(--surface-strong-rgb)',
  ],
  ['inverse', '--surface-inverse-rgb', '--surface-inverse', '24 24 27', '15 15 16'],
  ['selected', '--surface-selected-rgb', '--surface-selected', '245 251 255', '14 31 35'],
] as const

// INK_TIERS pairs Tailwind semantic ink keys with their root CSS channel variables
// and exact RGB triplets for light and dark themes.
const INK_TIERS = [
  ['DEFAULT', '--ink-primary-rgb', '--ink-primary', '24 24 27', '250 250 250'],
  ['ui', '--ink-ui-rgb', '--ink-ui', '63 63 70', '222 224 226'],
  ['secondary', '--ink-secondary-rgb', '--ink-secondary', '91 91 100', '161 161 170'],
  ['muted', '--ink-muted-rgb', '--ink-muted', '111 111 120', '139 139 148'],
] as const

describe('surface theme', () => {
  // Tailwind surface utilities must resolve through CSS RGB channel variables so
  // alpha modifiers and theme switching share one source of truth in style.css.
  it.each(SURFACE_TIERS)(
    'maps Tailwind surface.%s to %s with alpha-modifier support',
    (tailwindKey, rgbVar) => {
      expect(tailwindConfig.theme.extend.colors.surface[tailwindKey]).toBe(
        `rgb(var(${rgbVar}) / <alpha-value>)`,
      )
    },
  )

  // Every semantic surface tier must be defined once in :root and overridden once
  // in html.dark, keeping static inset fills quieter than interactive hover fills.
  it.each(SURFACE_TIERS)(
    'defines %s RGB channels and opaque color variable exactly once per theme',
    (_tailwindKey, rgbVar, colorVar, lightRgb, darkRgb) => {
      expect(rootRules.flatMap((rule) => declarations(rule, rgbVar))).toEqual([lightRgb])
      expect(darkRules.flatMap((rule) => declarations(rule, rgbVar))).toEqual([darkRgb])
      expect(rootRules.flatMap((rule) => declarations(rule, colorVar))).toEqual([
        `rgb(var(${rgbVar}))`,
      ])
    },
  )

  // Legacy page and plugin surface tokens must alias the canonical surface variables
  // rather than duplicating independent hex or theme lookups across themes.
  it('aliases --page-bg and --tr-color-surface tokens to semantic surface variables', () => {
    expect(rootRules.flatMap((rule) => declarations(rule, '--page-bg'))).toEqual([
      'var(--surface-canvas)',
    ])
    expect(darkRules.flatMap((rule) => declarations(rule, '--page-bg'))).toEqual([])
    expect(rootRules.flatMap((rule) => declarations(rule, '--tr-color-surface'))).toEqual([
      'var(--surface-base)',
    ])
    expect(rootRules.flatMap((rule) => declarations(rule, '--tr-color-surface-muted'))).toEqual([
      'var(--surface-subtle)',
    ])
    expect(darkRules.flatMap((rule) => declarations(rule, '--tr-color-surface'))).toEqual([])
    expect(darkRules.flatMap((rule) => declarations(rule, '--tr-color-surface-muted'))).toEqual([])
  })

  // The retired dark-950 shade caused toolbar controls to appear lighter than cards
  // and tables in dark mode. Tailwind configuration must omit 950 and keep core stops.
  it('omits the retired dark 950 shade and preserves core dark surface stops', () => {
    expect(tailwindConfig.theme.extend.colors.dark).not.toHaveProperty('950')
    expect(tailwindConfig.theme.extend.colors.dark).toMatchObject({
      700: '#27272A',
      800: '#17171A',
      900: '#0F0F10',
    })
  })

  // Brand color tokens and primary button recipes are fixed by repository policy.
  // Surface unification must leave all brand hex values and fills intact.
  it('preserves primary brand tokens and primary action fills unchanged', () => {
    expect(tailwindConfig.theme.extend.colors.primary).toMatchObject({
      500: '#00D2FF',
      600: '#12A7E8',
      700: '#0B8FD8',
    })
    expect(rootRules.flatMap((rule) => declarations(rule, '--tr-color-brand'))).toEqual([
      "theme('colors.primary.600')",
    ])
    expect(cssRules(parsedStyle, '.btn-primary').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['bg-primary-600', 'hover:bg-primary-700']),
    )
    expect(
      cssRules(parsedStyle, '.toggle-active').flatMap((rule) =>
        declarations(rule, 'background-color'),
      ),
    ).toEqual(['rgb(18, 167, 232)'])
    expect(cssRules(parsedStyle, '.sidebar-link-active').flatMap(applyTokens)).toEqual(
      expect.arrayContaining([
        'bg-primary-100',
        'hover:bg-primary-100',
        'dark:bg-primary-500/8',
        'dark:hover:bg-primary-500/8',
      ]),
    )
  })

  // Hover must not outrank a selected button, tab or checkbox label.
  it('keeps chip geometry stable and shares the navigation tint with pages and date pickers', () => {
    expect(cssRules(parsedStyle, '.choice-chip').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['border', 'border-black/8', 'bg-surface', 'dark:border-dark-600']),
    )
    const hover = ".choice-chip:where(:hover:not(:disabled, [aria-disabled='true']))"
    expect(cssRules(parsedStyle, hover).flatMap(applyTokens)).toContain('bg-surface-hover')
    const navigation = cssRules(parsedStyle, '.sidebar-link-active').flatMap(applyTokens)
    const tint = [
      'bg-primary-100',
      'text-primary-700',
      'dark:bg-primary-500/8',
      'dark:text-primary-500',
    ]
    expect(navigation).toEqual(expect.arrayContaining(tint))
    for (const selector of [
      ".choice-chip[aria-pressed='true']",
      ".choice-chip[aria-selected='true']",
      '.choice-chip:has(> input:checked)',
      ".pagination-page-button[aria-current='page']",
      ".date-picker-preset[aria-pressed='true']",
    ]) {
      expect(cssRules(parsedStyle, selector).flatMap(applyTokens).sort()).toEqual(
        [...tint, 'border-primary-200', 'dark:border-primary-500/20'].sort(),
      )
    }
    const preset = cssRules(parsedStyle, '.date-picker-preset').flatMap(applyTokens)
    expect(preset).toContain('max-sm:border')
    expect(preset).not.toContain('border')
    for (const selector of [
      ".date-picker-day[aria-pressed='true']",
      ".date-time-picker-option[aria-selected='true']",
    ]) {
      expect(cssRules(parsedStyle, selector).flatMap(applyTokens).sort()).toEqual([...tint].sort())
    }
  })

  it('balances the space of an unchecked chip without moving calendar labels', () => {
    const unchecked = ".choice-chip[aria-pressed='false']"
    expect(cssRules(parsedStyle, '.choice-chip:has(> .choice-check)').flatMap(applyTokens)).toEqual(
      ['gap-1'],
    )
    expect(cssRules(parsedStyle, `${unchecked} > .choice-check`).flatMap(applyTokens)).toEqual([
      'hidden',
    ])
    for (const side of ['before', 'after']) {
      const spacer = cssRules(parsedStyle, `${unchecked}:has(> .choice-check)::${side}`)
      expect(spacer.flatMap(applyTokens)).toEqual(['w-1', 'shrink-0'])
      expect(spacer.flatMap((rule) => declarations(rule, 'content'))).toEqual(["''"])
    }
    expect(
      cssRules(parsedStyle, ".date-picker-preset[aria-pressed='false'] > .choice-check").flatMap(
        applyTokens,
      ),
    ).toEqual(['invisible'])
  })

  // Show the applied count without changing the toolbar button's border in either theme.
  it('keeps the active filter border neutral and highlights the count', () => {
    const { styles } = parseVue('components/common/FilterDropdown.vue')
    for (const sheet of [parsedStyle, styles]) {
      const active = cssRules(sheet, '.filter-trigger-active').flatMap(applyTokens)
      expect(active.filter((token) => /(^|:)border(-|$)/.test(token))).toEqual([])
    }
    expect(cssRules(styles, '.filter-trigger-count').flatMap(applyTokens)).toContain(
      'bg-primary-600',
    )
  })

  // Large selections must leave the card surface and typography untouched.
  it('matches the selected card outline to its sparkline without tinting the card', () => {
    const edge = ['border-primary-600', 'dark:border-primary-500']
    expect(cssRules(parsedStyle, '.choice-card-selected').flatMap(applyTokens)).toEqual(edge)
    expect(cssRules(parsedStyle, '.choice-sparkline').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['text-gray-400', 'dark:text-dark-500']),
    )
    expect(
      cssRules(parsedStyle, '.choice-card-selected .choice-sparkline').flatMap(applyTokens),
    ).toEqual(['text-primary-600', 'dark:text-primary-500'])
  })

  // Same-tier containers, table headers, and interactive controls must all resolve
  // to the primary surface token so peer elements never display mismatched shades.
  it.each([
    '.card',
    '.input',
    '.btn-secondary',
    '.control-surface',
    '.table th',
    '.dropdown',
    '.action-menu',
    '.modal-content',
    '.kbd',
  ])('applies primary bg-surface token to %s', (selector) => {
    expect(cssRules(parsedStyle, selector).flatMap(applyTokens)).toContain('bg-surface')
  })

  // Moving the pointer from a trigger into its panel should retain the
  // hover fill without introducing a stronger border or shadow.
  it('shares one fill for hovered and expanded neutral controls', () => {
    const [hover] = cssRules(parsedStyle, '.input:read-write:hover:not(:focus)')
    expect(applyTokens(hover)).toEqual(['bg-surface-hover'])
    const selector = hover.selectors.find((item) => item.startsWith(':is('))
    expect(selector).toContain(":is(:hover, [aria-expanded='true'])")
    expect(selector).toContain(':disabled')
    expect(selector).toContain("[aria-disabled='true']")
    expect(selector).toContain("[aria-selected='true']")
    const controls = ['.btn-secondary', '.control-surface', '.input-trigger']
    for (const control of controls) {
      expect(selector).toContain(control)
      expect(
        cssRules(parsedStyle, control)
          .flatMap(applyTokens)
          .filter((token) => token.includes('hover:')),
      ).toEqual([])
    }
    parsedStyle.walkRules(/aria-expanded/, (rule) => {
      if (controls.some((control) => rule.selector.includes(control))) {
        expect(applyTokens(rule)).toEqual(['bg-surface-hover'])
      }
    })
    const trigger = parseVue('components/layout/search/GlobalSearchTrigger.vue').elements.find(
      (element) => attribute(element, 'data-testid') === 'global-search-trigger',
    )
    expect(trigger && classes(trigger)).toContain('control-surface')
  })

  // Unselected menu items, sidebar links, and table rows share the same
  // hover surface as outlined controls in both light and dark themes.
  it.each([
    '.btn-ghost',
    '.table tbody tr',
    '.dropdown-item',
    '.menu-item',
    '.sidebar-link',
    '.header-status-icon-button',
    '.canvas-tool-btn',
  ])('applies unified hover:bg-surface-hover to %s', (selector) => {
    expect(cssRules(parsedStyle, selector).flatMap(applyTokens)).toContain('hover:bg-surface-hover')
  })

  // The provider menu mixes neutral icons with colored actions. Its edit and
  // lock tiles should follow the same theme-specific fill as gray table badges.
  it('shares the gray badge surface with neutral provider menu icons', () => {
    expect(cssRules(parsedStyle, '.badge-gray').flatMap(applyTokens)).toContain('bg-surface-badge')
    const { elements } = parseVue('views/admin/providers/ProvidersView.vue')
    const tiles = elements.filter((element) =>
      classes(element).includes('provider-tools-menu-icon'),
    )
    for (const name of ['edit', 'lock']) {
      const tile = tiles.find((element) =>
        element.children.some(
          (child) => child.type === 1 && child.tag === 'Icon' && attribute(child, 'name') === name,
        ),
      )
      expect(tile && classes(tile)).toContain('bg-surface-badge')
    }
  })

  // Several global controls use stronger feedback than resting badges. Keep
  // recessed inputs, skeletons, progress tracks and inverse surfaces on their
  // respective tiers as badge colors evolve.
  it('maps recessed, strong, inverse, and translucent component classes to canonical tiers', () => {
    expect(cssRules(parsedStyle, '.input').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['disabled:bg-surface-subtle', 'disabled:opacity-60']),
    )
    expect(cssRules(parsedStyle, '.segmented').flatMap(applyTokens)).toContain('bg-surface-subtle')
    expect(cssRules(parsedStyle, '.segmented-item').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['text-ink-secondary', 'hover:text-ink-ui', 'dark:hover:text-white']),
    )
    expect(cssRules(parsedStyle, '.code').flatMap(applyTokens)).toEqual(
      expect.arrayContaining([
        'bg-primary-100',
        'dark:bg-primary-600/10',
        'text-primary-700',
        'dark:text-primary-300',
      ]),
    )
    expect(cssRules(parsedStyle, '.skeleton').flatMap(applyTokens)).toContain('bg-surface-strong')
    expect(cssRules(parsedStyle, '.progress').flatMap(applyTokens)).toContain('bg-surface-strong')
    expect(cssRules(parsedStyle, '.tooltip-panel').flatMap(applyTokens)).toContain(
      'bg-surface-inverse',
    )
    expect(cssRules(parsedStyle, '.tooltip-caret').flatMap(applyTokens)).toContain(
      'bg-surface-inverse',
    )
    expect(cssRules(parsedStyle, '.code-block').flatMap(applyTokens)).toContain(
      'bg-surface-inverse',
    )
    expect(
      cssRules(parsedStyle, ":where(input[type='checkbox'], .check-mark)").flatMap((rule) =>
        declarations(rule, 'background-color'),
      ),
    ).toEqual(['var(--surface-base)'])
    expect(cssRules(parsedStyle, '.glass')).toHaveLength(1)
    expect(cssRules(parsedStyle, '.empty-state').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['gap-2', 'py-10']),
    )
    expect(cssRules(parsedStyle, '.empty-state-compact').flatMap(applyTokens)).toContain('py-6')
    expect(cssRules(parsedStyle, '.empty-state-media').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['text-gray-300', 'dark:text-dark-600']),
    )
    expect(cssRules(parsedStyle, '.empty-state-icon').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['text-gray-300', 'dark:text-dark-600']),
    )
    expect(cssRules(parsedStyle, '.empty-state-title').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['text-sm', 'text-ink-secondary']),
    )
    expect(cssRules(parsedStyle, '.empty-state-title-strong').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['font-medium', 'text-ink']),
    )
    expect(cssRules(parsedStyle, '.empty-state-description').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['text-xs', 'text-ink-secondary']),
    )
    expect(cssRules(parsedStyle, '.divider').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['bg-gray-200', 'dark:bg-white/8']),
    )
    const headerTokens = cssRules(parsedStyle, '.site-header').flatMap(applyTokens)
    expect(headerTokens).toEqual(expect.arrayContaining(['bg-surface', 'dark:bg-surface-canvas']))
    expect(
      headerTokens.some((token) => token.startsWith('backdrop-blur') || token.includes('/')),
    ).toBe(false)
  })

  // Floating dropdown and action menus must use rounded-control shells with 6px
  // inset padding so rounded-compact menu items align cleanly beneath 8px triggers.
  it('enforces rounded-control shells and rounded-compact inset items on menus', () => {
    for (const shell of ['.dropdown', '.action-menu']) {
      const tokens = cssRules(parsedStyle, shell).flatMap(applyTokens)
      expect(tokens).toEqual(expect.arrayContaining(['rounded-control', 'p-1.5']))
      expect(tokens).not.toContain('rounded-surface')
      expect(tokens).not.toContain('py-1')
    }

    const dropdownItemTokens = cssRules(parsedStyle, '.dropdown-item').flatMap(applyTokens)
    expect(dropdownItemTokens).toEqual(
      expect.arrayContaining(['rounded-compact', 'px-2.5', 'py-2', 'text-ink-ui']),
    )
    expect(dropdownItemTokens).not.toContain('px-4')

    const dropdownItemSmTokens = cssRules(parsedStyle, '.dropdown-item-sm').flatMap(applyTokens)
    expect(dropdownItemSmTokens).toEqual(
      expect.arrayContaining(['rounded-compact', 'px-2.5', 'py-1.5', 'text-ink-ui']),
    )
    expect(dropdownItemSmTokens).not.toContain('px-3')

    const menuItemTokens = cssRules(parsedStyle, '.menu-item').flatMap(applyTokens)
    expect(menuItemTokens).toEqual(expect.arrayContaining(['rounded-compact', 'px-2.5', 'py-2']))
    expect(menuItemTokens).not.toContain('rounded-control')
  })

  // A trailing checkmark changes the width of a flexible label. Native button
  // centering would shift the label on selection and center each wrapped line.
  it.each(['.dropdown-item', '.dropdown-item-sm', '.menu-item'])(
    'keeps %s labels left-aligned with or without a trailing checkmark',
    (selector) => {
      expect(cssRules(parsedStyle, selector).flatMap(applyTokens)).toContain('text-left')
    },
  )

  // Semantic ink utilities must resolve through root RGB channel variables and
  // define each dual-theme tier once so content, chrome, helper, and muted copy align.
  it.each(INK_TIERS)(
    'maps Tailwind ink.%s to %s and defines exact light/dark channels',
    (tailwindKey, rgbVar, colorVar, lightRgb, darkRgb) => {
      expect(tailwindConfig.theme.extend.colors.ink[tailwindKey]).toBe(
        `rgb(var(${rgbVar}) / <alpha-value>)`,
      )
      expect(rootRules.flatMap((rule) => declarations(rule, rgbVar))).toEqual([lightRgb])
      expect(darkRules.flatMap((rule) => declarations(rule, rgbVar))).toEqual([darkRgb])
      expect(rootRules.flatMap((rule) => declarations(rule, colorVar))).toEqual([
        `rgb(var(${rgbVar}))`,
      ])
    },
  )

  // Global component classes and plugin text tokens must bind to their assigned
  // ink tiers, and the legacy light gray-500 bridge must target --ink-secondary.
  it('assigns semantic ink tiers to global component classes and legacy gray-500 bridge', () => {
    expect(rootRules.flatMap((rule) => declarations(rule, '--tr-color-text'))).toEqual([
      'var(--ink-primary)',
    ])
    expect(rootRules.flatMap((rule) => declarations(rule, '--tr-color-text-muted'))).toEqual([
      'var(--ink-secondary)',
    ])
    expect(darkRules.flatMap((rule) => declarations(rule, '--tr-color-text'))).toEqual([])
    expect(darkRules.flatMap((rule) => declarations(rule, '--tr-color-text-muted'))).toEqual([])
    for (const selector of ['.page-title', '.modal-title', '.stat-value', '.input', '.table td']) {
      expect(cssRules(parsedStyle, selector).flatMap(applyTokens)).toContain('text-ink')
    }
    for (const selector of [
      '.sidebar-link',
      '.header-nav-link',
      '.header-status-icon-button',
      '.menu-item',
      '.dropdown-item',
      '.btn-secondary',
      '.btn-ghost',
      '.input-label',
      '.segmented-item-active',
    ]) {
      expect(cssRules(parsedStyle, selector).flatMap(applyTokens)).toContain('text-ink-ui')
    }
    for (const selector of [
      '.page-description',
      '.input-hint',
      '.stat-label',
      '.sidebar-section-title',
      '.table th',
      '.segmented-item',
    ]) {
      expect(cssRules(parsedStyle, selector).flatMap(applyTokens)).toContain('text-ink-secondary')
    }
    expect(cssRules(parsedStyle, '.input').flatMap(applyTokens)).toContain(
      'placeholder:text-ink-muted',
    )
    expect(cssRules(parsedStyle, '.kbd').flatMap(applyTokens)).toContain('text-ink-muted')
    expect(cssRules(parsedStyle, '.menu-heading').flatMap(applyTokens)).toContain('text-ink-muted')
    expect(
      cssRules(parsedStyle, ':where(html:not(.dark)) .text-gray-500').flatMap((rule) =>
        declarations(rule, 'color'),
      ),
    ).toEqual(['var(--ink-secondary)'])
    expect(cssRules(parsedStyle, 'html:not(.dark) .text-gray-500')).toHaveLength(0)
  })

  // Dark edge opacities and light resting border defaults must remain restrained
  // across Tailwind border/divide/ring resolvers and global component recipes.
  it('calibrates dark edge opacities and light resting border defaults', () => {
    const expectedDarkEdges = [
      ['400', 0.18],
      ['500', 0.085],
      ['600', 0.045],
      ['700', 0.035],
      ['800', 0.03],
      ['900', 0.02],
    ] as const
    for (const group of ['borderColor', 'divideColor', 'ringColor'] as const) {
      const darkScale = tailwindConfig.theme.extend[group].dark as Record<
        string,
        (args: { opacityValue?: string }) => string
      >
      for (const [stop, alpha] of expectedDarkEdges) {
        expect(darkScale[stop]({})).toBe(`rgb(252 252 254 / calc(${alpha} * 1))`)
      }
    }
    expect(rootRules.flatMap((rule) => declarations(rule, '--tr-color-border'))).toEqual([
      'rgb(0 0 0 / 0.08)',
    ])
    for (const selector of [
      '.card',
      '.input',
      '.btn-secondary',
      '.control-surface',
      '.table-container',
      '.dropdown',
      '.modal-content',
      '.kbd',
      '.segmented',
      '.canvas-island',
    ]) {
      expect(cssRules(parsedStyle, selector).flatMap(applyTokens)).toContain('border-black/8')
    }
    for (const selector of [
      '.sidebar',
      '.table th',
      '.table td',
      '.menu-section + .menu-section',
      '.card-header',
    ]) {
      expect(cssRules(parsedStyle, selector).flatMap(applyTokens)).toContain('border-black/6')
    }
    expect(cssRules(parsedStyle, '.card-header').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['mx-6', 'border-b', 'border-black/6', 'dark:border-dark-700']),
    )
    // Dialog and scrolling panel dividers rest transparent and adopt the separator
    // tone only while the scroll region hides content beyond them.
    for (const selector of [
      '.modal-header',
      '.modal-footer',
      '.scroll-divider-b',
      '.scroll-divider-t',
    ]) {
      expect(cssRules(parsedStyle, selector).flatMap(applyTokens)).toContain('border-transparent')
    }
    for (const selector of [
      '.scroll-divider-b[data-clipped]',
      '.modal-content[data-overflow-top] > .modal-header',
      '.modal-content[data-overflow-bottom] > .modal-footer',
    ]) {
      expect(cssRules(parsedStyle, selector).flatMap(applyTokens)).toEqual(
        expect.arrayContaining(['border-black/6', 'dark:border-dark-700']),
      )
    }
  })

  // Hyperlinks show a faint discoverable underline at rest and strengthen to a full
  // brand-colored underline when the link or its enclosing linked card is activated.
  it('renders faint resting underlines on .text-link and full underlines when activated', () => {
    const restTokens = cssRules(parsedStyle, '.text-link').flatMap(applyTokens)
    expect(restTokens).toEqual(
      expect.arrayContaining([
        'underline',
        'decoration-black/20',
        'dark:decoration-white/25',
        'underline-offset-2',
        'text-black',
        'dark:text-white',
      ]),
    )

    const activatedSelectors = [
      '.text-link:is(:hover, :focus-visible)',
      ':where(.text-link-content) a[href]:is(:hover, :focus-visible)',
      ':where(.text-link-area:is(:hover, :focus-visible, :focus-within)) .text-link',
    ]
    for (const selector of activatedSelectors) {
      expect(cssRules(parsedStyle, selector).flatMap(applyTokens)).toEqual(
        expect.arrayContaining([
          'decoration-current',
          'dark:decoration-current',
          'text-primary-600',
          'dark:text-primary-500',
        ]),
      )
    }
  })

  // Secondary stylesheets for onboarding tours and announcement Markdown must read
  // the shared semantic surface variables and utilities instead of dark-950 or raw neutral fills.
  it('uses semantic surface tokens in onboarding and announcement markdown stylesheets', () => {
    const onboarding = postcss.parse(readSource('styles/onboarding.css'))
    const markdown = postcss.parse(readSource('styles/announcement-markdown.css'))
    expect(
      cssRules(onboarding, '.driver-popover.theme-tour-popover').flatMap((rule) =>
        declarations(rule, 'background-color'),
      ),
    ).toEqual(['var(--surface-base)'])
    expect(
      cssRules(onboarding, '.theme-tour-popover .driver-popover-footer').flatMap((rule) =>
        declarations(rule, 'background-color'),
      ),
    ).toEqual(['var(--surface-subtle)'])
    expect(cssRules(markdown, '.markdown-body th').flatMap(applyTokens)).toContain('bg-surface')
    expect(cssRules(markdown, '.markdown-body blockquote').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['bg-surface-subtle', 'border-gray-300', 'dark:border-dark-500']),
    )
    expect(cssRules(markdown, '.markdown-body code').flatMap(applyTokens)).toContain(
      'bg-surface-subtle',
    )
    expect(cssRules(markdown, '.markdown-body pre').flatMap(applyTokens)).toContain(
      'bg-surface-subtle',
    )
    expect(readSource('style.css')).not.toMatch(/dark-950/) // check-ui-allow: negative regression assertion checks retired token absence
    expect(readSource('styles/onboarding.css')).not.toMatch(
      /#141416|#0f0f10|#f3f4f6|#2d4f68|#dee0e2|#071a2a/i,
    )
    expect(readSource('styles/announcement-markdown.css')).not.toMatch(/dark-950/) // check-ui-allow: negative regression assertion checks retired token absence
  })
})
