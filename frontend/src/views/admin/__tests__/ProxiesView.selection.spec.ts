import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import ProxiesView from '../ProxiesView.vue'

// ProxiesView.selection.spec.ts checks the proxy selection bar, including
// selection across viewport changes and permission-scoped actions.

const permissions = vi.hoisted(() => new Set<string>())
vi.mock('@/composables/useAdminPermission', () => ({
  useAdminPermission: () => (id: string) => permissions.has(id),
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({}) }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({}) }))
vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key }),
}))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    proxies: {
      getAllWithCount: async () => [],
      list: async () => ({
        items: [1, 2].map((id) => ({
          id,
          name: `Proxy ${id}`,
          protocol: 'http',
          status: 'active',
        })),
        total: 2,
        pages: 1,
      }),
    },
  },
}))

// Mount the production list and controls without the dialogs or navigation.
const mountView = () =>
  mount(ProxiesView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        BaseDialog: true,
        ConfirmDialog: true,
        ImportDataModal: true,
        ProxyQualityReportModal: true,
        ProxyProvidersModal: true,
        TotpStepUpDialog: true,
        Pagination: true,
        Icon: true,
      },
    },
  })

describe('proxy list selection', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    permissions.clear()
  })

  it('keeps selected cards checked when switching to the table header', async () => {
    const media = Object.assign(new EventTarget(), { matches: false })
    vi.stubGlobal('matchMedia', () => media)
    permissions.add('proxies.test.create')
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.find('[data-test="table-selection-bar"]').exists()).toBe(false)
    await wrapper.get('[data-field="name"] [data-test="select-row"]').setValue(true)
    const bar = wrapper.get('[data-test="table-selection-bar"]')
    expect(bar.text()).toContain('admin.proxies.testConnection')
    expect(bar.text()).not.toContain('admin.proxies.batchDeleteAction')
    expect(bar.text()).not.toContain('admin.proxies.qualityCheck')

    media.matches = true
    media.dispatchEvent(Object.assign(new Event('change'), { matches: true }))
    await wrapper.vm.$nextTick()
    const header = wrapper.get<HTMLInputElement>('thead [data-test="select-all"]')
    expect(header.element.indeterminate).toBe(true)
    await bar.get('[data-test="select-page"]').trigger('click')
    expect(header.element.checked).toBe(true)
    expect(wrapper.findAll('tbody tr.table-row-selected')).toHaveLength(2)
    await bar.get('[data-test="clear-selection"]').trigger('click')
    expect(header.element.checked).toBe(false)
    expect(wrapper.find('[data-test="table-selection-bar"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('omits selection when no permitted operation accepts checked proxies', async () => {
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.text()).toContain('Proxy 1')
    expect(wrapper.find('input[type="checkbox"]').exists()).toBe(false)
    wrapper.unmount()
  })
})
