import postcss from 'postcss'
import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import { createI18n } from 'vue-i18n'
import GroupSelector from '../GroupSelector.vue'
import {
  applyTokens,
  classes,
  cssRules,
  directive,
  parseVue,
  readSource,
} from '@/__tests__/helpers/sourceSyntax'

// focusIndication.spec.ts checks how shared buttons, switches, form fields, and
// dropdown triggers indicate focus. Pointer clicks on buttons and triggers must
// leave no ring around the control, so those recipes draw focus only through
// focus-visible outline utilities that browsers apply during keyboard navigation.
// Editable fields show the caret without changing their resting border or fill.
// Parsed styles and templates cover static rules, while a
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

// haloTokens returns ring utilities under any variant prefix. Shared controls
// use a keyboard outline for triggers and a fill for open panels.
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
  // Only an idle field changes its fill, with no separate focus treatment.
  it.each([
    ['.input', '.input:read-write:hover:not(:focus)'],
    ['.input-frame', '.input-frame:hover:not(:disabled, [readonly], :focus-within)'],
  ])('restores the resting appearance of %s when focused', (base, hover) => {
    const style = postcss.parse(readSource('style.css'))
    const tokens = cssRules(style, base).flatMap(applyTokens)
    expect(tokens).toEqual(
      expect.arrayContaining(['border-black/8', 'dark:border-dark-600', 'duration-fast']),
    )
    expect(tokens.filter((token) => token.includes('focus'))).toEqual([])
    expect(cssRules(style, hover).flatMap(applyTokens)).toEqual(['bg-surface-hover'])
    const focusSelectors: string[] = []
    style.walkRules(/:focus/, (rule) => {
      for (const selector of rule.selectors) {
        if (selector.startsWith(`${base}:`) && selector.includes(':focus')) {
          focusSelectors.push(selector)
        }
      }
    })
    expect(focusSelectors).toEqual([hover])
  })

  // A keyboard user can focus a trigger without opening it. Preserve its
  // outline and keep validation borders visible when entering an invalid field.
  it('preserves validation borders and keyboard outlines on triggers', () => {
    const style = postcss.parse(readSource('style.css'))
    expect(cssRules(style, '.input').flatMap(applyTokens)).toContain('outline-none')
    expect(cssRules(style, '.input-error').flatMap(applyTokens)).toEqual(
      expect.arrayContaining(['border-red-500', 'dark:border-red-500']),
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

  // A dropdown can stay open after the pointer leaves its trigger. Each
  // trigger must expose its state to the shared fill rule and assistive technology.
  it.each([
    'components/common/Select.vue',
    'components/common/DateRangePicker.vue',
    'components/common/DateTimePicker.vue',
    'components/admin/proxy/ProxySelector.vue',
  ])('%s marks the trigger as expanded while open', (path) => {
    const trigger = parseVue(path).elements.find((element) => element.tag === 'button')
    expect(trigger && directive(trigger, 'bind', 'aria-expanded')).toBe('isOpen')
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

  // The same editable field rules apply to search and settings forms.
  it.each([
    'components/common/SearchInput.vue',
    'components/common/RequestIdSearch.vue',
    'views/admin/ops/components/OpsSettingsDialog.vue',
  ])('%s uses the shared input surface', (path) => {
    const fields = parseVue(path).elements.filter((el) => el.tag === 'input')
    expect(fields.length).toBeGreaterThan(0)
    for (const field of fields) {
      expect(classes(field)).toContain('input')
      expect(classes(field).filter((token) => token.includes('focus'))).toEqual([])
    }
  })

  // The group search and results form a single control. The search frame
  // should not gain a stronger border while typing.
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

  // The editable origin and fixed path share a frame even on narrow screens.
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
