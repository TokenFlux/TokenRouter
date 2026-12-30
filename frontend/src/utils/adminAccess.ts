import type { User } from '@/api/identity.types'

// adminAccess.ts keeps the sidebar, search destinations and route guards on the
// same entry requirements. Additional actions are checked by their individual IDs.

type Actor = Pick<User, 'role' | 'admin_access'> | null | undefined

// Each entry names the permissions that can render its initial view.
const destinations: Record<string, string[]> = {
  '/admin/dashboard': ['dashboard.snapshot_v2.list', 'dashboard.stats.list'],
  '/admin/users': ['users.list'],
  '/admin/orders': ['payment.orders.list'],
  '/admin/orders/dashboard': ['payment.dashboard.list'],
  '/admin/orders/plans': ['payment.plans.list'],
  '/admin/providers': ['providers.list'],
  '/admin/ops': ['ops.dashboard.overview.list', 'ops.dashboard.snapshot_v2.list'],
  '/admin/announcements': ['announcements.list'],
  '/admin/usage': ['usage.list'],
  '/admin/teams': ['teams.list'],
  '/admin/groups': ['groups.list'],
  '/admin/pricing': ['pricing.configs.list'],
  '/admin/model-attributes': ['model_attributes.configs.list'],
  '/admin/subscriptions': ['subscriptions.list'],
  '/admin/proxies': ['proxies.list'],
  '/admin/risk-control': ['risk_control.logs.list', 'risk_control.config.list'],
  '/admin/redeem': ['redeem_codes.list'],
  '/admin/promo-codes': ['promo_codes.list'],
  '/admin/requests': ['requests.list'],
  '/admin/audit-logs': ['audit_logs.list'],
  '/admin/affiliates/invites': ['affiliates.invites.list'],
  '/admin/affiliates/rebates': ['affiliates.rebates.list'],
  '/admin/affiliates/transfers': ['affiliates.transfers.list'],
  '/admin/mcp': ['mcp.use'],
  '/admin/mcp/authorize': ['mcp.use'],
}

export function canAdmin(user: Actor, operation: string): boolean {
  return user?.role === 'admin' || !!user?.admin_access?.permissions?.includes(operation)
}

export function hasAdminAccess(user: Actor): boolean {
  return (
    user?.role === 'admin' || !!user?.admin_access?.permissions?.some((p) => !p.startsWith('data.'))
  )
}

export function canVisitAdmin(user: Actor, path: string): boolean {
  if (user?.role === 'admin') return true
  if (path === '/admin/access') return hasAdminAccess(user)
  return !!destinations[path]?.some((id) => canAdmin(user, id))
}

export function adminStart(user: Actor, skip?: string): string {
  if (!hasAdminAccess(user)) return '/dashboard'
  return (
    Object.keys(destinations).find((path) => path !== skip && canVisitAdmin(user, path)) ??
    '/admin/access'
  )
}
