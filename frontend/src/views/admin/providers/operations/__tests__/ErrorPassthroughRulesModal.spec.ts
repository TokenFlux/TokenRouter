import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import ErrorPassthroughRulesModal from '../ErrorPassthroughRulesModal.vue'
import type { ErrorPassthroughRule } from '@/api/admin/errorPassthrough'

// ErrorPassthroughRulesModal.spec.ts verifies rule-table behavior labels,
// create and edit form submissions, and mutual exclusion between
// skip_monitoring and skip_sla in the error passthrough editor. It stubs dialog
// chrome and admin API calls to isolate modal state transitions and submitted
// rule payloads.

const { listRules, createRule, updateRule, deleteRule, toggleEnabled, showError, showSuccess } =
  vi.hoisted(() => ({
    listRules: vi.fn(),
    createRule: vi.fn(),
    updateRule: vi.fn(),
    deleteRule: vi.fn(),
    toggleEnabled: vi.fn(),
    showError: vi.fn(),
    showSuccess: vi.fn(),
  }))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    errorPassthrough: {
      list: listRules,
      create: createRule,
      update: updateRule,
      delete: deleteRule,
      toggleEnabled,
    },
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
    showSuccess,
  }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

// makeRule returns a complete ErrorPassthroughRule fixture with optional overrides
// so individual tests only specify the flags under verification.
function makeRule(overrides: Partial<ErrorPassthroughRule> = {}): ErrorPassthroughRule {
  return {
    id: 1,
    name: 'Context limit',
    enabled: true,
    priority: 1,
    error_codes: [400],
    keywords: ['prompt is too long'],
    match_mode: 'any',
    platforms: ['openai'],
    passthrough_code: true,
    response_code: null,
    passthrough_body: true,
    custom_message: null,
    skip_monitoring: false,
    skip_sla: false,
    description: null,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

// mountModal mounts ErrorPassthroughRulesModal with lightweight dialog stubs so
// nested create/edit controls remain directly queryable inside the wrapper.
function mountModal() {
  return mount(ErrorPassthroughRulesModal, {
    props: { show: false },
    global: {
      stubs: {
        BaseDialog: {
          props: ['show', 'title'],
          template: '<div v-if="show" class="dialog-stub"><slot /><slot name="footer" /></div>',
        },
        ConfirmDialog: true,
        EmptyState: true,
        Icon: true,
        TableSkeletonBody: true,
        Toggle: true,
      },
    },
  })
}

describe('ErrorPassthroughRulesModal', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    listRules.mockResolvedValue([])
    createRule.mockResolvedValue(makeRule({ id: 2, skip_sla: true }))
    updateRule.mockResolvedValue(makeRule({ id: 1, skip_sla: true }))
  })

  // Opening the modal with a skip_sla rule and a skip_monitoring rule must render
  // the skipSLA label only for the SLA-only rule and skipMonitoring for the other.
  it('renders skipSLA behavior label in the rules table', async () => {
    listRules.mockResolvedValue([
      makeRule({ id: 1, name: 'SLA only', skip_sla: true, skip_monitoring: false }),
      makeRule({ id: 2, name: 'No monitoring', skip_sla: true, skip_monitoring: true }),
    ])

    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()

    const rows = wrapper.findAll('tbody tr')
    expect(rows).toHaveLength(2)
    expect(rows[0].text()).toContain('admin.errorPassthrough.skipSLA')
    expect(rows[0].text()).not.toContain('admin.errorPassthrough.skipMonitoring')
    expect(rows[1].text()).toContain('admin.errorPassthrough.skipMonitoring')
    expect(rows[1].text()).not.toContain('admin.errorPassthrough.skipSLA')
  })

  // Creating a rule after toggling skip_monitoring and then skip_sla must uncheck
  // skip_monitoring automatically and submit skip_sla=true with skip_monitoring=false.
  it('keeps skip_monitoring and skip_sla mutually exclusive on create', async () => {
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()

    const createButton = wrapper
      .findAll('button')
      .find((btn) => btn.text().includes('admin.errorPassthrough.createRule'))
    expect(createButton).toBeDefined()
    await createButton!.trigger('click')

    const form = wrapper.find('form')
    await form.find('input[required]').setValue('Expected 400')
    const errorCodesInput = form.find(
      'input[placeholder="admin.errorPassthrough.form.errorCodesPlaceholder"]',
    )
    await errorCodesInput.setValue('400')

    const skipMonitoringLabel = form
      .findAll('label')
      .find((label) => label.text().includes('admin.errorPassthrough.form.skipMonitoring'))
    const skipSLALabel = form
      .findAll('label')
      .find((label) => label.text().includes('admin.errorPassthrough.form.skipSLA'))
    expect(skipMonitoringLabel).toBeDefined()
    expect(skipSLALabel).toBeDefined()

    const skipMonitoringInput = skipMonitoringLabel!.find('input[type="checkbox"]')
    const skipSLAInput = skipSLALabel!.find('input[type="checkbox"]')

    await skipMonitoringInput.setValue(true)
    expect((skipMonitoringInput.element as HTMLInputElement).checked).toBe(true)
    expect((skipSLAInput.element as HTMLInputElement).checked).toBe(false)

    await skipSLAInput.setValue(true)
    expect((skipMonitoringInput.element as HTMLInputElement).checked).toBe(false)
    expect((skipSLAInput.element as HTMLInputElement).checked).toBe(true)

    await form.trigger('submit')
    await flushPromises()

    expect(createRule).toHaveBeenCalledWith(
      expect.objectContaining({
        name: 'Expected 400',
        error_codes: [400],
        skip_monitoring: false,
        skip_sla: true,
      }),
    )
  })

  // Programmatic form submission must enforce the same range as the API.
  it.each([399, 400, 413, 450.5, 599, 600])(
    'validates custom response status %s',
    async (status) => {
      listRules.mockResolvedValue([makeRule({ passthrough_code: false, response_code: 422 })])
      const wrapper = mountModal()
      await wrapper.setProps({ show: true })
      await flushPromises()
      await wrapper.get('button[title="common.edit"]').trigger('click')
      const form = wrapper.get('form')
      await form.get('input[min="400"][max="599"]').setValue(String(status))
      await form.trigger('submit')
      await flushPromises()
      if ([400, 413, 599].includes(status)) {
        expect(updateRule).toHaveBeenCalledWith(
          1,
          expect.objectContaining({ response_code: status }),
        )
      } else {
        expect(updateRule).not.toHaveBeenCalled()
        expect(showError).toHaveBeenCalledWith('admin.errorPassthrough.invalidResponseCode')
      }
    },
  )

  // Editing an existing skip_monitoring rule and checking skip_sla must switch the
  // submitted update payload to skip_monitoring=false and skip_sla=true in one click.
  it('switches an existing skip_monitoring rule to skip_sla on edit', async () => {
    listRules.mockResolvedValue([
      makeRule({ id: 7, name: 'Legacy rule', skip_monitoring: true, skip_sla: false }),
    ])

    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()

    const editButton = wrapper.find('button[title="common.edit"]')
    await editButton.trigger('click')

    const form = wrapper.find('form')
    const skipSLALabel = form
      .findAll('label')
      .find((label) => label.text().includes('admin.errorPassthrough.form.skipSLA'))
    await skipSLALabel!.find('input[type="checkbox"]').setValue(true)

    await form.trigger('submit')
    await flushPromises()

    expect(updateRule).toHaveBeenCalledWith(
      7,
      expect.objectContaining({
        skip_monitoring: false,
        skip_sla: true,
      }),
    )
  })
})
