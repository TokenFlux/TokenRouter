import { flushPromises, mount } from '@vue/test-utils'
import { expect, it, vi } from 'vitest'
import PluginLogsPanel from '../detail/PluginLogsPanel.vue'
import { installationFixture } from './fixtures'

// PluginLogsPanel.spec.ts checks the refresh indicator against the log polling switch.

vi.mock('@/api/admin/plugins', () => ({ logs: async () => [] }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({}) }))
vi.mock('vue-i18n', async (original) => ({
  ...(await original<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key }),
}))

it('marks the refresh button only while polling is enabled', async () => {
  const wrapper = mount(PluginLogsPanel, {
    props: { installation: installationFixture() },
    global: { stubs: { Icon: true } },
  })
  await flushPromises()
  const refresh = wrapper.get('button[aria-label="common.refresh"]')
  expect(refresh.classes()).toContain('btn-auto-refresh-active')
  await wrapper.get('[role="switch"]').trigger('click')
  expect(refresh.classes()).not.toContain('btn-auto-refresh-active')
  wrapper.unmount()
})
