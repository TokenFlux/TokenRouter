import { enableAutoUnmount, RouterLinkStub, shallowMount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { mockMotionEnvironment } from '@/__tests__/helpers/motion'
import Icon from '@/components/icons/Icon.vue'
import { useTheme } from '@/composables/useTheme'
import SidebarCreativeLink from '../SidebarCreativeLink.vue'

// SidebarCreativeLink.spec.ts drives the real card animation with a controlled
// clock so interrupted motion and theme changes can be checked without sleeps.
enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.useFakeTimers()
})
afterEach(() => {
  useTheme().isDark.value = false
  vi.useRealTimers()
  vi.restoreAllMocks()
})

function mountLink() {
  const motion = mockMotionEnvironment()
  const wrapper = shallowMount(SidebarCreativeLink, {
    props: { path: '/creative', label: 'Creative Studio', icon: 'creative', collapsed: false },
    global: { stubs: { RouterLink: RouterLinkStub } },
  })
  vi.spyOn(wrapper.element, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 200, 36))
  const cards = () => wrapper.findAll('rect').map((card) => card.attributes('transform'))
  const enter = (pointerType = 'mouse') =>
    wrapper.element.dispatchEvent(
      new PointerEvent('pointerenter', { pointerType, clientX: 100, clientY: 18 }),
    )
  return { wrapper, cards, enter, motion }
}

describe('SidebarCreativeLink', () => {
  it('keeps an accessible destination when folded and restores the original dark icon', async () => {
    const { wrapper, cards } = mountLink()
    expect(wrapper.text()).toBe('Creative Studio')
    expect(cards()).toHaveLength(3)
    expect(wrapper.get('svg').attributes('aria-hidden')).toBe('true')
    expect(wrapper.getComponent(Icon).props('animateOnHover')).toBe(false)
    await wrapper.setProps({ collapsed: true })
    expect(wrapper.text()).toBe('')
    expect(wrapper.attributes('aria-label')).toBe('Creative Studio')
    expect(wrapper.attributes('title')).toBe('Creative Studio')
    useTheme().isDark.value = true
    await nextTick()
    expect(cards()).toHaveLength(0)
    expect(wrapper.getComponent(Icon).props('animateOnHover')).toBe(true)
  })

  it('tracks the pointer, reverses smoothly and stops requesting frames at rest', async () => {
    const { wrapper, cards, enter } = mountLink()
    const resting = cards()
    enter()
    await vi.advanceTimersByTimeAsync(800)
    const open = cards()
    expect(open).not.toEqual(resting)
    expect(vi.getTimerCount()).toBe(0)
    wrapper.element.dispatchEvent(new PointerEvent('pointermove', { clientX: 180, clientY: 8 }))
    await vi.advanceTimersByTimeAsync(80)
    expect(cards()).not.toEqual(open)
    await wrapper.trigger('pointerleave')
    await vi.advanceTimersByTimeAsync(48)
    expect(cards()).not.toEqual(resting)
    await vi.advanceTimersByTimeAsync(800)
    expect(cards()).toEqual(resting)
    expect(vi.getTimerCount()).toBe(0)
  })

  it('ignores touch and cancels live motion on preference changes or unmount', async () => {
    const { wrapper, cards, enter, motion } = mountLink()
    const resting = cards()
    enter('touch')
    expect(vi.getTimerCount()).toBe(0)
    enter()
    await vi.advanceTimersByTimeAsync(80)
    expect(cards()).not.toEqual(resting)
    motion.reduce(true)
    await nextTick()
    expect(cards()).toEqual(resting)
    enter()
    expect(vi.getTimerCount()).toBe(0)
    motion.reduce(false)
    await nextTick()
    enter()
    expect(vi.getTimerCount()).toBe(1)
    wrapper.unmount()
    expect(vi.getTimerCount()).toBe(0)
  })
})
