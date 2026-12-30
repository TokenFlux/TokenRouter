import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { IconName } from '@/components/icons/registry'
import { resolveFeatureEnabled } from '@/router/featureFlags'
import { useAdminSettingsStore } from '@/stores/adminSettings'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { usePluginsStore } from '@/stores/plugins'
import { canVisitAdmin, hasAdminAccess } from '@/utils/adminAccess'

// navigationItems.ts builds the same authorized areas, sections and destinations
// for the sidebar and global search.

export interface NavItem {
  path: string
  label: string
  icon: IconName | null
  iconSvg?: string
  visible?: boolean
}

interface NavSection {
  id: string
  label: string
  items: NavItem[]
}

interface NavArea {
  id: 'admin' | 'account'
  label: string
  sections: NavSection[]
}

// @project-doc docs/architecture/frontend_ui_conventions.md#global_search
// useNavigationItems evaluates switches against the appropriate settings source.
// Callers with administrator privileges load the private settings snapshot.
export function useNavigationItems() {
  const { t } = useI18n()
  const app = useAppStore()
  const auth = useAuthStore()
  const admin = useAdminSettingsStore()
  const plugins = usePluginsStore()

  // Custom links precede plugin menus. Tied plugin priorities follow plugin ID
  // and declaration order, without reordering either store's source arrays.
  function extensions(audience: 'admin' | 'user'): NavSection {
    const custom =
      audience === 'admin'
        ? admin.customMenuItems
        : (app.cachedPublicSettings?.custom_menu_items ?? [])
    const links = custom
      .filter((item) => item.visibility === audience)
      .sort((a, b) => a.sort_order - b.sort_order)
      .map((item) => ({
        path: `/custom/${item.id}`,
        label: item.label,
        icon: null,
        iconSvg: item.icon_svg,
      }))
    const menus = plugins.plugins
      .flatMap((plugin) =>
        plugin.menus.map((menu, index) => ({ pluginId: plugin.id, menu, index })),
      )
      .filter(
        ({ menu }) =>
          menu.audience === audience || (audience === 'user' && menu.audience === 'public'),
      )
      .sort(
        (a, b) =>
          a.menu.order - b.menu.order ||
          a.pluginId.localeCompare(b.pluginId, 'en') ||
          a.index - b.index,
      )
      .map(({ menu }) => ({
        path: menu.route,
        label: menu.label,
        icon: null,
        iconSvg: menu.icon_svg,
      }))
    return { id: 'extensions', label: t('common.more'), items: [...links, ...menus] }
  }

  const personalEnabled = computed(() => auth.isAdmin || !app.backendModeEnabled)
  const enabled = (flag: boolean | null | undefined, defaultWhenUnloaded: boolean) =>
    resolveFeatureEnabled(flag, { loaded: app.publicSettingsLoaded, defaultWhenUnloaded })

  // The studio has its own entry above the sections, but remains a personal
  // destination in the search catalog and follows the same access rules.
  const creative = computed(() => {
    if (!personalEnabled.value || !enabled(app.cachedPublicSettings?.creative_enabled, true))
      return null
    return { path: '/creative', label: t('nav.creative'), icon: 'creative' as const }
  })

  const areas = computed(() => {
    const result: NavArea[] = []
    const settings = app.cachedPublicSettings
    const teams = enabled(settings?.team_enabled, true)
    const affiliates = enabled(settings?.affiliate_enabled, false)

    // Filter individual destinations first so no empty sections or areas remain.
    function addArea(id: NavArea['id'], label: string, sections: NavSection[]) {
      const visible = sections
        .map((section) => ({
          ...section,
          items: section.items.filter(
            (item) =>
              item.visible !== false &&
              (id !== 'admin' || auth.isAdmin || canVisitAdmin(auth.user, item.path)),
          ),
        }))
        .filter((section) => section.items.length > 0)
      if (visible.length) result.push({ id, label, sections: visible })
    }

    if (auth.isAdmin || hasAdminAccess(auth.user)) {
      // Delegated staff cannot read private settings. Their route permissions
      // still apply independently to every page, including plans and orders.
      const payments = auth.isAdmin
        ? admin.paymentEnabled
        : enabled(settings?.payment_enabled, true)
      const sections: NavSection[] = [
        {
          id: 'overview',
          label: t('nav.sections.overview'),
          items: [
            { path: '/admin/dashboard', label: t('nav.dashboard'), icon: 'dashboard' },
            {
              path: '/admin/ops',
              label: t('nav.ops'),
              icon: 'monitor',
              visible: !auth.isAdmin || admin.opsMonitoringEnabled,
            },
            { path: '/admin/usage', label: t('nav.usage'), icon: 'chart' },
            { path: '/admin/requests', label: t('requests.title'), icon: 'search' },
          ],
        },
        {
          id: 'gateway',
          label: t('nav.sections.gateway'),
          items: [
            { path: '/admin/groups', label: t('nav.groups'), icon: 'folder' },
            { path: '/admin/providers', label: t('nav.providers'), icon: 'globe' },
            { path: '/admin/proxies', label: t('nav.proxies'), icon: 'server' },
            { path: '/admin/pricing', label: t('nav.pricing'), icon: 'pricing' },
            { path: '/admin/model-attributes', label: t('nav.modelAttributes'), icon: 'sliders' },
          ],
        },
        {
          id: 'access',
          label: t('nav.sections.access'),
          items: [
            { path: '/admin/users', label: t('nav.users'), icon: 'user' },
            { path: '/admin/teams', label: t('nav.teams'), icon: 'users', visible: teams },
            { path: '/admin/roles', label: t('nav.roles'), icon: 'shieldCheck' },
            {
              path: '/admin/risk-control',
              label: t('nav.riskControl'),
              icon: 'shield',
              visible: enabled(settings?.risk_control_enabled, false),
            },
          ],
        },
        {
          id: 'payments',
          label: t('nav.sections.payments'),
          items: [
            { path: '/admin/subscriptions', label: t('nav.userSubscriptions'), icon: 'creditCard' },
            {
              path: '/admin/orders/plans',
              label: t('nav.paymentPlans'),
              icon: 'layers',
              visible: payments,
            },
            {
              path: '/admin/orders/dashboard',
              label: t('nav.paymentDashboard'),
              icon: 'chartBar',
              visible: payments,
            },
            {
              path: '/admin/orders',
              label: t('nav.orderManagement'),
              icon: 'order',
              visible: payments,
            },
          ],
        },
        {
          id: 'marketing',
          label: t('nav.sections.marketing'),
          items: [
            { path: '/admin/announcements', label: t('nav.announcements'), icon: 'bell' },
            { path: '/admin/redeem', label: t('nav.redeemCodes'), icon: 'ticket' },
            { path: '/admin/promo-codes', label: t('nav.promoCodes'), icon: 'gift' },
          ],
        },
        {
          id: 'affiliates',
          label: t('nav.affiliateManagement'),
          items: affiliates
            ? [
                {
                  path: '/admin/affiliates/invites',
                  label: t('nav.affiliateInviteRecords'),
                  icon: 'userPlus',
                },
                {
                  path: '/admin/affiliates/rebates',
                  label: t('nav.affiliateRebateRecords'),
                  icon: 'affiliate',
                },
                {
                  path: '/admin/affiliates/transfers',
                  label: t('nav.affiliateTransferRecords'),
                  icon: 'recharge',
                },
              ]
            : [],
        },
        {
          id: 'system',
          label: t('nav.sections.system'),
          items: [
            { path: '/admin/audit-logs', label: t('nav.auditLogs'), icon: 'history' },
            { path: '/admin/mcp', label: t('nav.mcp'), icon: 'key' },
            { path: '/admin/plugins', label: t('nav.plugins'), icon: 'puzzle' },
            { path: '/admin/settings', label: t('nav.settings'), icon: 'cog' },
          ],
        },
      ]
      if (auth.isAdmin) sections.push(extensions('admin'))
      addArea('admin', t('nav.admin'), sections)
    }

    if (personalEnabled.value) {
      const payments = enabled(settings?.payment_enabled, false)
      addArea('account', t('nav.myAccount'), [
        {
          id: 'workspace',
          label: t('nav.sections.workspace'),
          items: [
            { path: '/dashboard', label: t('nav.dashboard'), icon: 'dashboard' },
            { path: '/keys', label: t('nav.apiKeys'), icon: 'key' },
            { path: '/usage', label: t('nav.usage'), icon: 'chart' },
            { path: '/models', label: t('nav.modelMarketplace'), icon: 'modelMarketplace' },
            {
              path: '/usage-ranking',
              label: t('nav.usageRanking'),
              icon: 'ranking',
              visible: enabled(settings?.usage_ranking_enabled, true),
            },
          ],
        },
        {
          id: 'billing',
          label: t('nav.sections.billing'),
          items: [
            {
              path: '/purchase',
              label: t('nav.buySubscription'),
              icon: 'recharge',
              visible: payments,
            },
            { path: '/subscriptions', label: t('nav.mySubscriptions'), icon: 'creditCard' },
            { path: '/orders', label: t('nav.myOrders'), icon: 'orderList', visible: payments },
            { path: '/redeem', label: t('nav.redeem'), icon: 'gift' },
          ],
        },
        {
          id: 'personal',
          label: t('nav.sections.personal'),
          items: [
            { path: '/team', label: t('nav.team'), icon: 'users', visible: teams },
            {
              path: '/affiliate',
              label: t('nav.affiliate'),
              icon: 'affiliate',
              visible: affiliates,
            },
            { path: '/profile', label: t('nav.profile'), icon: 'user' },
          ],
        },
        extensions('user'),
      ])
    }
    return result
  })

  return { areas, creative }
}
