import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { MAX_USER_API_KEY_LIMIT } from '@/constants/user'
import { normalizeDefaultSubscriptionSettings } from './settingsFormHelpers'
import type { useUsersSettings } from './useUsersSettings'
import type { SettingsForm } from './settingsState'
import type { UpdateSettingsRequest, DefaultSubscriptionSetting } from '@/api/admin/settings.types'

/**
 * usersSettingsPayload.ts validates the default API key limit, normalizes
 * global and per-source subscription grants, and builds global user-default
 * fields for the administrator bulk update. Each validation step runs at its
 * assigned phase in the save sequence so earlier failures prevent later draft
 * edits, and an accepted API key limit writes its numeric value back to the
 * shared draft.
 *
 * Global subscription normalization returns a separate array reused by the
 * serializer alongside balance, concurrency, email requirements, and account
 * limits. Authentication-source subscriptions are normalized into their shared
 * drafts in display order until duplicate detection passes or stops at the
 * first failing source, while flat per-source fields are appended after domain
 * serializers run.
 */

/**
 * createUsersSettingsValidation binds user-default checks to one shared draft and
 * its source-grant controller. Create it during component setup, then invoke the
 * returned operations in the bulk-save sequence so errors and normalization occur at
 * their assigned phases.
 */
export function createUsersSettingsValidation(
  form: Pick<SettingsForm, 'default_user_api_key_limit' | 'default_subscriptions'>,
  actions: Pick<
    ReturnType<typeof useUsersSettings>,
    'authSourceDefaults' | 'authSourceDefaultsMeta' | 'findDuplicateDefaultSubscription'
  >,
) {
  /**
   * t and appStore report field errors, while the source drafts, display order, and
   * duplicate finder come from the existing users controller.
   */
  const { t } = useI18n()
  const appStore = useAppStore()
  const { authSourceDefaults, authSourceDefaultsMeta, findDuplicateDefaultSubscription } = actions

  /**
   * validateApiKeyLimit accepts a nonblank safe integer between zero and
   * MAX_USER_API_KEY_LIMIT, inclusive. It writes the numeric value into the draft
   * after success; invalid input reports an error and leaves the field unchanged.
   */
  function validateApiKeyLimit(): boolean {
    const rawDefaultUserAPIKeyLimit = String(form.default_user_api_key_limit).trim()

    const normalizedDefaultUserAPIKeyLimit = Number(rawDefaultUserAPIKeyLimit)

    if (
      rawDefaultUserAPIKeyLimit === '' ||
      !Number.isSafeInteger(normalizedDefaultUserAPIKeyLimit) ||
      normalizedDefaultUserAPIKeyLimit < 0 ||
      normalizedDefaultUserAPIKeyLimit > MAX_USER_API_KEY_LIMIT
    ) {
      appStore.showError(t('admin.settings.defaults.defaultUserApiKeyLimitInvalid'))
      return false
    }

    form.default_user_api_key_limit = normalizedDefaultUserAPIKeyLimit
    return true
  }

  /**
   * normalizeSubscriptions returns normalized global subscriptions or null after
   * reporting the first duplicate plan. The global list is normalized into a
   * separate array, while each authentication-source list is replaced in its shared
   * draft before that source is checked.
   *
   * Sources follow authSourceDefaultsMeta order, including sources whose signup
   * grant is disabled. If a later list contains duplicates, earlier source
   * normalizations and the failing source replacement remain visible. Callers stop
   * payload construction on null and use the returned global array when every list
   * passes.
   */
  function normalizeSubscriptions(): DefaultSubscriptionSetting[] | null {
    // Normalize compatibility identifiers before duplicate detection so entries that
    // resolve to the same current plan cannot both pass validation.
    const normalizedDefaultSubscriptions = normalizeDefaultSubscriptionSettings(
      form.default_subscriptions,
    )

    const duplicateDefaultSubscription = findDuplicateDefaultSubscription(
      normalizedDefaultSubscriptions,
    )

    if (duplicateDefaultSubscription) {
      appStore.showError(
        t('admin.settings.defaults.defaultSubscriptionsDuplicate', {
          planId: duplicateDefaultSubscription.plan_id,
        }),
      )
      return null
    }

    // Replace source drafts as validation advances; a later duplicate returns null
    // without undoing already normalized source lists or the failing replacement.
    for (const authSource of authSourceDefaultsMeta.value) {
      authSourceDefaults[authSource.source].subscriptions = normalizeDefaultSubscriptionSettings(
        authSourceDefaults[authSource.source].subscriptions,
      )
      const duplicate = findDuplicateDefaultSubscription(
        authSourceDefaults[authSource.source].subscriptions,
      )
      if (duplicate) {
        appStore.showError(
          `${authSource.title}: ${t('admin.settings.defaults.defaultSubscriptionsDuplicate', {
            planId: duplicate.plan_id,
          })}`,
        )
        return null
      }
    }
    return normalizedDefaultSubscriptions
  }
  /**
   * The returned checks let bulk-save orchestration preserve first-error ordering
   * while controlling when numeric and subscription draft normalization happens.
   */
  return { validateApiKeyLimit, normalizeSubscriptions }
}

/**
 * buildUsersSettingsPayload returns global defaults with the caller-normalized
 * subscription array. The array is reused by reference, and per-authentication-
 * source grants are appended separately by the page payload builder after all domain
 * serializers finish.
 */
export function buildUsersSettingsPayload(
  form: Pick<
    SettingsForm,
    | 'default_balance'
    | 'default_concurrency'
    | 'force_email_on_third_party_signup'
    | 'default_user_rpm_limit'
    | 'default_user_api_key_limit'
  >,
  normalizedDefaultSubscriptions: DefaultSubscriptionSetting[],
): Pick<
  UpdateSettingsRequest,
  | 'default_balance'
  | 'default_concurrency'
  | 'default_subscriptions'
  | 'force_email_on_third_party_signup'
  | 'default_user_rpm_limit'
  | 'default_user_api_key_limit'
> {
  return {
    default_balance: form.default_balance,

    default_concurrency: form.default_concurrency,

    default_subscriptions: normalizedDefaultSubscriptions,

    force_email_on_third_party_signup: form.force_email_on_third_party_signup,

    default_user_rpm_limit: form.default_user_rpm_limit,

    default_user_api_key_limit: form.default_user_api_key_limit,
  }
}
