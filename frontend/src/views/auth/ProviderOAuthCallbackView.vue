<template>
  <AuthLayout>
    <div class="space-y-6">
      <div class="text-center">
        <h2 class="text-2xl font-bold text-gray-900 dark:text-white">
          {{ callbackTitle }}
        </h2>
        <p class="mt-2 text-sm text-gray-500 dark:text-dark-400">
          {{ isProcessing ? callbackProcessing : t(`${i18nPrefix}.callbackHint`) }}
        </p>
      </div>

      <MotionTransition name="fade-slow">
        <div
          v-if="
            needsInvitation ||
            needsChooser ||
            needsAdoptionConfirmation ||
            needsCreateAccount ||
            needsBindLogin ||
            needsTotpChallenge
          "
          class="space-y-4"
        >
          <div
            v-if="adoptionRequired && (suggestedDisplayName || suggestedAvatarUrl)"
            class="rounded-surface border border-gray-200 bg-surface-subtle p-4 dark:border-dark-600"
          >
            <div class="space-y-3">
              <div class="space-y-1">
                <p class="text-sm font-medium text-gray-900 dark:text-white">
                  {{ t('auth.oauthFlow.profileDetailsTitle', { providerName }) }}
                </p>
                <p class="text-xs text-gray-500 dark:text-dark-400">
                  {{ t('auth.oauthFlow.profileDetailsDescription', { providerName }) }}
                </p>
              </div>

              <label
                v-if="suggestedDisplayName"
                class="flex items-start gap-3 rounded-surface border border-gray-200 bg-surface p-3 text-sm dark:border-dark-600"
              >
                <input v-model="adoptDisplayName" type="checkbox" class="mt-1 h-4 w-4" />
                <span class="space-y-1">
                  <span class="block font-medium text-gray-900 dark:text-white">
                    {{ t('auth.oauthFlow.useDisplayName') }}
                  </span>
                  <span class="block text-gray-500 dark:text-dark-400">
                    {{ suggestedDisplayName }}
                  </span>
                </span>
              </label>

              <label
                v-if="suggestedAvatarUrl"
                class="flex items-start gap-3 rounded-surface border border-gray-200 bg-surface p-3 text-sm dark:border-dark-600"
              >
                <input v-model="adoptAvatar" type="checkbox" class="mt-1 h-4 w-4" />
                <img
                  :src="suggestedAvatarUrl"
                  :alt="t('auth.oauthFlow.avatarAlt', { providerName })"
                  class="h-10 w-10 rounded-full border border-gray-200 object-cover dark:border-dark-600"
                />
                <span class="space-y-1">
                  <span class="block font-medium text-gray-900 dark:text-white">
                    {{ t('auth.oauthFlow.useAvatar') }}
                  </span>
                  <span class="block break-all text-gray-500 dark:text-dark-400">
                    {{ suggestedAvatarUrl }}
                  </span>
                </span>
              </label>
            </div>
          </div>

          <template v-if="needsInvitation">
            <p class="text-sm text-gray-700 dark:text-gray-300">
              {{ invitationRequiredText }}
            </p>
            <div>
              <input
                v-model="invitationCode"
                type="text"
                class="input w-full"
                :placeholder="t('auth.invitationCodePlaceholder')"
                :disabled="isSubmitting"
                @keyup.enter="handleSubmitInvitation"
              />
            </div>
            <button
              class="btn btn-primary w-full"
              :disabled="isSubmitting || !invitationCode.trim()"
              @click="handleSubmitInvitation"
            >
              {{
                isSubmitting
                  ? t(`${i18nPrefix}.completing`)
                  : t(`${i18nPrefix}.completeRegistration`)
              }}
            </button>

            <div
              v-if="isWechat"
              class="rounded-surface border border-gray-200 bg-surface-subtle p-4 dark:border-dark-600"
            >
              <div class="space-y-3">
                <div class="space-y-1">
                  <p class="text-sm font-medium text-gray-900 dark:text-white">
                    {{ t('auth.alreadyHaveAccount') }}
                  </p>
                  <p class="text-xs text-gray-500 dark:text-dark-400">
                    {{
                      hasCurrentAuthToken
                        ? t('auth.oauthFlow.bindCurrentAccountDescription', { providerName })
                        : t('auth.oauthFlow.signInThenBindDescription', { providerName })
                    }}
                  </p>
                </div>

                <input
                  v-if="!hasCurrentAuthToken"
                  v-model="existingAccountEmail"
                  data-testid="existing-account-email"
                  type="email"
                  class="input w-full"
                  :placeholder="t('auth.emailPlaceholder')"
                  :disabled="isSubmitting"
                />

                <button
                  data-testid="existing-account-submit"
                  type="button"
                  class="btn btn-secondary w-full"
                  :disabled="isSubmitting"
                  @click="handleExistingAccountBinding"
                >
                  {{
                    hasCurrentAuthToken ? t('auth.oauthFlow.bindCurrentAccount') : t('auth.signIn')
                  }}
                </button>
              </div>
            </div>
          </template>

          <template v-else-if="needsChooser">
            <div
              class="rounded-surface border border-gray-200 bg-surface-subtle p-4 dark:border-dark-600"
            >
              <div class="space-y-4">
                <div class="space-y-1">
                  <p class="text-sm font-medium text-gray-900 dark:text-white">
                    {{ t('auth.oauthFlow.chooseHowToContinue') }}
                  </p>
                  <p class="text-xs text-gray-500 dark:text-dark-400">
                    {{
                      !isWechat && pendingAccountEmail
                        ? t('auth.oauthFlow.suggestedEmail', { email: pendingAccountEmail })
                        : t('auth.oauthFlow.chooseAccountActionHint')
                    }}
                  </p>
                </div>

                <template v-if="isWechat">
                  <button
                    data-testid="wechat-choice-bind-existing"
                    type="button"
                    class="btn btn-primary w-full"
                    :disabled="isSubmitting"
                    @click="switchToBindLoginMode()"
                  >
                    {{ t('auth.oauthFlow.bindExistingAccount') }}
                  </button>

                  <button
                    data-testid="wechat-choice-create-account"
                    type="button"
                    class="btn btn-secondary w-full"
                    :disabled="isSubmitting"
                    @click="switchToCreateAccountMode()"
                  >
                    {{ t('auth.oauthFlow.createNewAccount') }}
                  </button>
                </template>
                <div v-else class="grid gap-3 sm:grid-cols-2">
                  <button
                    class="btn btn-secondary w-full"
                    :disabled="isSubmitting"
                    @click="switchToBindLoginMode()"
                  >
                    {{ t('auth.oauthFlow.bindExistingAccount') }}
                  </button>
                  <button
                    class="btn btn-primary w-full"
                    :disabled="isSubmitting"
                    @click="switchToCreateAccountMode"
                  >
                    {{ t('auth.oauthFlow.createNewAccount') }}
                  </button>
                </div>
              </div>
            </div>
          </template>

          <template v-else-if="needsAdoptionConfirmation">
            <p class="text-sm text-gray-700 dark:text-gray-300">
              {{ t('auth.oauthFlow.reviewProfileBeforeContinue', { providerName }) }}
            </p>
            <button
              class="btn btn-primary w-full"
              :disabled="isSubmitting"
              @click="handleContinueLogin"
            >
              {{ isSubmitting ? t('common.processing') : t('auth.continue') }}
            </button>
          </template>

          <template v-else-if="needsCreateAccount">
            <p class="text-sm text-gray-700 dark:text-gray-300">
              {{ t('auth.oauthFlow.createAccountHint') }}
            </p>
            <PendingOAuthCreateAccountForm
              :test-id-prefix="provider"
              :initial-email="pendingAccountEmail"
              :is-submitting="isSubmitting"
              :error-message="accountActionError"
              @submit="handleCreateAccount"
              @switch-to-bind="switchToBindLoginMode"
            />
          </template>

          <template v-else-if="needsBindLogin">
            <p class="text-sm text-gray-700 dark:text-gray-300">
              {{
                isWechat
                  ? t('auth.oauthFlow.bindSignInToExistingAccount', { providerName })
                  : t('auth.oauthFlow.bindLoginHint', { providerName })
              }}
            </p>
            <div
              v-if="isWechat && hasCurrentAuthToken"
              class="rounded-surface border border-gray-200 bg-surface-subtle p-4 dark:border-dark-600"
            >
              <div class="space-y-3">
                <div class="space-y-1">
                  <p class="text-sm font-medium text-gray-900 dark:text-white">
                    {{ t('auth.oauthFlow.bindCurrentAccountTitle') }}
                  </p>
                  <p class="text-xs text-gray-500 dark:text-dark-400">
                    {{ t('auth.oauthFlow.bindCurrentAccountDescription', { providerName }) }}
                  </p>
                </div>

                <button
                  data-testid="existing-account-submit"
                  type="button"
                  class="btn btn-primary w-full"
                  :disabled="isSubmitting"
                  @click="handleBindCurrentAccount"
                >
                  {{
                    isSubmitting ? t('common.processing') : t('auth.oauthFlow.bindCurrentAccount')
                  }}
                </button>
              </div>
            </div>
            <div v-else class="space-y-3">
              <input
                v-model="bindLoginEmail"
                :data-testid="`${provider}-bind-login-email`"
                type="email"
                class="input w-full"
                :placeholder="t('auth.emailPlaceholder')"
                :disabled="isSubmitting"
                @keyup.enter="handleBindLogin"
              />
              <input
                v-model="bindLoginPassword"
                :data-testid="`${provider}-bind-login-password`"
                type="password"
                class="input w-full"
                :placeholder="t('auth.passwordPlaceholder')"
                :disabled="isSubmitting"
                @keyup.enter="handleBindLogin"
              />
              <button
                :data-testid="`${provider}-bind-login-submit`"
                class="btn btn-primary w-full"
                :disabled="isSubmitting || !bindLoginEmail.trim() || !bindLoginPassword"
                @click="handleBindLogin"
              >
                {{ isSubmitting ? t('common.processing') : t('auth.oauthFlow.logInAndBind') }}
              </button>
              <button
                v-if="!isWechat && canReturnToCreateAccount"
                class="btn btn-secondary w-full"
                :disabled="isSubmitting"
                @click="switchToCreateAccountMode"
              >
                {{ t('auth.oauthFlow.useDifferentEmail') }}
              </button>
            </div>
            <button
              v-if="isWechat && showBackToChooser"
              class="btn btn-secondary w-full"
              :disabled="isSubmitting"
              @click="switchToCreateAccountMode()"
            >
              {{ t('auth.oauthFlow.createNewAccount') }}
            </button>
          </template>

          <template v-else-if="needsTotpChallenge">
            <p class="text-sm text-gray-700 dark:text-gray-300">
              {{
                t('auth.oauthFlow.totpHint', {
                  providerName,
                  account: totpUserEmailMasked || t('auth.oauthFlow.yourAccount'),
                })
              }}
            </p>
            <div class="space-y-3">
              <input
                v-model="totpCode"
                :data-testid="`${provider}-bind-login-totp`"
                type="text"
                inputmode="numeric"
                maxlength="6"
                autocomplete="one-time-code"
                class="input w-full"
                placeholder="123456"
                :disabled="isSubmitting"
                @keyup.enter="handleSubmitTotpChallenge"
              />
              <button
                :data-testid="`${provider}-bind-login-totp-submit`"
                class="btn btn-primary w-full"
                :disabled="isSubmitting || totpCode.trim().length !== 6"
                @click="handleSubmitTotpChallenge"
              >
                {{ isSubmitting ? t('common.processing') : t('auth.oauthFlow.verifyAndContinue') }}
              </button>
            </div>
          </template>
        </div>
      </MotionTransition>
    </div>
  </AuthLayout>
</template>

<script setup lang="ts">
import MotionTransition from '@/components/common/MotionTransition.vue'
import { useLocaleRefresh } from '@/composables/useLocaleRefresh'
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { AuthLayout } from '@/components/layout'
import PendingOAuthCreateAccountForm, {
  type PendingOAuthCreateAccountPayload,
} from '@/components/auth/PendingOAuthCreateAccountForm.vue'
import { buildApiUrl } from '@/api/url'
import { useAuthStore } from '@/stores/auth'
import { useAppStore } from '@/stores/app'
import {
  completeDingTalkOAuthRegistration,
  completeLinuxDoOAuthRegistration,
  completeOIDCOAuthRegistration,
  completeProviderOAuthRegistration,
  completeWeChatOAuthRegistration,
  exchangePendingOAuthCompletion,
  getOAuthCompletionKind,
  getPublicSettings,
  hasExplicitWeChatOAuthCapabilities,
  isOAuthLoginCompletion,
  login2FA,
  persistOAuthTokenContext,
  prepareOAuthBindAccessTokenCookie,
  resolveWeChatOAuthStartStrict,
  serializeOAuthAdoptionDecision,
  submitPendingOAuthBindLogin,
  submitPendingOAuthCreateAccount,
  type OAuthAdoptionDecision,
  type PendingOAuthActionResponse,
  type PendingOAuthExchangeResponse,
  type PendingOAuthProvider,
} from '@/api/auth'
import { extractApiErrorMessage } from '@/utils/apiError'
import {
  clearAllAffiliateCodes,
  loadOAuthAffiliateCode,
  oauthAffiliatePayload,
} from '@/utils/oauthAffiliate'
import { sanitizeRedirectPath } from '@/utils/redirect'
import { parseOAuthFragmentParams, readOAuthFragmentTokenResponse } from './oauthFragment'

// ProviderOAuthCallbackView.vue unifies pending OAuth callback completion for
// LinuxDo, DingTalk, OIDC, and WeChat. All pending HTTP mutations route through
// api/auth.ts (preserving skipAuthRefresh: true), while provider-specific hooks
// handle DingTalk email completion, dynamic OIDC display names, and WeChat
// existing-account binding recovery.

const props = defineProps<{
  provider: PendingOAuthProvider // OAuth provider handled by this callback instance.
}>()

const route = useRoute()
const router = useRouter()
const { t, te } = useI18n()

const authStore = useAuthStore()
const appStore = useAppStore()

const isWechat = computed(() => props.provider === 'wechat')
const isOidc = computed(() => props.provider === 'oidc')
const isDingTalk = computed(() => props.provider === 'dingtalk')
const i18nPrefix = computed(() => (isWechat.value ? 'auth.oidc' : `auth.${props.provider}`))
const usesProviderNameParam = computed(() => isOidc.value || isWechat.value)

const isProcessing = ref(true)
const errorMessage = ref('')
const needsInvitation = ref(false)
const invitationCode = ref('')
const isSubmitting = ref(false)
const invitationError = ref('')
const redirectTo = ref('/dashboard')
const oidcProviderName = ref('OIDC')
const adoptionRequired = ref(false)
const suggestedDisplayName = ref('')
const suggestedAvatarUrl = ref('')
const adoptDisplayName = ref(true)
const adoptAvatar = ref(true)
const needsAdoptionConfirmation = ref(false)
const pendingAccountAction = ref<
  'none' | 'choose_account_action' | 'create_account' | 'bind_login'
>('none')
const pendingAccountEmail = ref('')
const bindLoginEmail = ref('')
const bindLoginPassword = ref('')
const existingAccountEmail = ref('')
const legacyPendingOAuthToken = ref('')
const accountActionError = ref('')
const canReturnToCreateAccount = ref(false)
const needsTotpChallenge = ref(false)
const totpTempToken = ref('')
const totpCode = ref('')
const totpError = ref('')
const totpUserEmailMasked = ref('')

// Keep the binding-success toast reactive to locale changes across all providers.
const bindSuccessMessage = computed(() => t('profile.authBindings.bindSuccess'))

const providerName = computed(() => {
  switch (props.provider) {
    case 'linuxdo':
      return 'LinuxDo'
    case 'dingtalk':
      return t('profile.authBindings.providers.dingtalk')
    case 'oidc':
      return oidcProviderName.value
    case 'wechat':
    default:
      return t('auth.wechatProviderName')
  }
})

const callbackTitle = computed(() =>
  usesProviderNameParam.value
    ? t(`${i18nPrefix.value}.callbackTitle`, { providerName: providerName.value })
    : t(`${i18nPrefix.value}.callbackTitle`),
)
const callbackProcessing = computed(() =>
  usesProviderNameParam.value
    ? t(`${i18nPrefix.value}.callbackProcessing`, { providerName: providerName.value })
    : t(`${i18nPrefix.value}.callbackProcessing`),
)
const invitationRequiredText = computed(() =>
  usesProviderNameParam.value
    ? t(`${i18nPrefix.value}.invitationRequired`, { providerName: providerName.value })
    : t(`${i18nPrefix.value}.invitationRequired`),
)

const needsCreateAccount = computed(() => pendingAccountAction.value === 'create_account')
const needsChooser = computed(() => pendingAccountAction.value === 'choose_account_action')
const needsBindLogin = computed(() => pendingAccountAction.value === 'bind_login')
const showBackToChooser = computed(
  () =>
    pendingAccountAction.value === 'create_account' || pendingAccountAction.value === 'bind_login',
)

// Track the active session reactively via authStore instead of localStorage so
// login, logout, and cross-tab updates immediately update WeChat binding actions.
const hasCurrentAuthToken = computed(() => Boolean(authStore.isAuthenticated || authStore.token))

for (const errorRef of [invitationError, accountActionError, totpError, errorMessage]) {
  watch(errorRef, (value) => {
    if (value) {
      appStore.showError(value)
    }
  })
}

async function loadOidcProviderName() {
  try {
    const settings = await getPublicSettings()
    const name = settings.oidc_oauth_provider_name?.trim()
    if (name) {
      oidcProviderName.value = name
    }
  } catch {
    // Keep the current OIDC label when fetching public settings fails.
  }
}

if (props.provider === 'oidc') {
  useLocaleRefresh(loadOidcProviderName)
}

function persistPendingAuthSession(redirect?: string) {
  authStore.setPendingAuthSession({
    token: '',
    token_field: 'pending_oauth_token',
    provider: props.provider,
    redirect: sanitizeRedirectPath(redirect || redirectTo.value),
  })
}

function clearPendingAuthSession() {
  authStore.clearPendingAuthSession()
}

function currentAdoptionDecision(): OAuthAdoptionDecision {
  return {
    adoptDisplayName: adoptDisplayName.value,
    adoptAvatar: adoptAvatar.value,
  }
}

function applyAdoptionSuggestionState(completion: {
  adoption_required?: boolean
  suggested_display_name?: string
  suggested_avatar_url?: string
}) {
  adoptionRequired.value = completion.adoption_required === true
  suggestedDisplayName.value = completion.suggested_display_name || ''
  suggestedAvatarUrl.value = completion.suggested_avatar_url || ''

  if (!suggestedDisplayName.value) {
    adoptDisplayName.value = false
  }
  if (!suggestedAvatarUrl.value) {
    adoptAvatar.value = false
  }
}

function hasSuggestedProfile(completion: {
  suggested_display_name?: string
  suggested_avatar_url?: string
}): boolean {
  return Boolean(completion.suggested_display_name || completion.suggested_avatar_url)
}

function normalizedPendingState(value: string | null | undefined): string {
  return value?.trim().toLowerCase() || ''
}

function resolveResumeEmail(): string {
  return typeof route.query.email === 'string' ? route.query.email.trim() : ''
}

function extractPendingAccountEmail(completion: PendingOAuthActionResponse): string {
  if (isWechat.value) {
    return (
      completion.pending_email ||
      completion.existing_account_email ||
      completion.resolved_email ||
      completion.email ||
      resolveResumeEmail() ||
      ''
    ).trim()
  }
  if (isOidc.value) {
    return (
      completion.pending_email ||
      completion.existing_account_email ||
      completion.compat_email ||
      completion.resolved_email ||
      completion.email ||
      completion.suggested_email ||
      ''
    ).trim()
  }
  return (
    completion.pending_email ||
    completion.existing_account_email ||
    completion.email ||
    completion.resolved_email ||
    completion.suggested_email ||
    ''
  ).trim()
}

function resolvePendingAccountAction(
  completion: PendingOAuthActionResponse,
): 'none' | 'choose_account_action' | 'create_account' | 'bind_login' {
  const raw = normalizedPendingState(
    completion.step ||
      completion.status ||
      completion.state ||
      completion.error ||
      completion.intent,
  )
  if (
    raw === 'choice' ||
    raw === 'choose_account_action_required' ||
    raw === 'choose_account_action' ||
    raw === 'choose_account' ||
    raw === 'choose'
  ) {
    return 'choose_account_action'
  }
  if (raw === 'email_required' || raw === 'create_account_required' || raw === 'create_account') {
    return 'create_account'
  }
  if (
    raw === 'bind_login_required' ||
    raw === 'bind_login' ||
    raw === 'existing_account' ||
    raw === 'existing_account_required' ||
    raw === 'existing_account_binding_required' ||
    raw === 'adopt_existing_user_by_email'
  ) {
    return 'bind_login'
  }
  return 'none'
}

function applyPendingAccountAction(completion: PendingOAuthActionResponse) {
  const action = resolvePendingAccountAction(completion)
  pendingAccountAction.value = action
  accountActionError.value = ''
  needsTotpChallenge.value = false
  totpTempToken.value = ''
  totpCode.value = ''
  totpError.value = ''
  totpUserEmailMasked.value = ''

  const email = extractPendingAccountEmail(completion)
  if (action === 'choose_account_action') {
    pendingAccountEmail.value = email
    if (!isWechat.value) {
      bindLoginEmail.value = email
    }
    bindLoginPassword.value = ''
    canReturnToCreateAccount.value = false
    return
  }

  if (action === 'create_account') {
    pendingAccountEmail.value = email
    canReturnToCreateAccount.value = true
    return
  }

  if (action === 'bind_login') {
    if (isWechat.value) {
      pendingAccountEmail.value = email
    }
    bindLoginEmail.value = email
    bindLoginPassword.value = ''
    canReturnToCreateAccount.value = false
    return
  }

  if (isWechat.value) {
    pendingAccountEmail.value = email
  }
  canReturnToCreateAccount.value = false
}

function applyTotpChallenge(completion: PendingOAuthActionResponse): boolean {
  if (completion.requires_2fa !== true || !completion.temp_token) {
    return false
  }

  pendingAccountAction.value = 'none'
  needsInvitation.value = false
  needsAdoptionConfirmation.value = false
  needsTotpChallenge.value = true
  totpTempToken.value = completion.temp_token
  totpCode.value = ''
  totpError.value = ''
  totpUserEmailMasked.value = completion.user_email_masked || ''
  isProcessing.value = false
  return true
}

function switchToBindLoginMode(nextEmail?: string) {
  pendingAccountAction.value = 'bind_login'
  bindLoginEmail.value =
    bindLoginEmail.value.trim() || nextEmail?.trim() || pendingAccountEmail.value.trim()
  bindLoginPassword.value = ''
  accountActionError.value = ''
  canReturnToCreateAccount.value = true
}

function switchToCreateAccountMode() {
  pendingAccountAction.value = 'create_account'
  pendingAccountEmail.value = pendingAccountEmail.value.trim() || bindLoginEmail.value.trim()
  accountActionError.value = ''
}

function isCreateAccountRecoveryError(error: unknown): boolean {
  const data = (
    error as {
      response?: {
        data?: {
          reason?: string
          error?: string
          code?: string
          step?: string
          intent?: string
        }
      }
    } | null
  )?.response?.data
  const states = [data?.reason, data?.error, data?.code, data?.step, data?.intent]
    .map((value) => value?.trim().toLowerCase())
    .filter((value): value is string => Boolean(value))

  return (
    states.includes('email_exists') ||
    states.includes('bind_login_required') ||
    states.includes('bind_login') ||
    states.includes('adopt_existing_user_by_email') ||
    states.includes('existing_account_required') ||
    states.includes('existing_account_binding_required')
  )
}

// WeChat mode resolution and existing-account binding helpers.
async function ensureWeChatPublicSettingsLoaded(): Promise<void> {
  if (hasExplicitWeChatOAuthCapabilities(appStore.cachedPublicSettings)) {
    return
  }
  if (appStore.publicSettingsLoaded) {
    return
  }
  await appStore.fetchPublicSettings()
}

function resolveConfiguredWeChatOAuthMode(): 'open' | 'mp' | null {
  if (!hasExplicitWeChatOAuthCapabilities(appStore.cachedPublicSettings)) {
    return null
  }
  return resolveWeChatOAuthStartStrict(appStore.cachedPublicSettings).mode
}

function resolveWeChatOAuthUnavailableMessage(): string {
  const resolved = resolveWeChatOAuthStartStrict(appStore.cachedPublicSettings)
  switch (resolved.unavailableReason) {
    case 'capability_unknown':
      return t('auth.oauthFlow.wechatAvailabilityUnknown')
    case 'external_browser_required':
      return t('auth.oauthFlow.wechatSystemBrowserOnly')
    case 'wechat_browser_required':
      return t('auth.oauthFlow.wechatBrowserOnly')
    case 'native_app_required':
      return 'This WeChat sign-in flow is only available from the native mobile app.'
    case 'not_configured':
      return t('auth.oauthFlow.wechatNotConfigured')
    default:
      return t('auth.loginFailed')
  }
}

function resolveRuntimeWeChatOAuthMode(): 'open' | 'mp' {
  if (typeof navigator === 'undefined') {
    return 'open'
  }
  return /MicroMessenger/i.test(navigator.userAgent) ? 'mp' : 'open'
}

function resolveRequestedWeChatOAuthMode(): 'open' | 'mp' | null {
  const configuredMode = resolveConfiguredWeChatOAuthMode()
  if (configuredMode) {
    return configuredMode
  }
  const queryMode = route.query.mode
  if (queryMode === 'open' || queryMode === 'mp') {
    return queryMode
  }
  return resolveRuntimeWeChatOAuthMode()
}

function resolveWeChatRedirectTarget(): string {
  return sanitizeRedirectPath(
    (route.query.redirect as string | undefined) || redirectTo.value || '/dashboard',
  )
}

function resolveWeChatStartURL(
  intent: 'bind_current_user' | 'adopt_existing_user_by_email',
): string | null {
  const mode = resolveRequestedWeChatOAuthMode()
  if (!mode) {
    return null
  }
  const params = new URLSearchParams({
    mode,
    redirect: resolveWeChatRedirectTarget(),
    intent,
  })
  const startPath =
    intent === 'bind_current_user' ? '/auth/oauth/wechat/bind/start' : '/auth/oauth/wechat/start'
  return `${buildApiUrl(startPath)}?${params.toString()}`
}

function buildExistingAccountResumePath(): string | null {
  const mode = resolveRequestedWeChatOAuthMode()
  if (!mode) {
    return null
  }
  const params = new URLSearchParams({
    wechat_bind_existing: '1',
    redirect: resolveWeChatRedirectTarget(),
    mode,
  })
  const email = existingAccountEmail.value.trim()
  if (email) {
    params.set('email', email)
  }
  return `/auth/wechat/callback?${params.toString()}`
}

async function handleBindCurrentAccount() {
  const unavailableMessage =
    resolveConfiguredWeChatOAuthMode() === null ? resolveWeChatOAuthUnavailableMessage() : ''
  const startURL = resolveWeChatStartURL('bind_current_user')
  if (!startURL) {
    errorMessage.value = unavailableMessage || resolveWeChatOAuthUnavailableMessage()
    return
  }

  try {
    await prepareOAuthBindAccessTokenCookie()
    window.location.href = startURL
  } catch (e: unknown) {
    errorMessage.value = extractApiErrorMessage(e, t('auth.loginFailed'))
  }
}

async function redirectToWeChatLoginResume() {
  const resumePath = buildExistingAccountResumePath()
  if (!resumePath) {
    errorMessage.value = resolveWeChatOAuthUnavailableMessage()
    return false
  }
  const params = new URLSearchParams({ redirect: resumePath })
  const email = existingAccountEmail.value.trim()
  if (email) {
    params.set('email', email)
  }
  await router.replace(`/login?${params.toString()}`)
  return true
}

async function handleExistingAccountBinding() {
  if (hasCurrentAuthToken.value) {
    await handleBindCurrentAccount()
    return
  }
  await redirectToWeChatLoginResume()
}

// handleDingTalkEmailCompletion redirects DingTalk callbacks requiring email
// collection while persisting pending session metadata for page reloads.
async function handleDingTalkEmailCompletion(
  completion: PendingOAuthActionResponse,
  redirect: string,
  allowBindQuery: boolean,
): Promise<boolean> {
  if (
    !isDingTalk.value ||
    (completion.step !== 'email_completion' && completion.requires_email_completion !== true)
  ) {
    return false
  }

  if (allowBindQuery && (route.query.bind as string | undefined) === '1') {
    pendingAccountAction.value = 'bind_login'
    bindLoginEmail.value = ((route.query.email as string | undefined) || '').trim()
    bindLoginPassword.value = ''
    canReturnToCreateAccount.value = true
    isProcessing.value = false
    persistPendingAuthSession(redirect)
    return true
  }

  persistPendingAuthSession(redirect)
  await router.replace('/auth/dingtalk/email-completion?redirect=' + encodeURIComponent(redirect))
  return true
}

async function finalizeCompletion(completion: PendingOAuthExchangeResponse, redirect: string) {
  if (getOAuthCompletionKind(completion) === 'bind') {
    const bindRedirect = sanitizeRedirectPath(completion.redirect || '/profile')
    clearPendingAuthSession()
    clearAllAffiliateCodes()
    appStore.showSuccess(bindSuccessMessage.value)
    await router.replace(bindRedirect)
    return
  }

  if (!isOAuthLoginCompletion(completion)) {
    throw new Error(t(`${i18nPrefix.value}.callbackMissingToken`))
  }

  persistOAuthTokenContext(completion)
  await authStore.setToken(completion.access_token)
  clearAllAffiliateCodes()
  appStore.showSuccess(t('auth.loginSuccess'))
  await router.replace(redirect)
}

async function finalizePendingAccountResponse(completion: PendingOAuthActionResponse) {
  applyAdoptionSuggestionState(completion)
  const redirect = sanitizeRedirectPath(completion.redirect || redirectTo.value)

  if (await handleDingTalkEmailCompletion(completion, redirect, false)) {
    return
  }

  if (completion.error === 'invitation_required') {
    pendingAccountAction.value = 'none'
    needsInvitation.value = true
    needsAdoptionConfirmation.value = false
    isProcessing.value = false
    persistPendingAuthSession(redirect)
    return
  }

  if (applyTotpChallenge(completion)) {
    persistPendingAuthSession(redirect)
    return
  }

  applyPendingAccountAction(completion)
  if (pendingAccountAction.value !== 'none') {
    needsInvitation.value = false
    needsAdoptionConfirmation.value = false
    isProcessing.value = false
    persistPendingAuthSession(redirect)
    return
  }

  if (completion.auth_result === 'pending_session') {
    needsInvitation.value = false
    needsAdoptionConfirmation.value = false
    isProcessing.value = false
    persistPendingAuthSession(redirect)
    return
  }

  await finalizeCompletion(completion, redirect)
}

function submitCookieBackedInvitation(
  code: string,
  decision: OAuthAdoptionDecision,
  affiliateCode?: string,
) {
  switch (props.provider) {
    case 'linuxdo':
      return completeLinuxDoOAuthRegistration(code, decision, affiliateCode)
    case 'oidc':
      return completeOIDCOAuthRegistration(code, decision, affiliateCode)
    case 'wechat':
      return completeWeChatOAuthRegistration(code, decision, affiliateCode)
    case 'dingtalk':
      return completeDingTalkOAuthRegistration(code, decision, affiliateCode)
  }
}

async function handleSubmitInvitation() {
  invitationError.value = ''
  const code = invitationCode.value.trim()
  if (!code) return

  isSubmitting.value = true
  try {
    const affCode = loadOAuthAffiliateCode()
    const decision = currentAdoptionDecision()
    const completion: PendingOAuthActionResponse = legacyPendingOAuthToken.value
      ? await completeProviderOAuthRegistration(props.provider, {
          pending_oauth_token: legacyPendingOAuthToken.value,
          invitation_code: code,
          ...oauthAffiliatePayload(affCode),
          ...serializeOAuthAdoptionDecision(decision),
        })
      : await submitCookieBackedInvitation(code, decision, affCode || undefined)
    await finalizePendingAccountResponse(completion)
  } catch (e: unknown) {
    invitationError.value = extractApiErrorMessage(
      e,
      t(`${i18nPrefix.value}.completeRegistrationFailed`),
    )
  } finally {
    isSubmitting.value = false
  }
}

async function handleContinueLogin() {
  isSubmitting.value = true
  try {
    const completion = (await exchangePendingOAuthCompletion(
      currentAdoptionDecision(),
    )) as PendingOAuthActionResponse
    await finalizePendingAccountResponse(completion)
  } catch (e: unknown) {
    errorMessage.value = extractApiErrorMessage(e, t('auth.loginFailed'))
    needsAdoptionConfirmation.value = false
  } finally {
    isSubmitting.value = false
  }
}

async function handleCreateAccount(payload: PendingOAuthCreateAccountPayload) {
  accountActionError.value = ''
  if (!payload.email || !payload.password) return

  isSubmitting.value = true
  try {
    const data = await submitPendingOAuthCreateAccount({
      email: payload.email,
      password: payload.password,
      verify_code: payload.verifyCode || undefined,
      ...(payload.turnstileToken ? { turnstile_token: payload.turnstileToken } : {}),
      ...(payload.tencentCaptchaTicket
        ? {
            tencent_captcha_ticket: payload.tencentCaptchaTicket,
            tencent_captcha_randstr: payload.tencentCaptchaRandstr,
          }
        : {}),
      invitation_code: payload.invitationCode || undefined,
      ...oauthAffiliatePayload(loadOAuthAffiliateCode()),
      ...serializeOAuthAdoptionDecision(currentAdoptionDecision()),
    })
    await finalizePendingAccountResponse(data)
  } catch (e: unknown) {
    if (isCreateAccountRecoveryError(e)) {
      switchToBindLoginMode(payload.email.trim())
      return
    }
    accountActionError.value = extractApiErrorMessage(e, t('auth.loginFailed'))
  } finally {
    isSubmitting.value = false
  }
}

async function handleBindLogin() {
  accountActionError.value = ''
  const email = bindLoginEmail.value.trim()
  const password = bindLoginPassword.value
  if (!email || !password) return

  isSubmitting.value = true
  try {
    const data = await submitPendingOAuthBindLogin({
      email,
      password,
      ...serializeOAuthAdoptionDecision(currentAdoptionDecision()),
    })
    await finalizePendingAccountResponse(data)
  } catch (e: unknown) {
    accountActionError.value = extractApiErrorMessage(e, t('auth.loginFailed'))
  } finally {
    isSubmitting.value = false
  }
}

async function handleSubmitTotpChallenge() {
  totpError.value = ''
  const code = totpCode.value.trim()
  if (!totpTempToken.value || code.length !== 6) return

  isSubmitting.value = true
  try {
    const completion = await login2FA({
      temp_token: totpTempToken.value,
      totp_code: code,
    })
    persistOAuthTokenContext(completion)
    await authStore.setToken(completion.access_token)
    clearAllAffiliateCodes()
    appStore.showSuccess(t('auth.loginSuccess'))
    await router.replace(redirectTo.value)
  } catch (e: unknown) {
    totpError.value = extractApiErrorMessage(e, t('auth.loginFailed'))
  } finally {
    isSubmitting.value = false
  }
}

onMounted(async () => {
  if (isOidc.value) {
    void loadOidcProviderName()
  }

  if (isWechat.value) {
    try {
      await ensureWeChatPublicSettingsLoaded()
    } catch {
      // Allow query or runtime mode recovery when capability loading fails.
    }

    if (typeof route.query.email === 'string') {
      const email = route.query.email.trim()
      existingAccountEmail.value = email
      bindLoginEmail.value = email
      pendingAccountEmail.value = email
    }

    if (route.query.wechat_bind_existing === '1') {
      if (hasCurrentAuthToken.value) {
        await handleBindCurrentAccount()
        return
      }
      const redirected = await redirectToWeChatLoginResume()
      if (!redirected) {
        isProcessing.value = false
      }
      return
    }
  }

  const params = parseOAuthFragmentParams()
  const legacyLogin = readOAuthFragmentTokenResponse(params)
  const legacyPendingToken = params.get('pending_oauth_token')?.trim() || ''
  const error = params.get('error')
  const errorDesc = params.get('error_description') || params.get('error_message') || ''
  const redirect = sanitizeRedirectPath(
    params.get('redirect') || (route.query.redirect as string | undefined) || '/dashboard',
  )

  try {
    if (legacyLogin) {
      persistOAuthTokenContext(legacyLogin)
      await authStore.setToken(legacyLogin.access_token)
      clearAllAffiliateCodes()
      appStore.showSuccess(t('auth.loginSuccess'))
      await router.replace(redirect)
      return
    }

    if (error === 'invitation_required' && legacyPendingToken) {
      legacyPendingOAuthToken.value = legacyPendingToken
      redirectTo.value = redirect
      needsInvitation.value = true
      isProcessing.value = false
      return
    }

    if (error) {
      const i18nKey = `auth.${props.provider}.error.${error}`
      errorMessage.value =
        isDingTalk.value && typeof te === 'function' && te(i18nKey)
          ? t(i18nKey)
          : errorDesc || error
      isProcessing.value = false
      return
    }

    const completion = (await exchangePendingOAuthCompletion()) as PendingOAuthActionResponse
    const completionRedirect = sanitizeRedirectPath(
      completion.redirect || (route.query.redirect as string | undefined) || '/dashboard',
    )
    applyAdoptionSuggestionState(completion)
    redirectTo.value = completionRedirect

    if (await handleDingTalkEmailCompletion(completion, completionRedirect, true)) {
      return
    }

    if (completion.error === 'invitation_required') {
      needsInvitation.value = true
      isProcessing.value = false
      persistPendingAuthSession(completionRedirect)
      return
    }

    if (applyTotpChallenge(completion)) {
      persistPendingAuthSession(completionRedirect)
      return
    }

    applyPendingAccountAction(completion)
    if (pendingAccountAction.value !== 'none') {
      isProcessing.value = false
      persistPendingAuthSession(completionRedirect)
      return
    }

    if (adoptionRequired.value && hasSuggestedProfile(completion)) {
      needsAdoptionConfirmation.value = true
      isProcessing.value = false
      persistPendingAuthSession(completionRedirect)
      return
    }

    await finalizeCompletion(completion, completionRedirect)
  } catch (e: unknown) {
    clearPendingAuthSession()
    errorMessage.value = extractApiErrorMessage(e, t('auth.loginFailed'))
    isProcessing.value = false
  }
})
</script>

<style scoped></style>
