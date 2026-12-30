import { describe, expect, it } from 'vitest'
import { adminStart, canAdmin, canVisitAdmin, hasAdminAccess } from '../adminAccess'

// adminAccess.spec.ts verifies that staff navigation follows the live grant set,
// including deep links and accounts that have no dashboard permission.

const staff = (...permissions: string[]) => ({
  role: 'user' as const,
  admin_access: { permissions, version: 1, role_ids: [1] },
})

describe('delegated administration', () => {
  it('starts at a permitted destination and rejects unrelated pages', () => {
    const agent = staff('payment.orders.list', 'payment.orders.get')
    expect(adminStart(agent)).toBe('/admin/orders')
    expect(canVisitAdmin(agent, '/admin/orders')).toBe(true)
    expect(canVisitAdmin(agent, '/admin/orders/plans')).toBe(false)
    expect(canVisitAdmin(agent, '/admin/roles')).toBe(false)
    expect(canAdmin(agent, 'payment.orders.refund.create')).toBe(false)
  })
  it('does not give data-only grants management access', () => {
    expect(hasAdminAccess(staff('data.upstream_cost'))).toBe(false)
    expect(adminStart(staff())).toBe('/dashboard')
    expect(canVisitAdmin(null, '/admin/dashboard')).toBe(false)
  })
  it('preserves independent MCP access and super administrator privileges', () => {
    const viewer = staff('dashboard.snapshot_v2.list', 'mcp.use')
    expect(canVisitAdmin(viewer, '/admin/mcp/authorize')).toBe(true)
    viewer.admin_access.permissions.pop()
    expect(canVisitAdmin(viewer, '/admin/mcp')).toBe(false)
    expect(canVisitAdmin({ role: 'admin' }, '/admin/roles')).toBe(true)
    expect(adminStart(staff('users.notes.update'))).toBe('/admin/access')
  })
})
