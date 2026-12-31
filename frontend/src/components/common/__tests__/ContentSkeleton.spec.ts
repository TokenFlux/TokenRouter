import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import ContentSkeleton from '../ContentSkeleton.vue'

// ContentSkeleton.spec.ts covers spacing for inset lists and rows that own their padding.
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

describe('ContentSkeleton list spacing', () => {
  it('keeps default dividers and trims the outside padding of inset lists', () => {
    const wrapper = mount(ContentSkeleton, { props: { rows: 2 } })
    const list = wrapper.get('[aria-hidden="true"]')
    expect(list.classes()).toContain('divide-y')
    expect(list.element.children).toHaveLength(2)
    expect(Array.from(list.element.children[0].classList)).toEqual(
      expect.arrayContaining(['py-4', 'first:pt-0', 'last:pb-0']),
    )
    wrapper.unmount()
  })

  it('replaces the default spacing when each row has a card frame', () => {
    const wrapper = mount(ContentSkeleton, {
      props: { rows: 3, listClass: 'space-y-3', rowClass: 'gap-3 border p-4' },
    })
    const list = wrapper.get('[aria-hidden="true"]')
    expect(list.classes()).toEqual(['space-y-3'])
    expect(list.element.children).toHaveLength(3)
    for (const row of Array.from(list.element.children)) {
      const classes = Array.from(row.classList)
      expect(classes).toEqual(expect.arrayContaining(['gap-3', 'border', 'p-4']))
      expect(classes).not.toContain('first:pt-0')
      expect(classes).not.toContain('last:pb-0')
    }
    wrapper.unmount()
  })
})
