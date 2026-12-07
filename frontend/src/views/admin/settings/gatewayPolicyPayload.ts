import type { UpdateSettingsRequest } from '@/api/admin/settings.types'
import { sanitizeProviderSchedulingThresholdsMap } from './settingsFormHelpers'
import type { SettingsForm } from './settingsState'

/**
 * gatewayPolicyPayload.ts serializes platform scheduling thresholds for the
 * administrator bulk settings update. Threshold values pass through the shared
 * form sanitizer so each supported platform retains its normalized percentage
 * ceiling in the outgoing request.
 */

/**
 * buildGatewayPolicyPayload returns sanitized scheduling thresholds for the
 * bulk settings request. Call it after domain validation so shared draft values
 * already reflect accepted control input.
 */
export function buildGatewayPolicyPayload(
  form: Pick<SettingsForm, 'provider_scheduling_thresholds'>,
): Pick<UpdateSettingsRequest, 'provider_scheduling_thresholds'> {
  return {
    provider_scheduling_thresholds: sanitizeProviderSchedulingThresholdsMap(
      form.provider_scheduling_thresholds,
    ),
  }
}
