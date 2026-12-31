import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import BulkEditUserModal from '../BulkEditUserModal.vue'

// BulkEditUserModal.spec.ts checks selective batch-limit submission through the mounted
// administrator dialog. API and notification spies isolate request construction, while
// confirmation spies decide whether an overwrite proceeds. Tests cover field enabling,
// selection limits, explicit zero, and confirmation cancellation.

// The hoisted mutation and notification spies capture submitted limits and feedback
// while keeping batch updates local to the component tests.
const { batchUpdateLimits, showSuccess, showError } = vi.hoisted(() => ({
  batchUpdateLimits: vi.fn(), // Batch-limit mutation spy.
  showSuccess: vi.fn(), // Success notification spy.
  showError: vi.fn(), // Error notification spy.
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    users: {
      batchUpdateLimits, // Batch-limit mutation spy.
    }, // User endpoint substitutes.
  }, // Administrator API substitute.
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showSuccess, // Success notification spy.
    showError, // Error notification spy.
  }), // Application notification-store substitute.
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${JSON.stringify(params)}` : key, // Translation key passthrough.
  }), // Translation composable substitute.
}))

// mountModal opens the batch editor for two selected users with dialog slots stubbed.
// It returns the mounted wrapper for input and event assertions; the caller owns its
// eventual unmounting after component interactions finish.
const mountModal = () =>
  mount(BulkEditUserModal, {
    props: {
      show: true, // Parent-controlled dialog visibility.
      canEditRate: true, // Allow editing personal rates.
      selectedIds: [4, 7], // Selected user identifiers.
    }, // Accepted component props.
    global: {
      stubs: {
        BaseDialog: {
          props: ['show', 'title'], // Accepted component props.
          emits: ['close'], // Declared component events.
          template: '<div v-if="show"><slot /><slot name="footer" /></div>', // Rendered stub markup.
        }, // Dialog rendering substitute.
      }, // Replaced child components.
    }, // Mount-wide component overrides.
  })

describe('BulkEditUserModal', () => {
  beforeEach(() => {
    batchUpdateLimits.mockReset()
    showSuccess.mockReset()
    showError.mockReset()
    batchUpdateLimits.mockResolvedValue({
      affected: 2, // Updated user count.
    })
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  // An enabled concurrency field starts blank after the modal opens. The submit button
  // must remain disabled until that field contains a value accepted by the parser.
  it('disables submission until at least one enabled field has a value', async () => {
    const wrapper = mountModal()

    expect(wrapper.get('[data-test="submit"]').attributes('disabled')).toBeDefined()

    await wrapper.get('[data-testid="enable-concurrency"]').setValue(true)
    expect(wrapper.get('[data-test="submit"]').attributes('disabled')).toBeDefined()

    await wrapper.get('[data-test="concurrency-input"]').setValue('5')
    expect(wrapper.get('[data-test="submit"]').attributes('disabled')).toBeUndefined()
  })

  // The selection contains 501 users even though the concurrency draft is valid. The
  // dialog must show the selection-limit message and keep submission disabled.
  it('disables submission when more than 500 users are selected', async () => {
    const wrapper = mountModal()
    await wrapper.setProps({
      selectedIds: Array.from(
        {
          length: 501, // Requested fixture entry count.
        },
        (_, index) => index + 1,
      ), // Selected user identifiers.
    })
    await wrapper.get('[data-testid="enable-concurrency"]').setValue(true)
    await wrapper.get('[data-test="concurrency-input"]').setValue('5')

    expect(wrapper.text()).toContain('admin.users.bulkLimits.selectionLimit')
    expect(wrapper.get('[data-test="submit"]').attributes('disabled')).toBeDefined()
  })

  // RPM is enabled with explicit zero while concurrency remains disabled. Confirmation
  // must describe unlimited RPM, and the request must contain only RPM plus the
  // selected targets.
  it('submits only the enabled RPM field and preserves zero as unlimited', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = mountModal()

    await wrapper.get('[data-testid="enable-rpm-limit"]').setValue(true)
    await wrapper.get('[data-test="rpm-limit-input"]').setValue('0')
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(batchUpdateLimits).toHaveBeenCalledWith({
      user_ids: [4, 7], // Explicit update targets.
      all: false, // All-user update flag.
      rpm_limit: 0, // Requests per minute.
    })
    expect(confirm).toHaveBeenCalledWith(
      expect.stringContaining('admin.users.bulkLimits.unlimited'),
    )
    expect(wrapper.emitted('success')).toEqual([[2]])
  })

  // Concurrency is enabled and given a value while RPM remains disabled. After
  // confirmation, the request must include concurrency and omit the untouched RPM
  // field.
  it('omits disabled fields from the request', async () => {
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = mountModal()

    await wrapper.get('[data-testid="enable-concurrency"]').setValue(true)
    await wrapper.get('[data-test="concurrency-input"]').setValue('9')
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(batchUpdateLimits).toHaveBeenCalledWith({
      user_ids: [4, 7], // Explicit update targets.
      all: false, // All-user update flag.
      concurrency: 9, // Concurrent request limit.
    })
  })

  // A mixed patch preserves the unlimited cap and the exact fractional rate.
  it('confirms and submits selected limits and the recharge rate together', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = mountModal()
    await wrapper.get('[data-testid="enable-api-key-limit"]').setValue(true)
    await wrapper.get('[data-test="api-key-limit-input"]').setValue('0')
    await wrapper.get('[data-testid="enable-recharge-multiplier"]').setValue(true)
    expect(wrapper.get('[data-test="submit"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-test="recharge-multiplier-input"]').setValue('1.25')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(confirm.mock.calls[0][0]).toContain('admin.users.form.apiKeyLimit')
    expect(confirm.mock.calls[0][0]).toContain('1.25')
    expect(batchUpdateLimits).toHaveBeenCalledExactlyOnceWith({
      user_ids: [4, 7],
      all: false,
      api_key_limit: 0,
      balance_recharge_multiplier: 1.25,
    })
    wrapper.unmount()
  })

  it('requires an explicit reset to clear the recharge rate and resets the next draft', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = mountModal()
    await wrapper.get('[data-testid="enable-recharge-multiplier"]').setValue(true)
    await wrapper.get('form').trigger('submit')
    expect(confirm).not.toHaveBeenCalled()
    const reset = wrapper.get('[data-test="reset-recharge-multiplier"]')
    const rateInput = '[data-test="recharge-multiplier-input"]'
    await wrapper.get(rateInput).setValue('1.5')
    await reset.setValue(true)
    expect(wrapper.find(rateInput).exists()).toBe(false)
    await reset.setValue(false)
    expect(wrapper.get<HTMLInputElement>(rateInput).element.value).toBe('1.5')
    await reset.setValue(true)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(confirm.mock.calls[0][0]).toContain('admin.users.bulkLimits.followGlobal')
    expect(batchUpdateLimits).toHaveBeenCalledExactlyOnceWith({
      user_ids: [4, 7],
      all: false,
      balance_recharge_multiplier: null,
    })
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    expect(
      wrapper.get<HTMLInputElement>('[data-test="reset-recharge-multiplier"]').element.checked,
    ).toBe(false)
    expect(wrapper.get('[data-test="submit"]').attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('omits a rate edit when account edit permission is unavailable', async () => {
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = mountModal()
    await wrapper.get('[data-testid="enable-recharge-multiplier"]').setValue(true)
    await wrapper.get('[data-test="recharge-multiplier-input"]').setValue('2')
    await wrapper.setProps({ canEditRate: false })
    expect(wrapper.find('[data-testid="enable-recharge-multiplier"]').exists()).toBe(false)
    await wrapper.get('[data-testid="enable-api-key-limit"]').setValue(true)
    await wrapper.get('[data-test="api-key-limit-input"]').setValue('25')
    await wrapper.get('form').trigger('submit')
    expect(batchUpdateLimits).toHaveBeenCalledExactlyOnceWith({
      user_ids: [4, 7],
      all: false,
      api_key_limit: 25,
    })
    wrapper.unmount()
  })

  it.each([
    ['api-key-limit', '-1'],
    ['api-key-limit', '1.5'],
    ['api-key-limit', '2147483648'],
    ['recharge-multiplier', '0'],
    ['recharge-multiplier', '-1'],
  ])('blocks the whole patch when %s is %s', async (id, value) => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = mountModal()
    await wrapper.get('[data-testid="enable-concurrency"]').setValue(true)
    await wrapper.get('[data-test="concurrency-input"]').setValue('3')
    await wrapper.get(`[data-testid="enable-${id}"]`).setValue(true)
    await wrapper.get(`[data-test="${id}-input"]`).setValue(value)
    expect(wrapper.get('[data-test="submit"]').attributes('disabled')).toBeDefined()
    await wrapper.get('form').trigger('submit')
    expect(confirm).not.toHaveBeenCalled()
    expect(batchUpdateLimits).not.toHaveBeenCalled()
    await wrapper.get(`[data-testid="enable-${id}"]`).setValue(false)
    expect(wrapper.get('[data-test="submit"]').attributes('disabled')).toBeUndefined()
    wrapper.unmount()
  })

  // A valid concurrency draft reaches the overwrite confirmation but the administrator
  // cancels it. The component must leave the batch mutation spy uncalled after
  // submission settles.
  it('does not call the API when overwrite confirmation is cancelled', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const wrapper = mountModal()

    await wrapper.get('[data-testid="enable-concurrency"]').setValue(true)
    await wrapper.get('[data-test="concurrency-input"]').setValue('9')
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(confirm).toHaveBeenCalledOnce()
    expect(batchUpdateLimits).not.toHaveBeenCalled()
  })
})
