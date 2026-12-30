import type { RouteRecordRaw } from 'vue-router'

// admin.ts declares administrator pages and payment management destinations with lazy component loaders.
// Route metadata supplies titles and access flags to the shared guards and
// layouts; records retain their declaration order when assembled by the router.

// adminRoutes supplies the ordered records for this navigation area to the application router.
export const adminRoutes: RouteRecordRaw[] = [
  {
    path: '/admin/roles',
    name: 'AdminRoles',
    component: () => import('@/views/admin/RolesView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      titleKey: 'admin.roles.title',
      descriptionKey: 'admin.roles.description',
    },
  },
  {
    path: '/admin/access',
    name: 'AdminAccess',
    component: () => import('@/views/admin/AccessView.vue'),
    meta: { requiresAuth: true, requiresAdmin: true, titleKey: 'admin.roles.myAccess' },
  },
  {
    path: '/admin/plugins',
    name: 'Plugins',
    component: () => import('@/views/admin/plugins/PluginsView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      titleKey: 'admin.plugins.title',
      descriptionKey: 'admin.plugins.description',
    },
    // Earlier releases kept the market and source registrations behind query.tab;
    // translate those bookmarks to the directory view and the sources page.
    beforeEnter: (to) => {
      if (to.query.tab === 'indexes') return { name: 'AdminPluginSources' }
      if (to.query.tab === 'market') return { name: 'Plugins', query: { view: 'discover' } }
      return true
    },
  },
  // The sources page is declared before the detail pattern; plugin IDs always
  // contain a dot, so the literal segment never shadows an installed plugin.
  {
    path: '/admin/plugins/sources',
    name: 'AdminPluginSources',
    component: () => import('@/views/admin/plugins/PluginSourcesView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      titleKey: 'admin.plugins.sourcesPage.title',
      descriptionKey: 'admin.plugins.sourcesPage.description',
    },
  },
  {
    path: '/admin/plugins/:pluginId',
    name: 'AdminPluginDetail',
    component: () => import('@/views/admin/plugins/PluginDetailView.vue'),
    meta: { requiresAuth: true, requiresAdmin: true, titleKey: 'admin.plugins.title' },
  },
  {
    path: '/admin/ext/:pluginId/:subpath(.*)*',
    name: 'AdminPluginPage',
    component: () => import('@/views/plugin/PluginPageView.vue'),
    meta: { requiresAuth: true, requiresAdmin: true, titleKey: 'plugins.pageTitle' },
  },
  {
    path: '/admin/mcp/authorize',
    name: 'AdminMCPAuthorize',
    component: () => import('@/views/admin/McpManagementView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'MCP management',
      titleKey: 'admin.mcp.title',
      descriptionKey: 'admin.mcp.description',
    },
  },
  {
    path: '/admin/mcp',
    name: 'AdminMCP',
    component: () => import('@/views/admin/McpManagementView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'MCP management',
      titleKey: 'admin.mcp.title',
      descriptionKey: 'admin.mcp.description',
    },
  },
  {
    path: '/admin',
    redirect: '/admin/dashboard',
  },
  {
    path: '/admin/dashboard',
    name: 'AdminDashboard',
    component: () => import('@/views/admin/DashboardView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Admin Dashboard',
      titleKey: 'admin.dashboard.title',
      descriptionKey: 'admin.dashboard.description',
    },
  },
  {
    path: '/admin/ops',
    name: 'AdminOps',
    component: () => import('@/views/admin/ops/OpsDashboard.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Ops Monitoring',
      titleKey: 'admin.ops.title',
      descriptionKey: 'admin.ops.description',
    },
  },
  {
    path: '/admin/audit-logs',
    name: 'AdminAuditLogs',
    component: () => import('@/views/admin/AuditLogView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Audit Logs',
      titleKey: 'admin.audit.title',
      descriptionKey: 'admin.audit.description',
    },
  },
  {
    path: '/admin/users',
    name: 'AdminUsers',
    component: () => import('@/views/admin/UsersView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'User Management',
      titleKey: 'admin.users.title',
      descriptionKey: 'admin.users.description',
    },
  },
  {
    path: '/admin/teams',
    name: 'AdminTeams',
    component: () => import('@/views/admin/TeamsView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Team Management',
      titleKey: 'nav.teams',
      descriptionKey: 'team.description',
      requiresTeam: true,
    },
  },
  {
    path: '/admin/groups',
    name: 'AdminGroups',
    component: () => import('@/views/admin/GroupsView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Group Management',
      titleKey: 'admin.groups.title',
      descriptionKey: 'admin.groups.description',
    },
  },
  {
    path: '/admin/model-attributes',
    name: 'AdminModelAttributes',
    component: () => import('@/views/admin/ModelAttributesView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Model Attributes',
      titleKey: 'admin.modelAttributes.title',
      descriptionKey: 'admin.modelAttributes.description',
    },
  },
  {
    path: '/admin/pricing',
    name: 'AdminPricing',
    component: () => import('@/views/admin/PricingView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Price Management',
      titleKey: 'admin.pricing.title',
      descriptionKey: 'admin.pricing.description',
    },
  },
  {
    path: '/admin/subscriptions',
    name: 'AdminSubscriptions',
    component: () => import('@/views/admin/SubscriptionsView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'User Subscriptions',
      titleKey: 'admin.subscriptions.title',
      descriptionKey: 'admin.subscriptions.description',
    },
  },
  {
    path: '/admin/providers',
    name: 'AdminProviders',
    component: () => import('@/views/admin/providers/ProvidersView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Provider Management',
      titleKey: 'admin.providers.title',
      descriptionKey: 'admin.providers.description',
    },
  },
  {
    path: '/admin/announcements',
    name: 'AdminAnnouncements',
    component: () => import('@/views/admin/AnnouncementsView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Announcements',
      titleKey: 'admin.announcements.title',
      descriptionKey: 'admin.announcements.description',
    },
  },
  {
    path: '/admin/proxies',
    name: 'AdminProxies',
    component: () => import('@/views/admin/ProxiesView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Proxy Management',
      titleKey: 'admin.proxies.title',
      descriptionKey: 'admin.proxies.description',
    },
  },
  {
    path: '/admin/redeem',
    name: 'AdminRedeem',
    component: () => import('@/views/admin/RedeemView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Redeem Code Management',
      titleKey: 'admin.redeem.title',
      descriptionKey: 'admin.redeem.description',
    },
  },
  {
    path: '/admin/promo-codes',
    name: 'AdminPromoCodes',
    component: () => import('@/views/admin/PromoCodesView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Promo Code Management',
      titleKey: 'admin.promo.title',
      descriptionKey: 'admin.promo.description',
    },
  },
  {
    path: '/admin/settings',
    name: 'AdminSettings',
    component: () => import('@/views/admin/SettingsView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'System Settings',
      titleKey: 'admin.settings.title',
      descriptionKey: 'admin.settings.description',
    },
  },
  {
    path: '/admin/risk-control',
    name: 'AdminRiskControl',
    component: () => import('@/views/admin/RiskControlView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Risk Control',
      titleKey: 'admin.riskControl.title',
      descriptionKey: 'admin.riskControl.description',
      requiresRiskControl: true,
      hidePageHeading: true,
    },
  },
  {
    path: '/admin/usage',
    name: 'AdminUsage',
    component: () => import('@/views/admin/UsageView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Usage Records',
      titleKey: 'admin.usage.title',
      descriptionKey: 'admin.usage.description',
    },
  },
  {
    path: '/admin/requests',
    name: 'AdminRequests',
    component: () => import('@/views/RequestsView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Request Lookup',
      titleKey: 'requests.title',
      descriptionKey: 'requests.description',
    },
  },
  {
    path: '/admin/affiliates',
    redirect: '/admin/affiliates/invites',
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      requiresAffiliate: true,
    },
  },
  {
    path: '/admin/affiliates/invites',
    name: 'AdminAffiliateInvites',
    component: () => import('@/views/admin/affiliates/AdminAffiliateInvitesView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Affiliate Invite Records',
      titleKey: 'nav.affiliateInviteRecords',
      descriptionKey: 'admin.affiliates.invitesDescription',
      requiresAffiliate: true,
    },
  },
  {
    path: '/admin/affiliates/rebates',
    name: 'AdminAffiliateRebates',
    component: () => import('@/views/admin/affiliates/AdminAffiliateRebatesView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Affiliate Rebate Records',
      titleKey: 'nav.affiliateRebateRecords',
      descriptionKey: 'admin.affiliates.rebatesDescription',
      requiresAffiliate: true,
    },
  },
  {
    path: '/admin/affiliates/transfers',
    name: 'AdminAffiliateTransfers',
    component: () => import('@/views/admin/affiliates/AdminAffiliateTransfersView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Affiliate Transfer Records',
      titleKey: 'nav.affiliateTransferRecords',
      descriptionKey: 'admin.affiliates.transfersDescription',
      requiresAffiliate: true,
    },
  },

  {
    path: '/admin/orders/dashboard',
    name: 'AdminPaymentDashboard',
    component: () => import('@/views/admin/orders/AdminPaymentDashboardView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Payment Dashboard',
      titleKey: 'nav.paymentDashboard',
      descriptionKey: 'payment.admin.dashboardDesc',
      requiresPayment: true,
    },
  },
  {
    path: '/admin/orders',
    name: 'AdminOrders',
    component: () => import('@/views/admin/orders/AdminOrdersView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Order Management',
      titleKey: 'nav.orderManagement',
      descriptionKey: 'payment.admin.ordersPageDesc',
      requiresPayment: true,
    },
  },
  {
    path: '/admin/orders/plans',
    name: 'AdminPaymentPlans',
    component: () => import('@/views/admin/orders/AdminPaymentPlansView.vue'),
    meta: {
      requiresAuth: true,
      requiresAdmin: true,
      title: 'Subscription Plans',
      titleKey: 'nav.paymentPlans',
      descriptionKey: 'payment.admin.plansPageDesc',
      requiresPayment: true,
    },
  },
]
