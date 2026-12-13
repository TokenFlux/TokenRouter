import postcss from 'postcss'
import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import { createI18n } from 'vue-i18n'
import GroupSelector from '../GroupSelector.vue'
import {
  applyTokens,
  classes,
  cssRules,
  parseVue,
  readSource,
} from '@/__tests__/helpers/sourceSyntax'

// focusIndication.spec.ts checks how shared buttons, switches, form fields, and
// dropdown triggers indicate focus. Pointer clicks on buttons and triggers must
// leave no ring around the control, so those recipes draw focus only through
// focus-visible outline utilities that browsers apply during keyboard navigation.
// Text fields mark focus by strengthening their border, and no recipe draws an
// outer ring halo. Parsed styles and templates cover static rules, while a
// mounted group selector exercises the optional search field and its results.

// KEYBOARD_OUTLINE lists the utilities that draw the keyboard-only focus outline.
const KEYBOARD_OUTLINE = [
  'focus-visible:outline',
  'focus-visible:outline-2',
  'focus-visible:outline-offset-2',
  'focus-visible:outline-primary-600',
  'dark:focus-visible:outline-primary-500',
]

// BUTTON_SELECTORS covers the base button recipe and every variant that could
// reintroduce pointer focus styling on top of it.
const BUTTON_SELECTORS = [
  '.btn',
  '.btn-primary',
  '.btn-secondary',
  '.btn-ghost',
  '.btn-danger',
  '.btn-success',
  '.btn-warning',
  '.btn-sm',
  '.btn-md',
  '.btn-lg',
]

// FIELD_SELECTORS covers shared field styles, including the border-only recipe
// used by compact fields and editors with nested inputs.
const FIELD_SELECTORS = ['.input', '.input-frame', '.input-error', '.input-trigger']

// pointerFocusTokens returns utilities that match on any focus, including pointer
// focus, or that scale a control while pressed. focus-visible variants are excluded
// because browsers apply them only when the focus should be shown.
function pointerFocusTokens(tokens: string[]): string[] {
  return tokens.filter((token) => /(^|:)focus:/.test(token) || /(^|:)active:scale/.test(token))
}

// haloTokens returns ring utilities under any variant prefix. Shared controls draw
// focus and open states with borders or outlines, so any ring token is a halo.
function haloTokens(tokens: string[]): string[] {
  return tokens.filter((token) => /(^|:)ring(-|$)/.test(token))
}

describe('focus indication', () => {
  // The base button recipe draws focus only through the keyboard outline, and no
  // variant adds a focus ring or press scaling that a mouse click would trigger.
  it('limits button focus styling to the keyboard outline', () => {
    const style = postcss.parse(readSource('style.css'))
    expect(cssRules(style, '.btn').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['outline-none', ...KEYBOARD_OUTLINE]),
    )
    for (const selector of BUTTON_SELECTORS) {
      expect(pointerFocusTokens(cssRules(style, selector).flatMap(applyTokens))).toEqual([])
    }
  })

  // Editable fields and composite editors can stay hovered after a click.
  // Both themes must show the stronger focus border until focus leaves.
  it.each([
    ['.input', '.input:where(:read-write:hover)', '.input:where(:focus-visible)'],
    [
      '.input-frame',
      '.input-frame:hover:where(:not(:disabled, [readonly]))',
      '.input-frame:focus-within',
    ],
  ])('orders resting, hover and focus borders for %s', (base, hover, focus) => {
    const style = postcss.parse(readSource('style.css'))
    const [hoverRule] = cssRules(style, hover)
    const [focusRule] = cssRules(style, focus)
    expect(cssRules(style, base).flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['border-black/8', 'dark:border-dark-600', 'duration-fast']),
    )
    expect(applyTokens(hoverRule)).toEqual(['border-black/15', 'dark:border-dark-500'])
    expect(applyTokens(focusRule)).toEqual(['border-black/[0.22]', 'dark:border-dark-400/80'])
    expect(hoverRule.source!.start!.offset).toBeLessThan(focusRule.source!.start!.offset)
  })

  // A keyboard user can focus a trigger without opening it. Preserve its
  // outline and keep validation borders visible when entering an invalid field.
  it('marks field focus with borders and trigger focus with the keyboard outline', () => {
    const style = postcss.parse(readSource('style.css'))
    expect(cssRules(style, '.input').flatMap(applyTokens)).toContain('outline-none')
    expect(cssRules(style, '.input-error').flatMap(applyTokens)).toEqual(
      expect.arrayContaining([
        'border-red-500',
        'dark:border-red-500',
        'focus-visible:border-red-500',
        'dark:focus-visible:border-red-500',
      ]),
    )
    expect(cssRules(style, '.input-trigger').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(KEYBOARD_OUTLINE),
    )
    for (const selector of FIELD_SELECTORS) {
      const tokens = cssRules(style, selector).flatMap(applyTokens)
      expect(pointerFocusTokens(tokens)).toEqual([])
      expect(haloTokens(tokens)).toEqual([])
    }
  })

  // Opening a dropdown keeps the trigger at its hover border. A ring here would
  // reappear as a halo every time the user clicks the trigger.
  it.each([
    ['components/common/Select.vue', '.select-trigger-open'],
    ['components/common/DateRangePicker.vue', '.date-picker-trigger-open'],
    ['components/common/DateTimePicker.vue', '.date-time-picker-trigger-open'],
    ['components/admin/proxy/ProxySelector.vue', '.select-trigger-open'],
  ])('%s marks the open trigger without a halo', (path, selector) => {
    const tokens = cssRules(parseVue(path).styles, selector).flatMap(applyTokens)
    expect(tokens).toEqual(expect.arrayContaining(['border-black/20', 'dark:border-dark-500']))
    expect(haloTokens(tokens)).toEqual([])
  })

  // These controls own their dimensions and padding. The visible border must
  // follow the shared interaction states without local focus colors or halos.
  it.each([
    'components/common/settings/SettingsTagInput.vue',
    'components/admin/pricing/ModelTagInput.vue',
    'views/admin/settings/AgreementSettings.vue',
    'components/common/FilterTextInput.vue',
    'components/auth/TotpLoginModal.vue',
    'components/auth/TotpStepUpDialog.vue',
    'components/user/profile/TotpSetupModal.vue',
  ])('%s uses the shared input frame', (path) => {
    const frames = parseVue(path).elements.filter((element) =>
      classes(element).includes('input-frame'),
    )
    expect(frames).toHaveLength(1)
    const tokens = classes(frames[0])
    expect(
      tokens.filter((token) => /(?:hover|focus(?:-within|-visible)?):border-/.test(token)),
    ).toEqual([])
    expect(haloTokens(tokens)).toEqual([])
  })

  // The group search and results form a single control. Removing the search
  // field should leave the plain list without a text input focus border.
  it('frames the search field and results only when group search is available', async () => {
    const wrapper = mount(GroupSelector, {
      props: { groups: [], modelValue: [], searchable: true },
      global: {
        plugins: [createI18n({ legacy: false, missingWarn: false, fallbackWarn: false })],
      },
    })
    const frame = wrapper.get('.input-frame')
    expect(frame.find('input[type="text"]').exists()).toBe(true)
    expect(frame.find('.overflow-y-auto').exists()).toBe(true)
    await wrapper.setProps({ searchable: false })
    expect(wrapper.find('.input-frame').exists()).toBe(false)
    expect(wrapper.find('input[type="text"]').exists()).toBe(false)
    wrapper.unmount()
  })

  // Both callback origins have a fixed suffix. Focusing the editable part
  // should mark the complete address, including the path on narrow screens.
  it('shares one border across each payment callback origin and its fixed path', () => {
    const { elements, styles } = parseVue('components/admin/payment/PaymentProviderDialog.vue')
    const urls = elements.filter((element) => classes(element).includes('callback-url'))
    expect(urls).toHaveLength(2)
    for (const url of urls) {
      expect(classes(url)).toContain('input-frame')
      const parts = url.children.filter((child) => child.type === 1)
      expect(parts.map((part) => part.tag)).toEqual(['input', 'span'])
      expect(classes(parts[0])).not.toContain('input')
    }
    expect(cssRules(styles, '.callback-url').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['flex-col', 'sm:flex-row']),
    )
  })

  // The switch track uses the same keyboard outline as buttons. A click toggles
  // the switch without leaving a ring around the track.
  it('limits switch focus styling to the keyboard outline', () => {
    const [track] = parseVue('components/common/Toggle.vue').elements
    expect(classes(track)).toEqual(expect.arrayContaining(['outline-none', ...KEYBOARD_OUTLINE]))
    expect(pointerFocusTokens(classes(track))).toEqual([])
  })

  // Save bars place buttons on a dark surface. The outline offset is transparent,
  // so these buttons need no surface-colored ring offset of their own.
  it.each([
    'views/admin/SettingsView.vue',
    'views/admin/plugins/detail/PluginConfigPanel.vue',
    'views/admin/plugins/detail/PluginLimitsPanel.vue',
  ])('%s save bar buttons add no pointer focus styling', (path) => {
    const buttons = parseVue(path).elements.filter((element) => classes(element).includes('btn'))
    expect(buttons.length).toBeGreaterThan(0)
    for (const button of buttons) {
      expect(pointerFocusTokens(classes(button))).toEqual([])
    }
  })
})
