import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ref } from 'vue'
import SettingsSaveBar from '@/components/common/settings/SettingsSaveBar.vue'
import PluginStoragePanel from '../detail/PluginStoragePanel.vue'

// PluginStoragePanel.spec.ts checks unit conversions, read-only counters and
// draft recovery using the normal administrator step-up path.
const api = vi.hoisted(() => ({
  storage: vi.fn(),
  saveStorage: vi.fn(),
  run: vi.fn(),
  success: vi.fn(),
}))
vi.mock('@/api/admin/plugins', () => ({ storage: api.storage, saveStorage: api.saveStorage }))
vi.mock('@/components/auth/TotpStepUpDialog.vue', () => ({ default: { template: '<div />' } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: api.success }) }))
vi.mock('vue-i18n', async (original) => ({
  ...(await original<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key, locale: ref('en') }),
}))
vi.mock('@/composables/useStepUp', async (original) => ({
  ...(await original<typeof import('@/composables/useStepUp')>()),
  useStepUp: () => ({ visible: ref(false), run: api.run, onCancel: vi.fn() }),
}))

const initial = { max_keys: 500000, max_bytes: 2 ** 30, used_keys: 12345, used_bytes: 2176 }
let wrapper: VueWrapper

/** render mounts a real storage form for an installation with no wallet grant. */
async function render(readOnly = false) {
  wrapper = mount(PluginStoragePanel, {
    props: { pluginId: 'test.farm', readOnly },
    global: { stubs: { Teleport: true } },
  })
  await flushPromises()
  return wrapper
}
beforeEach(() => {
  vi.resetAllMocks()
  api.storage.mockResolvedValue(initial)
  api.run.mockImplementation((action: () => Promise<unknown>) => action())
})
afterEach(() => wrapper.unmount())

describe('plugin storage administration', () => {
  // A failed write leaves both integer inputs intact for an exact retry.
  it('sends 10 GiB and six million keys without publishing the usage snapshot', async () => {
    const form = await render()
    expect(form.text()).toContain('12,345')
    expect(form.text()).toContain('1 GiB')
    expect(form.findAll('[role="meter"]')).toHaveLength(2)
    expect(form.get('#storage-size-hint').text()).toBe('admin.plugins.storage.maxBytesHint')
    expect(form.get('#storage-keys-hint').text()).toBe('admin.plugins.storage.maxKeysHint')
    await form.get('#storage-size').setValue('10')
    await form.get('#storage-keys').setValue('6000000')
    const quota = { max_bytes: 10737418240, max_keys: 6000000 }
    api.saveStorage
      .mockRejectedValueOnce({ message: 'Retry later' })
      .mockResolvedValueOnce({ ...initial, ...quota })
    await form.get('form').trigger('submit')
    await flushPromises()
    expect(form.text()).toContain('Retry later')
    expect(form.getComponent(SettingsSaveBar).props('visible')).toBe(true)
    expect((form.get('#storage-size').element as HTMLInputElement).value).toBe('10')
    await form.get('form').trigger('submit')
    await flushPromises()
    expect(api.run).toHaveBeenCalledTimes(2)
    expect(api.saveStorage).toHaveBeenLastCalledWith('test.farm', quota)
    expect(form.text()).toContain('10 GiB')
    expect(form.getComponent(SettingsSaveBar).props('visible')).toBe(false)
  })
  // Fractional, empty or unsafe fields never trigger a step-up challenge.
  it('rejects invalid numbers but allows an explicit zero with a warning', async () => {
    const form = await render()
    for (const value of ['', '-1', '1.2', '2147483648']) {
      await form.get('#storage-keys').setValue(value)
      await form.get('form').trigger('submit')
    }
    await form.get('#storage-keys').setValue('0')
    await form.get('#storage-size').setValue('8388608')
    await form.get('form').trigger('submit')
    expect(api.run).not.toHaveBeenCalled()
    await form.get('#storage-size').setValue('1')
    expect(form.text()).toContain('admin.plugins.storage.blocked')
    api.saveStorage.mockResolvedValue({ ...initial, max_keys: 0 })
    await form.get('form').trigger('submit')
    await flushPromises()
    expect(api.saveStorage).toHaveBeenCalledWith('test.farm', { max_bytes: 2 ** 30, max_keys: 0 })
  })
  // A nonintegral GiB ceiling is presented in a smaller exact unit.
  it('preserves a custom MiB ceiling and disables saving under the emergency switch', async () => {
    api.storage.mockResolvedValue({ ...initial, max_bytes: 1536 * 2 ** 20 })
    const form = await render(true)
    expect((form.get('#storage-size').element as HTMLInputElement).value).toBe('1536')
    expect(form.get('#storage-size').attributes('disabled')).toBeDefined()
    await form.get('form').trigger('submit')
    expect(api.run).not.toHaveBeenCalled()
  })
})
