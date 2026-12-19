import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { ref } from 'vue'
import DingTalkCallbackView from '../DingTalkCallbackView.vue'
import LinuxDoCallbackView from '../LinuxDoCallbackView.vue'

// ProviderOAuthCallbackView.spec.ts covers the drift fixes unified across
// providers: DingTalk email_completion persisting pending auth session metadata,
// DingTalk bind=1 continuation and localized fragment errors, DingTalk invitation
// completion via api/auth.ts with skipAuthRefresh, and reactive bindSuccessMessage
// for LinuxDo after a locale change.

const replace = vi.fn()
const showSuccess = vi.fn()
const showError = vi.fn()
const setToken = vi.fn()
const setPendingAuthSession = vi.fn()
const clearPendingAuthSession = vi.fn()
const exchangePendingOAuthCompletion = vi.fn()
const apiClientPost = vi.fn()
const routeQuery = ref<Record<string, string>>({})
const localeRef = ref<'en' | 'zh-Hans'>('en')

vi.mock('vue-router', () => ({
  useRoute: () => ({ query: routeQuery.value }),
  useRouter: () => ({ replace }),
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => {
        if (key === 'profile.authBindings.bindSuccess') {
          return localeRef.value === 'zh-Hans' ? '绑定成功' : 'Bound successfully'
        }
        if (key === 'auth.dingtalk.error.access_denied') {
          return 'DingTalk access denied'
        }
        return key
      },
      te: (key: string) => key === 'auth.dingtalk.error.access_denied',
    }),
  }
})

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    token: null,
    isAuthenticated: false,
    setToken,
    setPendingAuthSession,
    clearPendingAuthSession,
  }),
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showSuccess,
    showError,
    cachedPublicSettings: null,
    publicSettingsLoaded: false,
    fetchPublicSettings: vi.fn(),
  }),
}))

vi.mock('@/api/client', () => ({
  apiClient: { post: (...args: unknown[]) => apiClientPost(...args) },
}))

vi.mock('@/api/url', () => ({
  buildApiUrl: (path: string) => `/api/v1${path}`,
}))

vi.mock('@/api/auth', async () => {
  const actual = await vi.importActual<typeof import('@/api/auth')>('@/api/auth')
  return {
    ...actual,
    exchangePendingOAuthCompletion: (...args: unknown[]) => exchangePendingOAuthCompletion(...args),
  }
})

const mountStubs = {
  AuthLayout: { template: '<div><slot /></div>' },
  MotionTransition: { template: '<div><slot /></div>' },
  PendingOAuthCreateAccountForm: true,
}

describe('ProviderOAuthCallbackView drift fixes', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    routeQuery.value = {}
    localeRef.value = 'en'
    window.location.hash = ''
    localStorage.clear()
  })

  // Persists the pending auth session before redirecting DingTalk email_completion
  // so refreshing /auth/dingtalk/email-completion keeps continuation metadata.
  it('persists pending auth session on DingTalk email_completion redirect', async () => {
    exchangePendingOAuthCompletion.mockResolvedValue({
      step: 'email_completion',
      redirect: '/profile',
    })

    mount(DingTalkCallbackView, { global: { stubs: mountStubs } })
    await flushPromises()

    expect(setPendingAuthSession).toHaveBeenCalledWith({
      token: '',
      token_field: 'pending_oauth_token',
      provider: 'dingtalk',
      redirect: '/profile',
    })
    expect(replace).toHaveBeenCalledWith('/auth/dingtalk/email-completion?redirect=%2Fprofile')
  })

  // Honors DingTalk bind=1 query marker instead of looping back to email completion.
  it('opens bind-login mode for DingTalk email_completion when bind=1 is set', async () => {
    routeQuery.value = { bind: '1', email: 'user@example.com' }
    exchangePendingOAuthCompletion.mockResolvedValue({
      requires_email_completion: true,
      redirect: '/dashboard',
    })

    const wrapper = mount(DingTalkCallbackView, { global: { stubs: mountStubs } })
    await flushPromises()

    expect(replace).not.toHaveBeenCalled()
    expect(setPendingAuthSession).toHaveBeenCalledTimes(1)
    expect(
      (wrapper.get('[data-testid="dingtalk-bind-login-email"]').element as HTMLInputElement).value,
    ).toBe('user@example.com')
  })

  // Translates recognized DingTalk fragment error codes through te()/t().
  it('uses translated DingTalk fragment error messages when present', async () => {
    window.location.hash = '#error=access_denied&error_description=raw'

    mount(DingTalkCallbackView, { global: { stubs: mountStubs } })
    await flushPromises()

    expect(showError).toHaveBeenCalledWith('DingTalk access denied')
  })

  // Routes DingTalk invitation completion through api/auth.ts with skipAuthRefresh: true.
  it('submits DingTalk invitation completion with skipAuthRefresh: true', async () => {
    exchangePendingOAuthCompletion.mockResolvedValue({
      error: 'invitation_required',
      redirect: '/dashboard',
    })
    apiClientPost.mockResolvedValue({
      data: { access_token: 'dt-token', refresh_token: 'dt-refresh', expires_in: 3600 },
    })

    const wrapper = mount(DingTalkCallbackView, { global: { stubs: mountStubs } })
    await flushPromises()

    await wrapper.get('input.input').setValue('INVITE-1')
    await wrapper.get('button.btn-primary').trigger('click')
    await flushPromises()

    expect(apiClientPost).toHaveBeenCalledWith(
      '/auth/oauth/dingtalk/complete-registration',
      { invitation_code: 'INVITE-1', adopt_display_name: false, adopt_avatar: false },
      { skipAuthRefresh: true },
    )
  })

  // Keeps LinuxDo bindSuccessMessage reactive so changing locale before completing
  // bind displays the updated translation rather than the mount-time snapshot.
  it('uses reactive bindSuccessMessage when locale changes before LinuxDo bind completes', async () => {
    let resolveExchange!: (value: unknown) => void
    exchangePendingOAuthCompletion.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveExchange = resolve
        }),
    )

    mount(LinuxDoCallbackView, { global: { stubs: mountStubs } })
    localeRef.value = 'zh-Hans'
    resolveExchange({ redirect: '/profile' })
    await flushPromises()

    expect(showSuccess).toHaveBeenCalledWith('绑定成功')
    expect(replace).toHaveBeenCalledWith('/profile')
  })
})
