import { mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'

import Select from '../Select.vue'

// Select.spec.ts tests horizontal placement, creatable search keys, and pointer versus
// keyboard highlight behavior of the teleported selection menu. Mocked viewport bounds
// and simulated pointer and keyboard events verify clamping, option rendering, and
// focus-class visibility without leaking DOM state across cases.

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

// originalInnerWidth retains the test environment viewport width so teardown restores
// it after the constrained-menu case.
const originalInnerWidth = window.innerWidth

// Release the resources retained by this case before the next one, keeping browser
// state and component lifecycle observations isolated across assertions.
afterEach(() => {
  document.body.innerHTML = ''
  Object.defineProperty(window, 'innerWidth', {
    configurable: true,
    value: originalInnerWidth,
  })
  vi.restoreAllMocks()
})

describe('Select dropdown viewport constraints', () => {
  // A narrow viewport contains a trigger near its right edge and a long option label.
  // The teleported panel must clamp its horizontal offset and retain the expected
  // minimum and maximum widths.
  it('repositions the teleported dropdown within the viewport', async () => {
    Object.defineProperty(window, 'innerWidth', {
      configurable: true,
      value: 320,
    })

    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({
      x: 220,
      y: 20,
      top: 20,
      right: 300,
      bottom: 60,
      left: 220,
      width: 80,
      height: 40,
      toJSON: () => ({}),
    })

    const wrapper = mount(Select, {
      props: {
        modelValue: null,
        options: [
          {
            value: 'example',
            label: 'very-long-unbroken-option-value-that-must-not-overflow',
          },
        ],
      },
    })

    await wrapper.get('button').trigger('click')
    await nextTick()
    await nextTick()

    const dropdown = document.body.querySelector<HTMLElement>('.select-dropdown-portal')

    expect(dropdown).not.toBeNull()
    expect(dropdown?.style.left).toBe('104px')
    expect(dropdown?.style.minWidth).toBe('80px')
    expect(dropdown?.style.maxWidth).toBe('288px')

    wrapper.unmount()
  })
})

// An exact search creates a manual action beside the existing catalog option.
// Distinct render keys keep both choices mounted without Vue duplicate-key warnings.
it('keeps creation and existing options distinct for an exact query', async () => {
  const warnings = vi.spyOn(console, 'warn').mockImplementation(() => {})
  const wrapper = mount(Select, {
    props: {
      modelValue: '',
      searchable: true,
      creatable: true,
      options: [{ value: 'target', label: 'target' }],
    },
  })
  await wrapper.get('button').trigger('click')
  await nextTick()
  const search = document.body.querySelector<HTMLInputElement>('.select-search-input')!
  search.value = 'target'
  search.dispatchEvent(new Event('input', { bubbles: true }))
  await nextTick()
  const options = [...document.body.querySelectorAll<HTMLElement>('[role="option"]')]
  expect(options).toHaveLength(2)
  expect(warnings.mock.calls.flat().join(' ')).not.toContain('Duplicate keys')
  options[1]!.click()
  await nextTick()
  expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual(['target'])
  wrapper.unmount()
})

// The same icon slot follows the stored value on the trigger and the listed
// value in the menu. A search action keeps its own icon even for exact matches.
it('shows option icons on the trigger and list while preserving custom values', async () => {
  const wrapper = mount(Select, {
    props: {
      modelValue: '',
      searchable: true,
      creatable: true,
      options: [{ value: 'Abacus.AI', label: 'Abacus.AI', search_terms: ['abacusai'] }],
    },
    slots: { icon: '<template #icon="{ value }"><i :data-brand="value" /></template>' },
  })
  expect(wrapper.find('[data-brand]').exists()).toBe(false)
  await wrapper.get('button').trigger('click')
  const search = document.body.querySelector<HTMLInputElement>('.select-search-input')!
  search.value = 'abacusai'
  search.dispatchEvent(new Event('input', { bubbles: true }))
  await nextTick()
  const rows = document.body.querySelectorAll<HTMLElement>('[role="option"]')
  expect(rows).toHaveLength(2)
  expect(rows[0].querySelector('[data-brand]')).toBeNull()
  expect(rows[1].querySelector('[data-brand="Abacus.AI"]')).not.toBeNull()
  rows[1].click()
  expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual(['Abacus.AI'])
  await wrapper.setProps({ modelValue: 'Abacus.AI' })
  expect(wrapper.get('[data-brand]').attributes('data-brand')).toBe('Abacus.AI')
  await wrapper.setProps({ modelValue: 'Private Relay' })
  expect(wrapper.get('[data-brand]').attributes('data-brand')).toBe('Private Relay')
  expect(wrapper.text()).toContain('Private Relay')
  wrapper.unmount()
})

// Opening a select menu by click leaves the selected option free of the keyboard focus
// fill. Pressing ArrowDown activates keyboard highlighting, and mouseenter clears it.
it('omits keyboard focus highlight on click open and restores it on keyboard navigation', async () => {
  const wrapper = mount(Select, {
    props: {
      modelValue: 'hour',
      options: [
        { value: 'day', label: '按天' },
        { value: 'hour', label: '按小时' },
      ],
    },
  })

  await wrapper.get('button').trigger('click')
  await nextTick()

  const options = [...document.body.querySelectorAll<HTMLElement>('[role="option"]')]
  expect(options).toHaveLength(2)
  expect(options[1]!.classList.contains('select-option-selected')).toBe(true)
  expect(options.some((opt) => opt.classList.contains('select-option-focused'))).toBe(false)

  await wrapper.get('button').trigger('keydown', { key: 'ArrowDown' })
  await nextTick()
  expect(options[0]!.classList.contains('select-option-focused')).toBe(true)
  expect(options[1]!.classList.contains('select-option-focused')).toBe(false)

  options[1]!.dispatchEvent(new MouseEvent('mouseenter', { bubbles: false }))
  await nextTick()
  expect(options.some((opt) => opt.classList.contains('select-option-focused'))).toBe(false)

  await wrapper.get('button').trigger('keydown', { key: 'ArrowUp' })
  await nextTick()
  expect(options[0]!.classList.contains('select-option-focused')).toBe(true)

  wrapper.unmount()
})

// Both the trigger and teleported search field can own focus. The first Escape
// belongs to the menu, while a second Escape remains available to the dialog.
it.each([false, true])('consumes Escape only while open (searchable=%s)', async (searchable) => {
  const wrapper = mount(Select, {
    attachTo: document.body,
    props: { modelValue: 'info', options: [{ value: 'info', label: 'Info' }], searchable },
  })
  const closeDialog = vi.fn()
  document.addEventListener('keydown', closeDialog)
  try {
    const button = wrapper.get('button')
    await button.trigger('click')
    await nextTick()
    const target = searchable ? document.querySelector('.select-search-input')! : button.element
    target.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }),
    )
    await nextTick()
    expect(button.attributes('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(button.element)
    expect(closeDialog).not.toHaveBeenCalled()
    await button.trigger('keydown', { key: 'Escape' })
    expect(closeDialog).toHaveBeenCalledOnce()
  } finally {
    document.removeEventListener('keydown', closeDialog)
    wrapper.unmount()
  }
})
