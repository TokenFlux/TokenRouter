import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { describe, expect, it } from 'vitest'
import Icon from '@/components/icons/Icon.vue'
import admin from '@/i18n/locales/zh/admin/pricing'
import BillingModeBadge from '../BillingModeBadge.vue'

// BillingModeBadge.spec.ts verifies pricing labels, leading glyphs and both theme palettes.

// mountBadge uses the catalog translations so an unknown mode exercises the raw label fallback.
function mountBadge(mode: string) {
  const i18n = createI18n({
    legacy: false,
    locale: 'zh',
    messages: { zh: { admin } },
    missingWarn: false,
  })
  return mount(BillingModeBadge, { props: { mode }, global: { plugins: [i18n] } })
}

describe('BillingModeBadge', () => {
  // Each unit has a distinct icon before the localized label and a matching color in both themes.
  it.each([
    ['token', '按 token', 'modalityText', 'blue'],
    ['per_request', '按次', 'chatBubble', 'purple'],
    ['image', '按图片', 'modalityImage', 'pink'],
    ['video', '按视频秒数', 'modalityVideo', 'amber'],
  ])('identifies %s pricing', (mode, label, icon, color) => {
    const wrapper = mountBadge(mode)
    expect(wrapper.text()).toBe(label)
    expect(wrapper.getComponent(Icon).props('name')).toBe(icon)
    expect(wrapper.element.firstElementChild).toBe(wrapper.get('svg').element)
    expect(wrapper.classes()).toContain(`text-${color}-700`)
    expect(wrapper.classes()).toContain(`dark:text-${color}-300`)
    wrapper.unmount()
  })

  // A new catalog value must remain readable without inheriting the token identity.
  it('keeps unknown modes neutral when the displayed row changes', async () => {
    const wrapper = mountBadge('token')
    await wrapper.setProps({ mode: 'future_unit' })
    expect(wrapper.text()).toBe('future_unit')
    expect(wrapper.classes()).not.toContain('text-blue-700')
    expect(wrapper.findComponent(Icon).exists()).toBe(false)
    wrapper.unmount()
  })
})
