import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import { createI18n } from 'vue-i18n'
import PaymentMethodBadge from '../PaymentMethodBadge.vue'
import zh from '@/i18n/locales/zh/misc'
import en from '@/i18n/locales/en/misc'
import alipay from '@/assets/icons/alipay.svg'
import wxpay from '@/assets/icons/wxpay.svg'
import stripe from '@/assets/icons/stripe.svg'
import airwallex from '@/assets/icons/airwallex.svg'
import infini from '@/assets/icons/infini.svg'
import payment from '@/assets/icons/payment.svg'

// PaymentMethodBadge.spec.ts verifies method artwork, localized direct-wallet
// labels and the neutral fallback for administrator-defined payment codes.

function renderBadge(method: string, locale = 'zh') {
  const i18n = createI18n({
    legacy: false,
    locale,
    messages: { zh, en },
    missingWarn: false,
    fallbackWarn: false,
  })
  return mount(PaymentMethodBadge, { props: { method }, global: { plugins: [i18n] } })
}

describe('PaymentMethodBadge', () => {
  it.each([
    ['alipay', '支付宝', alipay, 'sky'],
    ['alipay_direct', '支付宝（直连）', alipay, 'sky'],
    ['wxpay', '微信支付', wxpay, 'emerald'],
    ['wxpay_direct', '微信支付（直连）', wxpay, 'emerald'],
    ['stripe', 'Stripe', stripe, 'violet'],
    ['airwallex', 'Airwallex', airwallex, 'orange'],
    ['infini', 'Infini', infini, 'cyan'],
    ['easypay', '易支付', payment, 'indigo'],
  ])('为 %s 展示支付图标、独立配色和本地化名称', (method, label, logo, tone) => {
    const wrapper = renderBadge(method)
    expect(wrapper.text()).toBe(label)
    expect(wrapper.get('img').attributes('src')).toBe(logo)
    expect(wrapper.get('img').attributes('alt')).toBe('')
    expect(wrapper.classes()).toContain(`bg-${tone}-50`)
    expect(wrapper.classes()).toContain(`dark:text-${tone}-300`)
    wrapper.unmount()
  })

  it.each([
    ['epusdt', 'wallet'],
    ['card', 'credit-card'],
    ['link', 'link'],
  ])('为 %s 使用对应的图标', (method, icon) => {
    const wrapper = renderBadge(method)
    expect(wrapper.get('svg').attributes('data-animated-icon')).toBe(icon)
    wrapper.unmount()
  })

  it('英文订单保留直连标记', () => {
    const wrapper = renderBadge('wxpay_direct', 'en')
    expect(wrapper.text()).toBe('WeChat Pay (Direct)')
    wrapper.unmount()
  })

  it('自定义方式即使包含钱包名也保留原代码和通用图标', async () => {
    const wrapper = renderBadge('wxpay')
    const method = 'external_alipay_checkout'
    await wrapper.setProps({ method })
    expect(wrapper.text()).toBe(method)
    expect(wrapper.get('[title]').attributes('title')).toBe(method)
    expect(wrapper.get('img').attributes('src')).toBe(payment)
    expect(wrapper.classes()).toContain('badge-gray')
    wrapper.unmount()
  })
})
