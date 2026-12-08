import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'

import EmptyState from '../EmptyState.vue'

// EmptyState.spec.ts checks the minimalist empty-state presentation, fallback title
// resolution, density flag, and icon/action slots. Mounted fixtures verify that bare
// icons render without a square backdrop box and that title emphasis adapts when a
// description is present.

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key,
  }),
}))

describe('EmptyState', () => {
  // Default mounting supplies no props beyond translated fallback text. The component
  // must render a bare inbox icon inside empty-state-media without a square backdrop
  // box and fall back to the translated empty heading.
  it('renders a bare default icon and translated fallback heading', () => {
    const wrapper = mount(EmptyState)

    expect(wrapper.find('.empty-state').classes()).not.toContain('empty-state-compact')
    const media = wrapper.get('.empty-state-media')
    expect(media.classes()).not.toContain('bg-surface-subtle')
    expect(media.classes()).not.toContain('h-20')
    expect(wrapper.get('.empty-state-title').text()).toBe('common.noData')
    expect(wrapper.get('.empty-state-title').classes()).not.toContain('empty-state-title-strong')
  })

  // A caller passes message without title and enables compact spacing. The heading
  // must display the supplied message while applying the compact container class.
  it('honors message fallback and compact mode', () => {
    const wrapper = mount(EmptyState, {
      props: {
        message: 'No chart records',
        iconName: 'chart',
        compact: true,
      },
    })

    expect(wrapper.get('.empty-state').classes()).toContain('empty-state-compact')
    expect(wrapper.get('.empty-state-title').text()).toBe('No chart records')
  })

  // A caller supplies both title and description alongside an action label. The title
  // must receive stronger heading emphasis and clicking the button must emit action.
  it('strengthens title emphasis with description and emits action on button click', async () => {
    const wrapper = mount(EmptyState, {
      props: {
        title: 'No items yet',
        description: 'Create an item to get started.',
        actionText: 'Create',
      },
    })

    expect(wrapper.get('.empty-state-title').classes()).toContain('empty-state-title-strong')
    expect(wrapper.get('.empty-state-description').text()).toBe('Create an item to get started.')
    await wrapper.get('button').trigger('click')
    expect(wrapper.emitted('action')).toHaveLength(1)
  })
})
