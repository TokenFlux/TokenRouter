import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import PreAggregationSettings from '../PreAggregationSettings.vue'
import {
  createSettingsSaveRegistry,
  settingsSaveRegistryKey,
} from '@/composables/useSettingsSaveRegistry'

/**
 * PreAggregationSettings.spec.ts exercises the aggregation card through mounted controls
 * and the settings save registry. API and toast replacements expose saved configuration,
 * dirty-state behavior during refresh, and backfill acceptance. The rendered descriptions
 * distinguish deployment restrictions from changes that still need to be saved.
 */

// Hoisted API and toast spies let mounted lifecycle requests and registered
// save actions expose their effects without contacting the administrator service.
const { getSettings, updateSettings, backfill, showError, showSuccess } = vi.hoisted(() => ({
  getSettings: vi.fn(),
  updateSettings: vi.fn(),
  backfill: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
}))

// The server fixture combines editable settings, deployment capabilities, and
// observation timestamps so each test exercises the same complete response shape.
const response = {
  settings: {
    usage: { enabled: true, interval_seconds: 60 },
    ops: { enabled: false },
  },
  availability: {
    usage_available: true,
    ops_available: true,
    manual_backfill_available: true,
    manual_backfill_max_days: 31,
  },
  usage_status: {
    phase: 'idle',
    live_watermark: '2026-08-04T00:00:00Z',
    coverage_start: '2026-08-01T00:00:00Z',
    lag_seconds: 12,
    last_duration_ms: 250,
  },
  ops_status: { phase: 'idle', lag_seconds: 0, last_duration_ms: 120 },
}

vi.mock('@/api/admin', () => ({
  adminAPI: {
    settings: {
      getPreAggregationSettings: getSettings,
      updatePreAggregationSettings: updateSettings,
      backfillPreAggregation: backfill,
    },
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError, showSuccess }),
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: { maxDays: number }) => (params ? `${key} ${params.maxDays}` : key),
    locale: { value: 'zh-CN' },
  }),
}))

describe('PreAggregationSettings', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    getSettings.mockResolvedValue(structuredClone(response))
    updateSettings.mockResolvedValue(structuredClone(response))
    backfill.mockResolvedValue({ status: 'accepted', days: 3 })
  })

  /**
   * mountWithSaveRegistry mounts the card with a real save registry injected through Vue.
   * Tests receive both wrapper and registry so control edits can be saved through the same
   * registered target used by the settings page.
   */
  function mountWithSaveRegistry() {
    const saveRegistry = createSettingsSaveRegistry()
    const wrapper = mount(PreAggregationSettings, {
      global: { provide: { [settingsSaveRegistryKey as symbol]: saveRegistry.registry } },
    })
    return { wrapper, saveRegistry }
  }

  // Each switch and numeric input must reference its own visible explanation.
  // A custom deployment limit must reach the backfill text alongside the input bound.
  it('为预聚合控件关联说明并展示部署允许的回填天数', async () => {
    const config = structuredClone(response)
    config.availability.manual_backfill_max_days = 14
    getSettings.mockResolvedValueOnce(config)
    const { wrapper } = mountWithSaveRegistry()
    await flushPromises()

    const controls = wrapper.findAll('[role="switch"], input[type="number"]')
    const hints = controls.map((control) => {
      const id = control.attributes('aria-describedby')
      return wrapper.get(`p.input-hint[id="${id}"]`).text()
    })
    expect(hints).toEqual([
      'admin.settings.preAggregation.usageHint',
      'admin.settings.preAggregation.intervalHint',
      'admin.settings.preAggregation.opsHint',
      'admin.settings.preAggregation.backfillDaysHint 14',
    ])
  })

  // An administrator enables aggregation locally while the server still has it off.
  // The reminder must remain until a successful save allows backfill on the server.
  it('启用使用记录聚合后提示先保存再回填', async () => {
    const config = structuredClone(response)
    config.settings.usage.enabled = false
    getSettings.mockResolvedValueOnce(config)
    const { wrapper, saveRegistry } = mountWithSaveRegistry()
    await flushPromises()

    const hint = wrapper.get('[id$="-backfill-days-hint"]')
    expect(hint.text()).toContain('backfillRequiresUsage')
    await wrapper.get('[id$="-usage-enabled"]').trigger('click')
    expect(hint.text()).toContain('backfillRequiresUsage')
    await saveRegistry.saveDirty()
    expect(hint.text()).toContain('backfillDaysHint')
  })

  // The deployment can forbid manual jobs even while periodic usage aggregation runs.
  // A disabled backfill control must explain that deployment restriction.
  it('部署未开放手动回填时显示禁用原因', async () => {
    const config = structuredClone(response)
    config.availability.manual_backfill_available = false
    getSettings.mockResolvedValueOnce(config)
    const { wrapper } = mountWithSaveRegistry()
    await flushPromises()

    expect(wrapper.get('[id$="-backfill-days"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[id$="-backfill-days-hint"]').text()).toContain('backfillUnavailable')
  })

  /**
   * The mounted card loads server defaults before both switches and the interval are
   * edited. Saving through the registry sends those values and clears the dirty indicator
   * after the accepted response.
   */
  it('加载并保存唯一的预聚合运行时配置', async () => {
    const { wrapper, saveRegistry } = mountWithSaveRegistry()
    await flushPromises()
    expect(saveRegistry.dirty.value).toBe(false)

    const switches = wrapper.findAll('button[role="switch"]')
    expect(switches).toHaveLength(2)
    expect(switches[0].attributes('aria-checked')).toBe('true')
    expect(switches[1].attributes('aria-checked')).toBe('false')

    await switches[0].trigger('click')
    await switches[1].trigger('click')
    await wrapper.findAll('input[type="number"]')[0].setValue('120')
    expect(saveRegistry.dirty.value).toBe(true)

    await expect(saveRegistry.saveDirty()).resolves.toBe(true)
    await flushPromises()

    expect(updateSettings).toHaveBeenCalledWith({
      usage: { enabled: false, interval_seconds: 120 },
      ops: { enabled: true },
    })
    expect(saveRegistry.dirty.value).toBe(false)
  })

  /**
   * The interval is edited before a status refresh begins. The returned server
   * configuration must leave that unsaved input visible and keep the save registry dirty.
   */
  it('刷新运行状态时保留未保存的修改', async () => {
    const { wrapper, saveRegistry } = mountWithSaveRegistry()
    await flushPromises()

    await wrapper.findAll('input[type="number"]')[0].setValue('120')
    await wrapper.get(`button[title="common.refresh"]`).trigger('click')
    await flushPromises()

    expect(getSettings).toHaveBeenCalledTimes(2)
    expect((wrapper.findAll('input[type="number"]')[0].element as HTMLInputElement).value).toBe(
      '120',
    )
    expect(saveRegistry.dirty.value).toBe(true)
  })

  /**
   * The loaded card submits a three-day manual backfill through its action button.
   * The request carries the selected count; acceptance displays success feedback and
   * refreshes the latest settings observation.
   */
  it('提交受限天数的异步历史回填', async () => {
    const wrapper = mount(PreAggregationSettings)
    await flushPromises()

    await wrapper.findAll('input[type="number"]')[1].setValue('3')
    const start = wrapper
      .findAll('button')
      .find((button) => button.text().includes('startBackfill'))
    expect(start).toBeDefined()
    await start!.trigger('click')
    await flushPromises()

    expect(backfill).toHaveBeenCalledWith(3)
    expect(getSettings).toHaveBeenCalledTimes(2)
    expect(showSuccess).toHaveBeenCalled()
  })
})
