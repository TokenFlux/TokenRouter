import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import type { useFeaturesSettings } from './useFeaturesSettings'
import type { SettingsForm } from './settingsState'
import type { UpdateSettingsRequest, CreativeModelSetting } from '@/api/admin/settings.types'

/**
 * featuresSettingsPayload.ts validates creative worker capacity and model
 * selections and builds feature flags, affiliate bounds, creative settings,
 * bStats reporting controls, and session-block expiry for bulk saving.
 * Worker validation publishes an accepted whole count to the draft while model
 * normalization returns a separate list so null results stop construction at
 * their respective validation phases.
 *
 * After validation succeeds, the serializer combines those accepted creative
 * values with bounded affiliate percentages, whole freeze and duration caps,
 * nonnegative per-invitee caps, and session-block expiry floored to at least
 * one second without mutating the remaining draft fields.
 */

/**
 * createFeaturesSettingsValidation binds worker-count checks and creative selection errors
 * to the settings page. Create it during setup and use its returned count and model list
 * in the feature serializer only after both validation steps succeed.
 */
export function createFeaturesSettingsValidation(
  form: Pick<SettingsForm, 'creative_worker_count'>,
  actions: Pick<ReturnType<typeof useFeaturesSettings>, 'normalizeCreativeModelSettingsForSave'>,
) {
  // Validation feedback uses the page locale and toast store, while controller
  // actions operate on the same draft captured by this factory.
  const { t } = useI18n()
  const appStore = useAppStore()
  const { normalizeCreativeModelSettingsForSave } = actions

  /**
   * normalizeWorkerCount floors the worker input and validates a positive safe
   * integer. Accepted input replaces the draft count and is returned for request
   * serialization; invalid input reports the worker-count error and returns null.
   */
  function normalizeWorkerCount(): number | null {
    // Worker capacity is stored as a positive whole count; floor the control
    // value before validating and reflecting that count back into the editable draft.
    const normalizedCreativeWorkerCount = Math.floor(Number(form.creative_worker_count))

    if (
      !Number.isSafeInteger(normalizedCreativeWorkerCount) ||
      normalizedCreativeWorkerCount <= 0
    ) {
      appStore.showError(t('admin.settings.features.creative.workerCountInvalid'))
      return null
    }

    form.creative_worker_count = normalizedCreativeWorkerCount
    return normalizedCreativeWorkerCount
  }

  /**
   * normalizeModelSettings asks the feature controller to normalize selected models
   * and operations. It returns that normalized list for request serialization, or
   * reports the model-settings validation error and returns null when selection is
   * invalid; the editable model rows remain available for correction.
   */
  function normalizeModelSettings(): CreativeModelSetting[] | null {
    const normalizedCreativeModelSettings = normalizeCreativeModelSettingsForSave()

    if (!normalizedCreativeModelSettings) {
      appStore.showError(t('admin.settings.features.creative.modelSettings.validationError'))
      return null
    }
    return normalizedCreativeModelSettings
  }
  return { normalizeWorkerCount, normalizeModelSettings }
}

/**
 * buildFeaturesSettingsPayload returns feature request fields with bounded affiliate
 * values and normalized session expiry. Supply the creative rows and worker count accepted
 * by earlier validation; normalization here affects returned values and leaves the draft
 * fields unchanged.
 */
export function buildFeaturesSettingsPayload(
  form: Pick<
    SettingsForm,
    | 'affiliate_enabled'
    | 'affiliate_rebate_rate'
    | 'affiliate_rebate_freeze_hours'
    | 'affiliate_rebate_duration_days'
    | 'affiliate_rebate_per_invitee_cap'
    | 'affiliate_admin_recharge_enabled'
    | 'bstats_enabled'
    | 'bstats_log_errors'
    | 'bstats_log_sent_data'
    | 'bstats_log_response_status_text'
    | 'team_enabled'
    | 'creative_enabled'
    | 'risk_control_enabled'
    | 'cyber_session_block_enabled'
    | 'cyber_session_block_ttl_seconds'
  >,
  normalizedCreativeModelSettings: CreativeModelSetting[],
  normalizedCreativeWorkerCount: number,
): Pick<
  UpdateSettingsRequest,
  | 'affiliate_enabled'
  | 'affiliate_rebate_rate'
  | 'affiliate_rebate_freeze_hours'
  | 'affiliate_rebate_duration_days'
  | 'affiliate_rebate_per_invitee_cap'
  | 'affiliate_admin_recharge_enabled'
  | 'bstats_enabled'
  | 'bstats_log_errors'
  | 'bstats_log_sent_data'
  | 'bstats_log_response_status_text'
  | 'team_enabled'
  | 'creative_enabled'
  | 'creative_model_settings'
  | 'creative_worker_count'
  | 'risk_control_enabled'
  | 'cyber_session_block_enabled'
  | 'cyber_session_block_ttl_seconds'
> {
  return {
    affiliate_enabled: form.affiliate_enabled,

    // Affiliate percentages are bounded to the control range, with invalid
    // numeric input interpreted as zero for this request rather than persisted raw.
    affiliate_rebate_rate: Math.min(100, Math.max(0, Number(form.affiliate_rebate_rate) || 0)),

    // Freeze hours and rebate days use whole bounded durations; flooring and
    // clamping here matches the ranges offered by the feature panel controls.
    affiliate_rebate_freeze_hours: Math.max(
      0,
      Math.min(720, Math.floor(Number(form.affiliate_rebate_freeze_hours) || 0)),
    ),

    affiliate_rebate_duration_days: Math.max(
      0,
      Math.min(3650, Math.floor(Number(form.affiliate_rebate_duration_days) || 0)),
    ),

    // Rebate caps accept fractional amounts but cannot be negative.
    affiliate_rebate_per_invitee_cap: Math.max(
      0,
      Number(form.affiliate_rebate_per_invitee_cap) || 0,
    ),

    affiliate_admin_recharge_enabled: form.affiliate_admin_recharge_enabled,

    // Feature visibility and reporting controls share the same bulk request,
    // allowing the coordinator to persist their edited values in one save attempt.
    team_enabled: form.team_enabled,
    bstats_enabled: form.bstats_enabled,
    bstats_log_errors: form.bstats_log_errors,
    bstats_log_sent_data: form.bstats_log_sent_data,
    bstats_log_response_status_text: form.bstats_log_response_status_text,

    creative_enabled: form.creative_enabled,

    creative_model_settings: normalizedCreativeModelSettings,

    creative_worker_count: normalizedCreativeWorkerCount,

    risk_control_enabled: form.risk_control_enabled,

    cyber_session_block_enabled: form.cyber_session_block_enabled,

    // Missing, nonnumeric, or zero expiry selects one hour. Finite negative
    // values clamp to one second, matching the minimum offered by the expiry input.
    cyber_session_block_ttl_seconds: Math.max(
      1,
      Math.floor(Number(form.cyber_session_block_ttl_seconds) || 3600),
    ),
  }
}
