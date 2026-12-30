import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import RolesView from '../RolesView.vue'
import UserRolesDialog from '@/components/admin/user/UserRolesDialog.vue'
import type { AdminUser } from '@/api/admin/users.types'

// RolesView.spec.ts verifies template copies and union previews against
// real editor controls while substituting the server and verification dialog.

const { save, assign, templates } = vi.hoisted(() => ({
  save: vi.fn(),
  assign: vi.fn(),
  templates: { support: ['users.list'] },
}))
vi.mock('@/api/admin/roles', () => ({
  getRoleDirectory: async () => ({
    roles: [
      { id: 1, name: 'Support', permissions: ['users.list'] },
      { id: 2, name: 'Finance', permissions: ['users.list', 'payment.orders.list'] },
    ],
    templates,
    permissions: [
      { id: 'users.list', title: 'Users', module: 'users' },
      { id: 'payment.orders.list', title: 'Orders', module: 'payment' },
      { id: 'roles.create', module: 'users', title: 'Create roles', protected: true },
    ],
  }),
  getRoleAssignment: async () => ({
    role_ids: [1, 2],
    version: 5,
    permissions: ['users.list', 'payment.orders.list'],
  }),
  saveRole: save,
  setRoleAssignment: assign,
  deleteRole: vi.fn(),
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn() }),
}))
vi.mock('vue-i18n', async (original) => ({
  ...(await original<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key, te: () => false, locale: { value: 'en' } }),
}))
vi.mock('@/composables/useStepUp', () => ({
  useStepUp: () => ({ run: (f: () => Promise<unknown>) => f() }),
  isStepUpCancelled: () => false,
  isStepUpBlocked: () => false,
}))
const global = {
  stubs: {
    AppLayout: { template: '<div><slot /></div>' },
    Icon: true,
    TotpStepUpDialog: true,
    ConfirmDialog: true,
    BaseDialog: {
      props: ['show'],
      template: '<div v-if="show"><slot/><slot name="footer"/></div>',
    },
  },
}

describe('role editor', () => {
  it('edits a copy and keeps protected permissions disabled', async () => {
    const view = mount(RolesView, { global })
    await flushPromises()
    await view.get('button.group').trigger('click')
    expect(view.get('input[value="roles.create"]').attributes('disabled')).toBeDefined()
    await view.get('input[value="payment.orders.list"]').setValue(true)
    const submit = view.findAll('button').find((b) => b.text() === 'common.save')
    await submit?.trigger('click')
    await flushPromises()
    expect(save).toHaveBeenCalledWith(
      expect.objectContaining({ permissions: ['users.list', 'payment.orders.list'] }),
    )
    expect(templates.support).toEqual(['users.list'])
    view.unmount()
  })
  it('retains overlapping permissions when one source is removed', async () => {
    const view = mount(UserRolesDialog, {
      global,
      props: { user: { id: 7, email: 'agent@example.invalid' } as AdminUser },
    })
    await flushPromises()
    expect(view.text()).toContain('Support · Finance')
    await view.get('input[value="2"]').setValue(false)
    expect(view.text()).toContain('Users')
    expect(view.text()).toContain('admin.roles.loss')
    await view.get('button.btn-primary').trigger('click')
    await flushPromises()
    expect(assign).toHaveBeenCalledWith(7, [1], 5)
    view.unmount()
  })
})
