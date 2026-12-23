import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import RequestIdFilterField from '@/components/common/RequestIdFilterField.vue'
import FilterTextInput from '@/components/common/FilterTextInput.vue'
import OpsTimeRangeDialog from '../OpsTimeRangeDialog.vue'
import { flushPromises, mount } from '@vue/test-utils'
import OpsSystemLogTable from '../OpsSystemLogTable.vue'
import enLocale from '@/i18n/locales/en'
import zhLocale from '@/i18n/locales/zh'

// OpsSystemLogTable.spec.ts checks host filters and localized failure feedback
// in the system log table. API doubles expose list and configuration requests,
// confirmation is controlled in tests, and shipped dictionaries supply the
// English and Chinese messages shown when those requests fail.

// API and notification doubles capture host filters, cleanup requests, runtime
// configuration writes, and the error messages reported by each failed operation.
const mockListSystemLogs = vi.fn()
const mockCleanupSystemLogs = vi.fn()
const mockGetSystemLogSinkHealth = vi.fn()
const mockGetRuntimeLogConfig = vi.fn()
const mockUpdateRuntimeLogConfig = vi.fn()
const mockResetRuntimeLogConfig = vi.fn()
const mockShowError = vi.fn()
const mockShowSuccess = vi.fn()

// Use the shipped catalogs to verify both button names and notifications.
const messages = { en: enLocale, zh: zhLocale }

vi.mock('@/api/admin/ops', () => ({
  opsAPI: {
    listSystemLogs: (...args: any[]) => mockListSystemLogs(...args),
    cleanupSystemLogs: (...args: any[]) => mockCleanupSystemLogs(...args),
    getSystemLogSinkHealth: (...args: any[]) => mockGetSystemLogSinkHealth(...args),
    getRuntimeLogConfig: (...args: any[]) => mockGetRuntimeLogConfig(...args),
    updateRuntimeLogConfig: (...args: any[]) => mockUpdateRuntimeLogConfig(...args),
    resetRuntimeLogConfig: (...args: any[]) => mockResetRuntimeLogConfig(...args),
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: mockShowError,
    showSuccess: mockShowSuccess,
  }),
}))

// Keep actual controls and confirmation actions, but render dialogs in place.
async function mountLogs(language: 'zh' | 'en' = 'zh') {
  const i18n = createI18n({ legacy: false, locale: language, messages })
  const wrapper = mount(OpsSystemLogTable, {
    global: {
      plugins: [i18n],
      stubs: {
        BaseDialog: {
          props: { show: Boolean },
          template: '<div v-if="show"><slot/><slot name="footer"/></div>',
        },
        MotionTransition: { template: '<div><slot/></div>' },
        Pagination: true,
      },
    },
  })
  await flushPromises()
  const click = async (label: string) => {
    const button = wrapper
      .findAll('button')
      .find((item) => item.text() === label || item.attributes('aria-label') === label)
    expect(button, label).toBeDefined()
    await button!.trigger('click')
    await flushPromises()
  }
  // Use the panel's own reset and toggle behavior rather than injecting values.
  async function openFilters() {
    await wrapper.get('button[aria-label="筛选"]').trigger('click')
    await flushPromises()
  }
  async function selectCustom() {
    await openFilters()
    await wrapper.get('.filter-field-heading').trigger('click')
    await wrapper.get('.filter-options-more').trigger('click')
    await wrapper.get('[data-value="custom"]').trigger('click')
    await flushPromises()
  }
  return { wrapper, click, openFilters, selectCustom }
}

// Runtime and sink fixtures let initial component reads settle while host and
// cleanup assertions focus on their own request fields.
const runtimeConfig = {
  level: 'info',
  enable_sampling: false,
  sampling_initial: 100,
  sampling_thereafter: 100,
  caller: true,
  stacktrace_level: 'error',
  retention_days: 30,
}

const sinkHealth = {
  queue_depth: 0,
  queue_capacity: 5000,
  dropped_count: 0,
  write_failed_count: 0,
  written_count: 1,
  avg_write_delay_ms: 0,
}

describe('OpsSystemLogTable host support', () => {
  // Restore browser and console spies after each case so a failed request does
  // not suppress diagnostics or carry confirmation behavior into later fixtures.
  afterEach(() => {
    vi.restoreAllMocks()
    vi.useRealTimers()
  })

  beforeEach(() => {
    vi.clearAllMocks()
    mockListSystemLogs.mockResolvedValue({
      items: [
        {
          id: 1,
          created_at: '2026-07-14T00:10:01Z',
          host: 'api-node-1',
          level: 'warn',
          component: 'app',
          message: 'request failed',
        },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    })
    mockCleanupSystemLogs.mockResolvedValue({ deleted: 1 })
    mockGetSystemLogSinkHealth.mockResolvedValue(sinkHealth)
    mockGetRuntimeLogConfig.mockResolvedValue(runtimeConfig)
    mockUpdateRuntimeLogConfig.mockResolvedValue(runtimeConfig)
    mockResetRuntimeLogConfig.mockResolvedValue(runtimeConfig)
  })

  // List, save, and reset requests fail without a server display message.
  // Each action must report its own translated toast in both supported languages.
  it.each([
    ['en', 'load', 'Failed to load system logs'],
    ['zh', 'load', '系统日志加载失败'],
    ['en', 'save', 'Failed to save logging configuration'],
    ['zh', 'save', '保存日志配置失败'],
    ['en', 'reset', 'Failed to reset logging configuration'],
    ['zh', 'reset', '回滚日志配置失败'],
  ] as const)('localizes %s %s failures', async (language, action, expected) => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const request = {
      load: mockListSystemLogs,
      save: mockUpdateRuntimeLogConfig,
      reset: mockResetRuntimeLogConfig,
    }[action]
    request.mockRejectedValueOnce(new Error('network unavailable'))
    const { wrapper, click } = await mountLogs(language)
    if (action !== 'load') {
      const labels = messages[language].admin.ops.systemLogs
      await click(labels.config)
      if (action === 'save') {
        await wrapper.get('form').trigger('submit')
      } else {
        await click(labels.resetConfig)
        expect(mockResetRuntimeLogConfig).not.toHaveBeenCalled()
        await wrapper.getComponent(ConfirmDialog).get('button.btn-primary').trigger('click')
      }
      await flushPromises()
    }

    expect(request).toHaveBeenCalled()
    expect(mockShowError).toHaveBeenLastCalledWith(expected)
    expect(console.error).toHaveBeenCalledWith(
      expect.stringMatching(/^\[Ops(SystemLogTable|RuntimeLogDialog)\] Failed to /),
      expect.any(Error),
    )
    wrapper.unmount()
  })

  // A failed query carries a server-specific display detail in a Chinese session.
  // The toast must retain that detail instead of replacing it with generic translated text.
  it('retains server details for a failed log query', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    mockListSystemLogs.mockRejectedValueOnce({
      response: { data: { detail: 'Log storage is unavailable' } },
    })
    const { wrapper } = await mountLogs()
    expect(mockShowError).toHaveBeenLastCalledWith('Log storage is unavailable')
    wrapper.unmount()
  })

  // One toolbar refresh updates both displayed records and ingestion health.
  it('combines refresh and resets menu fields without losing the keyword', async () => {
    const { wrapper, openFilters } = await mountLogs()
    expect(wrapper.findAll('input')).toHaveLength(1)
    await wrapper.get('button[aria-label="刷新"]').trigger('click')
    await flushPromises()
    expect(mockListSystemLogs).toHaveBeenCalledTimes(2)
    expect(mockGetSystemLogSinkHealth).toHaveBeenCalledTimes(2)
    await wrapper.get('input').setValue('timeout')
    await openFilters()
    await wrapper.get('[data-value="warn"]').trigger('click')
    await flushPromises()
    expect(mockListSystemLogs.mock.lastCall?.[0]).toMatchObject({ q: 'timeout', level: 'warn' })
    expect(wrapper.get('button[aria-label="筛选"]').text()).toBe('1')
    await wrapper.get('[data-testid="filter-reset"]').trigger('click')
    expect(mockListSystemLogs.mock.lastCall?.[0].level).toBeUndefined()
    expect(mockListSystemLogs.mock.lastCall?.[0].q).toBe('timeout')
    wrapper.unmount()
  })

  // A dashboard refresh during confirmation cannot move the deletion window.
  it('freezes the confirmed host and the listed interval across refreshes', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2026-07-14T01:00:00Z'))
    const { wrapper, click } = await mountLogs()
    expect(wrapper.text()).toContain('api-node-1')
    await wrapper.get('button[aria-label="筛选"]').trigger('click')
    await flushPromises()
    const host = wrapper
      .findAllComponents(FilterTextInput)
      .find((input) => input.props('placeholder') === '主机名')!
    await host.get('input').setValue(' api-node-2 ')
    await host.get('input').trigger('keydown.enter')
    await flushPromises()
    const selection = {
      host: 'api-node-2',
      start_time: '2026-07-14T00:00:00.000Z',
      end_time: '2026-07-14T01:00:00.000Z',
    }
    expect(mockListSystemLogs).toHaveBeenLastCalledWith({ ...selection, page: 1, page_size: 20 })
    await click('清理匹配日志')
    expect(mockCleanupSystemLogs).not.toHaveBeenCalled()
    const dialog = wrapper.getComponent(ConfirmDialog)
    expect(dialog.text()).toContain('api-node-2')
    vi.setSystemTime(new Date('2026-07-14T01:01:00Z'))
    await wrapper.setProps({ refreshToken: 1 })
    await dialog.get('button.btn-danger').trigger('click')
    expect(mockCleanupSystemLogs).toHaveBeenCalledWith(selection)
    wrapper.unmount()
  })

  // The default preset is not enough to confirm a deletion. A custom window is
  // explicit and should still report the server's filter-required error.
  it('rejects an empty cleanup and reports a localized server rejection', async () => {
    const { wrapper, click, selectCustom } = await mountLogs()
    expect(wrapper.text()).not.toContain('清理匹配日志')
    expect(wrapper.findAll('input')).toHaveLength(1)
    expect(mockCleanupSystemLogs).not.toHaveBeenCalled()
    await selectCustom()
    wrapper
      .getComponent(OpsTimeRangeDialog)
      .vm.$emit('apply', '2026-07-14T01:00:00Z', '2026-07-14T02:00:00Z')
    await flushPromises()
    mockCleanupSystemLogs.mockRejectedValueOnce({
      reason: 'OPS_SYSTEM_LOG_CLEANUP_FILTER_REQUIRED',
      message: 'cleanup filter required',
    })
    const spy = vi.spyOn(console, 'error').mockImplementation(() => {})
    await click('清理匹配日志')
    await wrapper.getComponent(ConfirmDialog).get('button.btn-danger').trigger('click')
    await flushPromises()
    expect(mockCleanupSystemLogs).toHaveBeenCalledWith({
      start_time: '2026-07-14T01:00:00Z',
      end_time: '2026-07-14T02:00:00Z',
    })
    expect(spy).toHaveBeenCalled()
    expect(mockShowError).toHaveBeenCalledTimes(1)
    expect(mockShowError).toHaveBeenLastCalledWith(
      zhLocale.admin.ops.systemLogs.cleanupFilterRequired,
    )
    wrapper.unmount()
  })

  // ID lookups remove the time predicate and clearing restores the time filter.
  it('uses the exact ID component and labels its unrestricted interval', async () => {
    const { wrapper, openFilters } = await mountLogs()
    await openFilters()
    const id = wrapper.getComponent(RequestIdFilterField).get('input')
    await id.setValue('  req-2  ')
    await id.trigger('keydown.enter')
    await flushPromises()
    expect(mockListSystemLogs).toHaveBeenLastCalledWith({
      request_id: 'req-2',
      page: 1,
      page_size: 20,
    })
    expect(wrapper.text()).toContain('不限时间范围')
    await wrapper
      .getComponent(RequestIdFilterField)
      .get('button.filter-text-input-clear')
      .trigger('click')
    expect(mockListSystemLogs.mock.lastCall?.[0].request_id).toBeUndefined()
    expect(mockListSystemLogs.mock.lastCall?.[0].start_time).toBeDefined()
    wrapper.unmount()
  })

  // Neither partial numbers nor stale ID drafts can broaden a destructive action.
  it('blocks cleanup after invalid or unsubmitted identity edits', async () => {
    const { wrapper, openFilters } = await mountLogs()
    await openFilters()
    const id = wrapper.getComponent(RequestIdFilterField).get('input')
    await id.setValue('req-3')
    expect(wrapper.text()).not.toContain('清理匹配日志')
    await id.trigger('keydown.enter')
    await flushPromises()
    const cleanup = wrapper.findAll('button').find((button) => button.text() === '清理匹配日志')!
    expect(cleanup.attributes('disabled')).toBeUndefined()
    await id.setValue('req-4')
    expect(cleanup.attributes('disabled')).toBeDefined()
    await id.setValue('req-3')
    expect(cleanup.attributes('disabled')).toBeUndefined()
    const user = wrapper
      .findAllComponents(FilterTextInput)
      .find((input) => input.props('placeholder') === '用户 ID')!
      .get('input')
    mockListSystemLogs.mockClear()
    for (const value of ['123x', '0', '1.2', '9007199254740992']) {
      await user.setValue(value)
      await user.trigger('keydown.enter')
      expect(user.attributes('aria-invalid')).toBe('true')
      expect(cleanup.attributes('disabled')).toBeDefined()
    }
    expect(mockListSystemLogs).not.toHaveBeenCalled()
    expect(mockCleanupSystemLogs).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  // The time-independent ID lookup does not widen the explicit deletion bounds.
  it('retains custom cleanup bounds during an all-time ID lookup', async () => {
    const { wrapper, click, selectCustom, openFilters } = await mountLogs()
    const start = '2026-07-14T01:00:00Z'
    const end = '2026-07-14T02:00:00Z'
    await selectCustom()
    wrapper.getComponent(OpsTimeRangeDialog).vm.$emit('apply', start, end)
    await flushPromises()
    await openFilters()
    const id = wrapper.getComponent(RequestIdFilterField).get('input')
    await id.setValue('req-5')
    await id.trigger('keydown.enter')
    await flushPromises()
    expect(mockListSystemLogs.mock.lastCall?.[0].start_time).toBeUndefined()
    await click('清理匹配日志')
    const dialog = wrapper.getComponent(ConfirmDialog)
    expect(dialog.text()).toContain('仅删除下方自定义时间范围内')
    await dialog.get('button.btn-danger').trigger('click')
    expect(mockCleanupSystemLogs).toHaveBeenCalledWith({
      start_time: start,
      end_time: end,
      request_id: 'req-5',
    })
    wrapper.unmount()
  })

  // Translations remain meaningful in both languages.
  it('localizes the host filter', () => {
    expect(zhLocale.admin.ops.systemLogs.host).toBe('主机名')
    expect(enLocale.admin.ops.systemLogs.host).toBe('Host')
  })
})
