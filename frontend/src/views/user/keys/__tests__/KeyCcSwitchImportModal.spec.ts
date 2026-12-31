import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { nextTick, ref } from 'vue'
import type { ApiKey } from '@/api/keys.types'
import type { Group } from '@/api/groups.types'
import Select from '@/components/common/Select.vue'
import KeyCcSwitchImportModal from '../KeyCcSwitchImportModal.vue'

// KeyCcSwitchImportModal.spec.ts inspects generated client links using a
// synthetic key. The external protocol handler never receives the link.
vi.mock('vue-i18n', async () => ({
  ...(await vi.importActual('vue-i18n')),
  useI18n: () => ({ t: (key: string) => key }),
}))
vi.mock('@/composables/useBalanceDisplay', () => ({
  useBalanceDisplay: () => ({ balanceUnitName: ref('USD') }),
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn() }) }))
enableAutoUnmount(afterEach)
afterEach(() => vi.restoreAllMocks())

describe('CC Switch endpoint selection', () => {
  // A selection must cover both the destination and usage probe. Neither an
  // earlier opening nor a removed address authorizes another import.
  it('requires selection on every opening and exports only the selected route', async () => {
    const open = vi.spyOn(window, 'open').mockReturnValue(null)
    const row = { id: 1, group_id: 4, key: 'fake-credential' } as ApiKey
    const endpoints = [
      { id: 'a', name: 'One', endpoint: 'https://one.example/v1', description: '' },
      { id: 'b', name: 'Two', endpoint: 'https://two.example/proxy/v1beta', description: '' },
    ]
    const wrapper = mount(KeyCcSwitchImportModal, {
      props: {
        keyRow: row,
        endpoints,
        siteName: 'Example',
        groups: [{ id: 4, models: ['demo'], allowed_protocols: ['openai_responses'] } as Group],
      },
      global: {
        stubs: {
          BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
          Select: true,
        },
      },
    })
    const confirm = wrapper.get('button.btn-primary')
    expect(confirm.attributes('disabled')).toBeDefined()
    await confirm.trigger('click')
    expect(open).not.toHaveBeenCalled()
    wrapper.getComponent(Select).vm.$emit('update:modelValue', 'b')
    await nextTick()
    expect(confirm.attributes('disabled')).toBeUndefined()
    await confirm.trigger('click')
    expect(open).toHaveBeenCalledTimes(1)
    const params = new URL(String(open.mock.calls[0][0])).searchParams
    expect(params.get('endpoint')).toBe('https://two.example/proxy/v1')
    expect(params.get('apiKey')).toBe('fake-credential')
    expect(atob(params.get('usageScript')!)).toContain('https://two.example/proxy/v1/usage')
    await wrapper.setProps({ keyRow: null })
    await wrapper.setProps({ keyRow: row })
    expect(confirm.attributes('disabled')).toBeDefined()
    wrapper.getComponent(Select).vm.$emit('update:modelValue', 'b')
    await wrapper.setProps({ endpoints: [endpoints[0]] })
    expect(confirm.attributes('disabled')).toBeDefined()
    await wrapper.setProps({ endpoints: null })
    expect(confirm.attributes('disabled')).toBeDefined()
    expect(open).toHaveBeenCalledTimes(1)
  })
})
