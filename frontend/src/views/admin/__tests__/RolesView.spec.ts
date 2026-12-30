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
  templates: { support: ['users.list'], finance: [], operations: [], marketing: [], observer: [] },
}))
vi.mock('@/api/admin/roles', () => ({
  getRoleDirectory: async () => ({
    roles: [
      { id: 3, builtin: 'user', name: 'User', permissions: [] },
      { id: 4, builtin: 'admin', name: 'Super administrator', permissions: [] },
      { id: 1, name: 'Support', members: 1, permissions: ['users.list'] },
      { id: 2, name: 'Finance', members: 0, permissions: ['users.list', 'payment.orders.list'] },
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
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ user: { id: 8 } }) }))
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
  it('activates the link from each template card and distinguishes its icon in both themes', async () => {
    const view = mount(RolesView, { global })
    await flushPromises()
    const cards = view.findAll('button.text-link-area')
    expect(cards).toHaveLength(5)
    for (const card of cards) expect(card.get('.text-link').text()).toBe('admin.roles.use')
    const badges = cards.map((card) => card.get('.rounded-control'))
    for (const prefix of ['bg-', 'text-', 'dark:bg-', 'dark:text-']) {
      const colors = badges.map((b) => b.classes().find((c) => c.startsWith(prefix)))
      expect(colors).not.toContain(undefined)
      expect(new Set(colors).size).toBe(5)
    }
    view.unmount()
  })
  it('edits a copy and keeps protected permissions disabled', async () => {
    const view = mount(RolesView, { global })
    await flushPromises()
    await view.get('button.text-link-area').trigger('click')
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
  it('labels row actions and keeps deletion disabled for roles with members', async () => {
    const view = mount(RolesView, { global })
    await flushPromises()
    const buttons = view.findAll('button')
    const edits = buttons.filter((button) => button.text() === 'common.edit')
    const deletes = buttons.filter((button) => button.text() === 'common.delete')
    expect(edits).toHaveLength(2)
    expect(deletes).toHaveLength(2)
    expect(edits[0].get('icon-stub').attributes('name')).toBe('edit')
    expect(deletes[0].get('icon-stub').attributes('name')).toBe('trash')
    expect(deletes[0].attributes('disabled')).toBeDefined()
    expect(deletes[0].attributes('title')).toBe('admin.roles.inUse')
    expect(deletes[1].attributes('disabled')).toBeUndefined()
    view.unmount()
  })
  it('protects both built-ins and keeps custom roles when promoting a user', async () => {
    const view = mount(UserRolesDialog, {
      global,
      props: { user: { id: 7, email: 'agent@example.invalid' } as AdminUser },
    })
    await flushPromises()
    expect(view.get('input[disabled]').element).toHaveProperty('checked', true)
    await view.get('input[value="4"]').setValue(true)
    expect(view.text()).toContain('admin.roles.fullAccess')
    expect(view.get('input[value="1"]').element).toHaveProperty('checked', true)
    await view.get('button.btn-primary').trigger('click')
    await flushPromises()
    expect(assign).toHaveBeenCalledWith(7, [1, 2, 4], 5)
    view.unmount()
  })
  it('locks the current administrator’s own role', async () => {
    const view = mount(UserRolesDialog, {
      global,
      props: { user: { id: 8, email: 'self@example.invalid' } as AdminUser },
    })
    await flushPromises()
    expect(view.get('input[value="4"]').attributes('disabled')).toBeDefined()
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
    expect(view.emitted('saved')).toHaveLength(1)
    view.unmount()
  })
})
