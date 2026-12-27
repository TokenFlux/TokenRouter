import 'vue-router'

// meta.d.ts declares route metadata consumed by navigation guards and shared layouts.
// Authentication defaults to required when its flag is omitted, while feature and
// administrator flags opt into additional checks; title and layout fields control the
// surrounding page presentation.

declare module 'vue-router' {
  // RouteMeta extends Vue Router records with application access, title, and layout
  // rules.
  interface RouteMeta {
    openDocument?: () => void // Startup handoff to an authorized independent application.
    pluginEntry?: {
      id: string
      pageId: string
      audience: 'public' | 'user' | 'admin'
      path: string
    }
    // requiresAuth defaults to protected access when omitted; only an explicit false
    // value permits the public-route branch.
    requiresAuth?: boolean // Authentication requirement, defaulting to true.

    // requiresAdmin adds an administrator-role check when true, redirecting
    // authenticated non-administrators to the user dashboard before feature checks.
    requiresAdmin?: boolean // Administrator role requirement flag.

    title?: string // Literal page title text.

    // breadcrumbs supplies optional navigation labels and destinations to breadcrumb
    // consumers; each omitted destination leaves its item as a display label.
    breadcrumbs?: Array<{
      label: string // Visible breadcrumb label text.
      to?: string // Optional breadcrumb navigation destination.
    }>

    icon?: string // Sidebar navigation icon name.

    hideInMenu?: boolean // Navigation menu visibility flag.

    // requiresPayment waits for public settings when needed and redirects only after
    // payment availability has loaded as false.
    requiresPayment?: boolean // Internal payment availability check.

    // requiresRiskControl rejects a loaded false risk-control flag; administrator
    // redirects target settings while ordinary users return to their dashboard.
    requiresRiskControl?: boolean // Risk-control availability check flag.

    // requiresTeam checks the public team flag after settings loading; an unknown value
    // leaves the protected route accessible.
    requiresTeam?: boolean // Team feature availability check.

    // requiresUsageRanking rejects a loaded false ranking flag, while an unavailable
    // settings request leaves its availability unknown.
    requiresUsageRanking?: boolean // Usage-ranking availability check flag.

    // requiresCreative rejects a loaded false creative-workspace flag and leaves unknown
    // availability accessible after authentication checks.
    requiresCreative?: boolean // Creative workspace availability check.

    // requiresAffiliate waits for public settings when needed and requires an
    // explicitly true affiliate flag once loaded (fail-close when unavailable).
    requiresAffiliate?: boolean // Positive affiliate availability requirement.

    // allowedInBackendMode controls whether backend mode admits a public route without
    // an administrator session: true allows exact or /-bounded subpaths, 'exact' allows
    // only the exact path (used for OAuth callbacks), and 'pending' requires an active
    // pending external authentication session.
    allowedInBackendMode?: boolean | 'exact' | 'pending'

    titleKey?: string // Translated page title key.

    descriptionKey?: string // Translated page description key.

    // hidePageHeading suppresses the shared AppLayout heading when a page renders its
    // own heading area instead.
    hidePageHeading?: boolean // Shared page-heading suppression flag.

    // hideSidebar allows full-width workspace pages to use the available content area by
    // suppressing the shared sidebar.
    hideSidebar?: boolean // Full-width workspace sidebar suppression.
  }
}
