import { describe, expect, it, vi } from 'vitest'
import { createSettingsForm } from '../settingsState'
import {
  buildGatewaySettingsPayload,
  createGatewaySettingsValidation,
} from '../gatewaySettingsPayload'

/**
 * apiCostGuardSettings.spec.ts verifies default values, client-side validation
 * bounds, and bulk-save payload serialization for the API cost guard controls.
 * Assertions protect the default overdraft tolerance of 10 and ensure invalid
 * caps, tolerances, or estimate multipliers stop bulk saves with translated errors.
 */

// showErrorMock captures toast error keys reported when gateway draft bounds
// reject an out-of-range cost cap, overdraft tolerance, or estimate multiplier.
const showErrorMock = vi.fn()

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: showErrorMock,
  }),
}))

describe('API cost guard settings', () => {
  /**
   * Creating a fresh settings draft must initialize API cost guard defaults
   * matching the backend runtime contract. Assertions verify that the guard starts
   * enabled with zero single-request cap, overdraft tolerance of 10, and 1.0 multiplier.
   */
  it('initializes API cost guard defaults matching the server contract', () => {
    const form = createSettingsForm()

    expect(form.api_cost_guard_enabled).toBe(true)
    expect(form.api_cost_guard_max_request_cost).toBe(0)
    expect(form.api_cost_guard_overdraft_tolerance).toBe(10)
    expect(form.api_cost_guard_estimate_multiplier).toBe(1)
  })

  /**
   * Saving valid API cost guard settings must pass client validation and emit
   * numeric fields in the bulk gateway payload. Assertions verify that updated
   * values serialize cleanly without invoking error toasts.
   */
  it('validates and serializes valid API cost guard settings into the gateway payload', () => {
    showErrorMock.mockReset()
    const form = createSettingsForm()
    form.api_cost_guard_enabled = true
    form.api_cost_guard_max_request_cost = 25
    form.api_cost_guard_overdraft_tolerance = 10
    form.api_cost_guard_estimate_multiplier = 1.5

    const { validateAPICostGuard } = createGatewaySettingsValidation(form)
    expect(validateAPICostGuard()).toBe(true)
    expect(showErrorMock).not.toHaveBeenCalled()

    const payload = buildGatewaySettingsPayload(form, {
      normalizeUserPromptReplacementConfigForSave: () => ({ enabled: false, rules: [] }),
    })
    expect(payload.api_cost_guard_enabled).toBe(true)
    expect(payload.api_cost_guard_max_request_cost).toBe(25)
    expect(payload.api_cost_guard_overdraft_tolerance).toBe(10)
    expect(payload.api_cost_guard_estimate_multiplier).toBe(1.5)
  })

  /**
   * Out-of-range API cost guard inputs must be rejected before submitting the
   * bulk settings request. Assertions verify that negative caps, negative
   * tolerances, and multipliers outside 0.1 to 5.0 report field-specific keys.
   */
  it('rejects out-of-range API cost guard bounds with translated error keys', () => {
    const form = createSettingsForm()
    const { validateAPICostGuard } = createGatewaySettingsValidation(form)

    showErrorMock.mockReset()
    form.api_cost_guard_max_request_cost = -1
    expect(validateAPICostGuard()).toBe(false)
    expect(showErrorMock).toHaveBeenCalledWith('admin.settings.apiCostGuard.maxRequestCostError')

    showErrorMock.mockReset()
    form.api_cost_guard_max_request_cost = 0
    form.api_cost_guard_overdraft_tolerance = -0.5
    expect(validateAPICostGuard()).toBe(false)
    expect(showErrorMock).toHaveBeenCalledWith(
      'admin.settings.apiCostGuard.overdraftToleranceError',
    )

    showErrorMock.mockReset()
    form.api_cost_guard_overdraft_tolerance = 10
    form.api_cost_guard_estimate_multiplier = 0.05
    expect(validateAPICostGuard()).toBe(false)
    expect(showErrorMock).toHaveBeenCalledWith(
      'admin.settings.apiCostGuard.estimateMultiplierError',
    )

    showErrorMock.mockReset()
    form.api_cost_guard_estimate_multiplier = 5.5
    expect(validateAPICostGuard()).toBe(false)
    expect(showErrorMock).toHaveBeenCalledWith(
      'admin.settings.apiCostGuard.estimateMultiplierError',
    )
  })
})
