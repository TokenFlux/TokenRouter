import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { describe, expect, it, vi } from 'vitest'
import type { DashboardStats } from '@/api/payment.types'
import common from '@/i18n/locales/zh/common'
import misc from '@/i18n/locales/zh/misc'
import OrderStatsCards from '../OrderStatsCards.vue'

// OrderStatsCards.spec.ts verifies the alignment of payment currencies, independent
// order counts and configured balance unit across loading, empty and populated cards.

vi.mock('@/composables/useBalanceDisplay', () => ({
  useBalanceDisplay: () => ({ balanceUnitName: { value: 'AI Credits' } }),
}))

// The initial empty response is distinct from an outstanding request.
const empty: DashboardStats = {
  today_amount: {},
  total_amount: {},
  today_count: 0,
  total_count: 0,
  avg_amount: {},
  avg_reasoning_point_purchase_unit_price: {},
  reasoning_point_purchase_order_count: 0,
  daily_series: [],
  payment_methods: [],
  purchase_distribution: [],
  top_users: {},
}

// mountCards uses the production messages for the amount and order-count headings.
function mountCards(stats: DashboardStats | null) {
  const i18n = createI18n({ legacy: false, locale: 'zh', messages: { zh: { ...common, ...misc } } })
  return mount(OrderStatsCards, {
    props: { stats },
    global: { plugins: [i18n], stubs: { Icon: true } },
  })
}

describe('OrderStatsCards', () => {
  // Currency rows stay in sync even when today's set is smaller than the selected range.
  it('aligns currencies and distinguishes absent amounts from explicit zeroes', () => {
    const wrapper = mountCards({
      ...empty,
      today_amount: { CNY: 1768.7 },
      total_amount: { USD: 196.67, CNY: 147082.8 },
      avg_amount: { CNY: 102.21, USD: 0 },
      today_count: 41,
      total_count: 1445,
      avg_reasoning_point_purchase_unit_price: { USD: 0.05, CNY: 0.0661 },
      reasoning_point_purchase_order_count: 1042,
    })
    const [today, total, orders, average, prices] = wrapper.findAll('section')
    for (const card of [today, total, average, prices]) {
      expect(card.findAll('dt').map((item) => item.text())).toEqual(['CNY', 'USD'])
    }
    expect(today.findAll('dd').map((item) => item.text())).toEqual(['1,768.70', '—'])
    expect(total.findAll('dd').map((item) => item.text())).toEqual(['147,082.80', '196.67'])
    expect(orders.findAll('dd').map((item) => item.text())).toEqual(['41', '1,445'])
    expect(average.findAll('dd').map((item) => item.text())).toEqual(['102.21', '0.00'])
    expect(prices.get('h3').text()).toContain('AI Credits')
    expect(prices.text()).toContain('1,042 笔')
    expect(prices.findAll('dd').map((item) => item.text())).toEqual(['0.0661', '0.0500'])
    expect(wrapper.text().match(/AI Credits/g)).toHaveLength(1)
  })

  // Payment precision follows the currency, while a unit price always has four decimals.
  it('keeps zero- and three-decimal currencies separate from unit prices', () => {
    const wrapper = mountCards({
      ...empty,
      total_amount: { KWD: 3.125, JPY: 4000 },
      avg_reasoning_point_purchase_unit_price: { JPY: 0.0123 },
    })
    const cards = wrapper.findAll('section')
    expect(cards[1].findAll('dd').map((item) => item.text())).toEqual(['4,000', '3.125'])
    expect(cards[4].findAll('dd').map((item) => item.text())).toEqual(['0.0123', '—'])
  })

  // The skeleton keeps all five labels but only a completed request can display zeroes.
  it('shows default-currency zeroes only after an empty response', async () => {
    const wrapper = mountCards(null)
    const titles = wrapper.findAll('h3').map((title) => title.text())
    expect(titles).toHaveLength(5)
    expect(wrapper.find('dd').exists()).toBe(false)
    await wrapper.setProps({ stats: empty })
    expect(wrapper.findAll('h3').map((title) => title.text())).toEqual(titles)
    expect(wrapper.get('dt').text()).toBe('CNY')
    expect(wrapper.findAll('dd').map((item) => item.text())).toEqual([
      '0.00',
      '0.00',
      '0',
      '0',
      '0.00',
      '0.0000',
    ])
  })
})
