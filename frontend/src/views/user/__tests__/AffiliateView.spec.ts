import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ref } from 'vue'
import { createI18n } from 'vue-i18n'

import type { UserAffiliateDetail } from '@/api/user.types'
import { COPY_FEEDBACK_MS } from '@/constants/ui'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import AffiliateView from '../AffiliateView.vue'

// AffiliateView.spec.ts exercises the rebate disclosure, share controls and transfer
// lifecycle with the same localized messages used by the application.

// The production runtime consumes compiled messages. Tests load the raw locale sources.
vi.mock('vue-i18n', () => import('../../../../node_modules/vue-i18n/dist/vue-i18n.mjs'))

enableAutoUnmount(afterEach)

// Hoisted service, notification, clipboard, and amount-format mocks let assertions observe
// the production page's displayed values and completed transfer feedback.
const {
  getAffiliateDetail,
  transferAffiliateQuota,
  showError,
  showSuccess,
  refreshUser,
  copyToClipboard,
  formatBalanceAmount,
} = vi.hoisted(() => ({
  getAffiliateDetail: vi.fn(),
  transferAffiliateQuota: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
  refreshUser: vi.fn(),
  copyToClipboard: vi.fn(),
  formatBalanceAmount: vi.fn(),
}))

vi.mock('@/api/user', () => ({
  default: {
    getAffiliateDetail,
    transferAffiliateQuota,
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
    showSuccess,
  }),
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    refreshUser,
  }),
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({
    copyToClipboard,
  }),
}))

vi.mock('@/composables/useBalanceDisplay', () => ({
  useBalanceDisplay: () => ({
    balanceUnitName: ref('推理积分'),
    formatBalanceAmount,
  }),
}))

// Use a non-dollar balance symbol so assertions prove the page delegates amounts to the configured balance formatter.
const affiliateDetail: UserAffiliateDetail = {
  user_id: 1,
  aff_code: 'INVITE20',
  inviter_id: null,
  aff_count: 1,
  aff_quota: 200,
  aff_frozen_quota: 25,
  aff_history_quota: 325,
  effective_rebate_rate_percent: 20,
  invitees: [
    {
      user_id: 2,
      email: 'i***e@example.com',
      username: 'invitee',
      created_at: '2026-07-17T03:00:00Z',
      total_rebate: 200,
    },
  ],
}

// mountView renders the affiliate page through a slot-preserving layout stub. Callers settle
// its initial detail promise before inspecting loaded amounts or invoking transfer and copy
// actions.
function mountView(locale = 'zh') {
  return mount(AffiliateView, {
    attachTo: document.body,
    global: {
      plugins: [createI18n({ legacy: false, locale, messages: { en, zh } })],
      stubs: {
        AppLayout: {
          template: '<main><header><slot name="page-heading-actions" /></header><slot /></main>',
        },
        Icon: true,
      },
    },
  })
}

describe('AffiliateView', () => {
  beforeEach(() => {
    getAffiliateDetail.mockReset()
    transferAffiliateQuota.mockReset()
    showError.mockReset()
    showSuccess.mockReset()
    refreshUser.mockReset()
    copyToClipboard.mockReset()
    formatBalanceAmount.mockReset()

    getAffiliateDetail.mockResolvedValue(affiliateDetail)
    transferAffiliateQuota.mockResolvedValue({ transferred_quota: 200, balance: 500 })
    refreshUser.mockResolvedValue(undefined)
    copyToClipboard.mockResolvedValue(true)
    formatBalanceAmount.mockImplementation(
      (value: number | null | undefined) => `积分${Number(value ?? 0).toFixed(2)}`,
    )
  })

  // Affiliate detail includes available, historical, frozen, and invitee rebate amounts. The
  // test protects use of the configured balance formatter for every displayed amount in the
  // page.
  it('uses the configured balance unit for every affiliate amount', async () => {
    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.text()).toContain('积分200.00')
    expect(wrapper.text()).toContain('积分325.00')
    expect(wrapper.text()).toContain('积分25.00')
    expect(wrapper.text()).not.toContain('US$')
    expect(formatBalanceAmount).toHaveBeenCalledWith(affiliateDetail.aff_quota)
    expect(formatBalanceAmount).toHaveBeenCalledWith(affiliateDetail.aff_history_quota)
    expect(formatBalanceAmount).toHaveBeenCalledWith(affiliateDetail.aff_frozen_quota)
    expect(formatBalanceAmount).toHaveBeenCalledWith(affiliateDetail.invitees[0].total_rebate)
  })

  // Only the transfer is a primary action. Both the rules and the share hint
  // must use the user's effective rebate percentage.
  it('opens the rules from a neutral heading control and closes them on Escape or outside click', async () => {
    getAffiliateDetail.mockResolvedValueOnce({
      ...affiliateDetail,
      effective_rebate_rate_percent: 17.456,
    })
    const wrapper = mountView()
    await flushPromises()

    const trigger = wrapper.get('header button')
    expect(trigger.text()).toBe('返利规则')
    expect(trigger.classes()).toContain('btn-ghost')
    expect(trigger.classes()).not.toContain('btn-primary')
    expect(trigger.attributes('aria-expanded')).toBe('false')
    expect(wrapper.find('#affiliate-rules').exists()).toBe(false)
    expect(wrapper.get('strong').text()).toBe('17.46%')
    expect(wrapper.findAll('button.btn-primary')).toHaveLength(1)
    expect(wrapper.get('button.btn-primary').attributes('data-testid')).toBe('affiliate-transfer')

    await trigger.trigger('click')
    expect(trigger.attributes('aria-expanded')).toBe('true')
    const rules = wrapper.get('#affiliate-rules')
    expect(rules.text()).toContain('17.46%')
    expect(rules.text()).toContain('推理积分')
    await trigger.trigger('keydown', { key: 'Escape' })
    expect(trigger.attributes('aria-expanded')).toBe('false')
    await trigger.trigger('click')
    await wrapper.get('table').trigger('click')
    expect(trigger.attributes('aria-expanded')).toBe('false')
  })

  // Only the confirmed amount goes into the success notice. A second submission
  // remains blocked until the detail and account balance have both refreshed.
  it('reports the transferred amount and prevents repeated transfers during refresh', async () => {
    const refresh = Promise.withResolvers<void>()
    refreshUser.mockReturnValueOnce(refresh.promise)
    transferAffiliateQuota.mockResolvedValueOnce({ transferred_quota: 201, balance: 501 })
    const wrapper = mountView()
    await flushPromises()

    const button = wrapper.get('[data-testid="affiliate-transfer"]')
    await button.trigger('click')
    await flushPromises()
    expect(button.attributes('disabled')).toBeDefined()
    await button.trigger('click')
    expect(transferAffiliateQuota).toHaveBeenCalledOnce()
    expect(showSuccess).toHaveBeenCalledWith('已转入余额：积分201.00')
    expect(getAffiliateDetail).toHaveBeenCalledTimes(2)
    expect(wrapper.find('[data-loading-skeleton]').exists()).toBe(false)
    refresh.resolve()
    await flushPromises()
    expect(button.attributes('disabled')).toBeUndefined()
  })

  // Loading must not display a synthetic percentage, financial amount or empty list.
  it('keeps zero balances distinct from loading and hides a zero frozen amount', async () => {
    getAffiliateDetail.mockResolvedValueOnce({
      ...affiliateDetail,
      aff_quota: 0,
      aff_frozen_quota: 0,
      aff_count: 0,
      invitees: [],
    })
    const wrapper = mountView('en')
    expect(wrapper.get('[data-loading-skeleton]').attributes('aria-busy')).toBe('true')
    expect(wrapper.text()).not.toContain('0%')
    expect(wrapper.text()).not.toContain('积分0.00')
    expect(wrapper.find('.empty-state').exists()).toBe(false)
    await flushPromises()
    expect(wrapper.get('[data-testid="affiliate-transfer"]').attributes('disabled')).toBeDefined()
    expect(wrapper.text()).toContain('积分0.00')
    expect(wrapper.text()).not.toContain('frozen')
    expect(wrapper.get('.empty-state').text()).toContain(en.affiliate.invitees.empty)
    expect(wrapper.get('header button').text()).toBe(en.affiliate.rules.title)
  })

  // An unavailable summary is not an empty account. Retrying must restore the same
  // share tools and effective rate as a successful first load.
  it('recovers from an initial load failure without showing made-up amounts', async () => {
    getAffiliateDetail.mockRejectedValueOnce(new Error('offline'))
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.text()).toContain(zh.affiliate.loadFailed)
    expect(wrapper.find('[data-testid="affiliate-transfer"]').exists()).toBe(false)
    expect(wrapper.get('header button').attributes('disabled')).toBeDefined()

    await wrapper.get('.empty-state button').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="affiliate-code"]').text()).toBe(affiliateDetail.aff_code)
    expect(wrapper.get('strong').text()).toBe('20%')
    expect(wrapper.get('header button').attributes('disabled')).toBeUndefined()
  })

  // The API can return fewer recent invitees than the account's lifetime count.
  it('distinguishes total invitations from the recent list', async () => {
    getAffiliateDetail.mockResolvedValueOnce({ ...affiliateDetail, aff_count: 105 })
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.get('dl').text()).toContain('105 人')
    expect(wrapper.text()).toContain('仅显示最近 1 条')
    expect(wrapper.get('tbody').text()).toContain('invitee')
    expect(wrapper.get('tbody').text()).toContain('i***e@example.com')
  })

  // Each full-width control displays its value and names its copy action to screen readers.
  it.each([
    ['zh', zh],
    ['en', en],
  ] as const)('labels both copy actions in %s', async (locale, messages) => {
    const wrapper = mountView(locale)
    await flushPromises()

    const copyCode = wrapper.get('[data-testid="affiliate-copy-code"]')
    const copyLink = wrapper.get('[data-testid="affiliate-copy-link"]')
    expect(copyCode.text()).toBe(affiliateDetail.aff_code)
    expect(copyLink.text()).toBe(
      `${window.location.origin}/register?aff=${affiliateDetail.aff_code}`,
    )
    expect(copyCode.attributes('aria-label')).toBe(messages.affiliate.copyCode)
    expect(copyLink.attributes('aria-label')).toBe(messages.affiliate.copyLink)
    expect(copyCode.attributes('aria-describedby')).toBe(copyCode.get('code').attributes('id'))
    expect(copyLink.attributes('aria-describedby')).toBe(copyLink.get('code').attributes('id'))
  })

  // A rejected copy never claims success. A subsequent successful copy switches
  // the indicator and starts a fresh timeout even if the earlier one is pending.
  it('confirms only the last successful copy and expires its checkmark', async () => {
    const wrapper = mountView()
    await flushPromises()
    const code = wrapper.get('[data-testid="affiliate-copy-code"]')
    const link = wrapper.get('[data-testid="affiliate-copy-link"]')
    vi.useFakeTimers()
    try {
      copyToClipboard.mockResolvedValueOnce(false)
      await code.get('code').trigger('click')
      expect(code.get('icon-stub').attributes('name')).toBe('copy')
      await code.get('code').trigger('click')
      expect(code.get('icon-stub').attributes('name')).toBe('check')
      await vi.advanceTimersByTimeAsync(COPY_FEEDBACK_MS / 2)
      await link.get('icon-stub').trigger('click')
      expect(code.get('icon-stub').attributes('name')).toBe('copy')
      await vi.advanceTimersByTimeAsync(COPY_FEEDBACK_MS / 2)
      expect(link.get('icon-stub').attributes('name')).toBe('check')
      await vi.advanceTimersByTimeAsync(COPY_FEEDBACK_MS / 2)
      expect(link.get('icon-stub').attributes('name')).toBe('copy')
    } finally {
      vi.useRealTimers()
    }
  })

  // An absent code must not leave a copyable registration URL with an empty query.
  it('disables both copy actions if the account has no code', async () => {
    getAffiliateDetail.mockResolvedValueOnce({ ...affiliateDetail, aff_code: '' })
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.get('[data-testid="affiliate-copy-code"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-testid="affiliate-copy-link"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-testid="affiliate-link"]').text()).toBe('')
  })

  // Both values share the same type and wrapping rules without truncating the clipboard payloads.
  it('shows and copies the complete code and registration link', async () => {
    const longCode = 'INVITE-' + 'X'.repeat(120)
    getAffiliateDetail.mockResolvedValueOnce({ ...affiliateDetail, aff_code: longCode })
    const wrapper = mountView()
    await flushPromises()

    const link = `${window.location.origin}/register?aff=${encodeURIComponent(longCode)}`
    const code = wrapper.get('[data-testid="affiliate-code"]')
    const url = wrapper.get('[data-testid="affiliate-link"]')
    expect(code.text()).toBe(longCode)
    expect(url.text()).toBe(link)
    for (const field of [code, url]) {
      expect(field.classes()).toEqual(
        expect.arrayContaining([
          'min-w-0',
          'font-sans',
          'text-sm',
          'font-normal',
          '[overflow-wrap:anywhere]',
        ]),
      )
    }

    await wrapper.get('[data-testid="affiliate-copy-code"]').trigger('click')
    await wrapper.get('[data-testid="affiliate-copy-link"]').trigger('click')

    expect(copyToClipboard).toHaveBeenNthCalledWith(1, longCode, zh.affiliate.codeCopied)
    expect(copyToClipboard).toHaveBeenNthCalledWith(2, link, zh.affiliate.linkCopied)
  })
})
