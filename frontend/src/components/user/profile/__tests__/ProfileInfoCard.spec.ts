import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import ProfileInfoCard from '@/components/user/profile/ProfileInfoCard.vue'
import type { User } from '@/api/identity.types'

// ProfileInfoCard.spec.ts checks profile overview rendering with controlled account records
// and provider provenance. The suite covers configured balance units, compatible email-
// binding records, external source labels, and the account sections exposed by the two-
// column profile shell.

vi.mock('vue-router', () => ({
  useRoute: () => ({
    fullPath: '/profile',
  }),
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    user: null,
  }),
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showSuccess: vi.fn(),
  }),
}))

vi.mock('@/composables/useBalanceDisplay', () => ({
  useBalanceDisplay: () => ({
    formatBalanceAmount: (value: number | null | undefined) => `🍥${Number(value ?? 0).toFixed(2)}`,
  }),
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, string>) => {
        if (key === 'profile.accountBalance') return 'Account Balance'
        if (key === 'profile.concurrencyLimit') return 'Concurrency Limit'
        if (key === 'profile.memberSince') return 'Member Since'
        if (key === 'profile.administrator') return 'Administrator'
        if (key === 'profile.user') return 'User'
        if (key === 'profile.authBindings.providers.email') return 'Email'
        if (key === 'profile.authBindings.providers.linuxdo') return 'LinuxDo'
        if (key === 'profile.authBindings.providers.wechat') return 'WeChat'
        if (key === 'profile.authBindings.providers.oidc') return params?.providerName || 'OIDC'
        if (key === 'profile.authBindings.source.avatar') {
          return `Avatar synced from ${params?.providerName || 'provider'}`
        }
        if (key === 'profile.authBindings.source.username') {
          return `Username synced from ${params?.providerName || 'provider'}`
        }
        return key
      },
    }),
  }
})

// createUser supplies a complete ordinary account fixture with optional scenario overrides.
// Callers replace binding, source, or balance fields while retaining profile fields required
// by the mounted component.
function createUser(overrides: Partial<User> = {}): User {
  return {
    id: 5,
    username: 'alice',
    email: 'alice@example.com',
    avatar_url: null,
    role: 'user',
    balance: 10,
    concurrency: 2,
    status: 'active',
    allowed_groups: null,
    balance_notify_enabled: true,
    balance_notify_threshold: null,
    balance_notify_extra_emails: [],
    created_at: '2026-04-20T00:00:00Z',
    updated_at: '2026-04-20T00:00:00Z',
    ...overrides,
  }
}

describe('ProfileInfoCard', () => {
  // An ordinary account record supplies username, email, and role to the overview. The test
  // protects their display and the presence of basic-profile and binding sections.
  it('shows one outlined role badge alongside the profile name', async () => {
    const wrapper = mount(ProfileInfoCard, {
      props: {
        user: createUser(),
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    expect(wrapper.text()).toContain('alice@example.com')
    expect(wrapper.text()).toContain('alice')
    const hero = wrapper.get('[data-testid="profile-overview-hero"]')
    expect(hero.findAll('.badge')).toHaveLength(1)
    expect(hero.get('.badge-gray').text()).toBe('User')
    expect(hero.get('.badge-gray').classes()).toContain('ring-black/10')
    await wrapper.setProps({ user: createUser({ role: 'admin' }) })
    expect(hero.findAll('.badge')).toHaveLength(1)
    expect(hero.get('.badge-purple').text()).toBe('Administrator')
    expect(hero.get('.badge-purple').classes()).toEqual(
      expect.arrayContaining([
        'ring-1',
        'ring-inset',
        'ring-purple-200',
        'dark:ring-purple-400/30',
      ]),
    )
    expect(wrapper.get('[data-testid="profile-basics-panel"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="profile-auth-bindings-panel"]').exists()).toBe(true)
    wrapper.unmount()
  })

  // The configured balance formatter uses a non-dollar symbol for a numeric account balance.
  // The test protects that configured output in the overview metric.
  it('uses the configured balance symbol in the account overview', () => {
    const wrapper = mount(ProfileInfoCard, {
      props: {
        user: createUser({ balance: 5229.18 }),
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    const balanceMetric = wrapper.get('[data-testid="profile-overview-metric-balance"]')
    expect(balanceMetric.text()).toContain('🍥5229.18')
    expect(balanceMetric.text()).not.toContain('$5229.18')
  })

  // Avatar and username provenance both identify Linux DO in profile source records. The
  // test protects distinct source hints for both displayed profile fields.
  it('renders third-party source hints from profile sources', () => {
    const wrapper = mount(ProfileInfoCard, {
      props: {
        user: createUser({
          avatar_url: 'https://cdn.example.com/linuxdo.png',
          profile_sources: {
            avatar: { provider: 'linuxdo', source: 'linuxdo' },
            username: { provider: 'linuxdo', source: 'linuxdo' },
          },
        }),
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    expect(wrapper.text()).toContain('Avatar synced from LinuxDo')
    expect(wrapper.text()).toContain('Username synced from LinuxDo')
  })

  // Username provenance identifies OIDC and the deployment supplies a custom provider name.
  // The test protects use of that configured label in the source hint.
  it('uses the configured OIDC provider name in source hints', () => {
    const wrapper = mount(ProfileInfoCard, {
      props: {
        user: createUser({
          profile_sources: {
            username: { provider: 'oidc', source: 'oidc' },
          },
        }),
        oidcProviderName: 'ExampleID',
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    expect(wrapper.text()).toContain('Username synced from ExampleID')
  })

  // An OAuth-only account supplies a synthetic email and an explicit false email-binding
  // flag. The test protects suppression of that placeholder contact address in the overview.
  it('does not display synthetic oauth-only emails as a real bound email', () => {
    const wrapper = mount(ProfileInfoCard, {
      props: {
        user: createUser({
          email: 'legacy-user@oidc-connect.invalid',
          email_bound: false,
          auth_bindings: {
            email: { bound: false },
          },
        }),
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    expect(wrapper.text()).not.toContain('legacy-user@oidc-connect.invalid')
  })

  // A synthetic email is marked unbound only through the legacy nested identity record. The
  // test protects the same placeholder suppression when the direct flag is absent.
  it('does not display synthetic oauth-only emails when only legacy identity bindings mark email as unbound', () => {
    const wrapper = mount(ProfileInfoCard, {
      props: {
        user: createUser({
          email: 'legacy-user@wechat-connect.invalid',
          identity_bindings: {
            email: { bound: false },
          },
        }),
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    expect(wrapper.text()).not.toContain('legacy-user@wechat-connect.invalid')
  })

  // The overview receives a complete ordinary account profile. The test protects the hero
  // metrics and both content columns while excluding the obsolete summary-grid structure.
  it('renders the approved overview hero and two-column content shell', () => {
    const wrapper = mount(ProfileInfoCard, {
      props: {
        user: createUser(),
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    expect(wrapper.get('[data-testid="profile-overview-hero"]').text()).toContain(
      'alice@example.com',
    )
    expect(wrapper.get('[data-testid="profile-overview-metric-balance"]').text()).toContain(
      'Account Balance',
    )
    expect(wrapper.get('[data-testid="profile-overview-metric-concurrency"]').text()).toContain(
      'Concurrency Limit',
    )
    expect(wrapper.get('[data-testid="profile-overview-metric-member-since"]').text()).toContain(
      'Member Since',
    )
    expect(wrapper.find('[data-testid="profile-info-summary-grid"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="profile-main-column"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="profile-side-column"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="profile-basics-panel"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="profile-auth-bindings-panel"]').exists()).toBe(true)
  })
})
