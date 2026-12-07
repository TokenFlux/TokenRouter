<template>
  <SettingsCard
    v-show="activeGatewaySection === 'general'"
    v-content-reveal="activeGatewaySection === 'general'"
    data-testid="gateway-card-overload-cooldown"
    :title="t('admin.settings.overloadCooldown.title')"
    :description="t('admin.settings.overloadCooldown.description')"
  >
    <ContentSkeleton v-if="overloadCooldownLoading" variant="form" :rows="3" />
    <SettingsSection v-else>
      <SettingToggleRow
        id="overload-cooldown-enabled"
        v-model="overloadCooldownForm.enabled"
        :label="t('admin.settings.overloadCooldown.enabled')"
        :hint="t('admin.settings.overloadCooldown.enabledHint')"
      />
      <Collapse :open="overloadCooldownForm.enabled" unmount-on-hide>
        <SettingsSubpanel>
          <SettingRow
            id="overload-cooldown-minutes"
            field
            label-for="overload-cooldown-minutes"
            :label="t('admin.settings.overloadCooldown.cooldownMinutes')"
            :hint="t('admin.settings.overloadCooldown.cooldownMinutesHint')"
          >
            <input
              id="overload-cooldown-minutes"
              v-model.number="overloadCooldownForm.cooldown_minutes"
              type="number"
              min="1"
              max="120"
              class="input"
            />
          </SettingRow>
        </SettingsSubpanel>
      </Collapse>
    </SettingsSection>
  </SettingsCard>

  <!-- OpenAI OAuth permission failures and repeated-failure thresholds. -->
  <SettingsCard
    v-show="activeGatewaySection === 'openai'"
    v-content-reveal="activeGatewaySection === 'openai'"
    data-testid="gateway-card-openai-403-cooldown"
    :title="t('admin.settings.openAI403Cooldown.title')"
    :description="t('admin.settings.openAI403Cooldown.description')"
  >
    <ContentSkeleton v-if="openAI403CooldownLoading" variant="form" :rows="3" />
    <SettingsSection v-else>
      <SettingToggleRow
        id="openai-403-cooldown-enabled"
        v-model="openAI403CooldownForm.enabled"
        :label="t('admin.settings.openAI403Cooldown.enabled')"
        :hint="t('admin.settings.openAI403Cooldown.enabledHint')"
      />
      <Collapse :open="openAI403CooldownForm.enabled" unmount-on-hide>
        <SettingsSubpanel>
          <SettingRow
            id="openai-403-cooldown-minutes"
            field
            label-for="openai-403-cooldown-minutes"
            :label="t('admin.settings.openAI403Cooldown.cooldownMinutes')"
            :hint="t('admin.settings.openAI403Cooldown.cooldownMinutesHint')"
          >
            <input
              id="openai-403-cooldown-minutes"
              v-model.number="openAI403CooldownForm.cooldown_minutes"
              type="number"
              min="1"
              max="120"
              class="input"
            />
          </SettingRow>
          <SettingToggleRow
            id="openai-403-error-on-threshold"
            v-model="openAI403CooldownForm.error_on_threshold_enabled"
            :label="t('admin.settings.openAI403Cooldown.errorOnThresholdEnabled')"
            :hint="t('admin.settings.openAI403Cooldown.errorOnThresholdEnabledHint')"
          />
          <template v-if="openAI403CooldownForm.error_on_threshold_enabled">
            <SettingRow
              id="openai-403-threshold-count"
              field
              label-for="openai-403-threshold-count"
              :label="t('admin.settings.openAI403Cooldown.thresholdCount')"
              :hint="t('admin.settings.openAI403Cooldown.thresholdCountHint')"
            >
              <input
                id="openai-403-threshold-count"
                v-model.number="openAI403CooldownForm.threshold_count"
                type="number"
                min="1"
                max="20"
                class="input"
              />
            </SettingRow>
            <SettingRow
              id="openai-403-threshold-window"
              field
              label-for="openai-403-threshold-window"
              :label="t('admin.settings.openAI403Cooldown.thresholdWindowMinutes')"
              :hint="t('admin.settings.openAI403Cooldown.thresholdWindowMinutesHint')"
            >
              <input
                id="openai-403-threshold-window"
                v-model.number="openAI403CooldownForm.threshold_window_minutes"
                type="number"
                min="1"
                max="1440"
                class="input"
              />
            </SettingRow>
          </template>
        </SettingsSubpanel>
      </Collapse>
    </SettingsSection>
  </SettingsCard>

  <!-- Rate-limit cooldown shared across providers. -->
  <SettingsCard
    v-show="activeGatewaySection === 'general'"
    v-content-reveal="activeGatewaySection === 'general'"
    data-testid="gateway-card-rate-limit-cooldown"
    :title="t('admin.settings.rateLimit429Cooldown.title')"
    :description="t('admin.settings.rateLimit429Cooldown.description')"
  >
    <ContentSkeleton v-if="rateLimit429CooldownLoading" variant="form" :rows="3" />
    <SettingsSection v-else>
      <SettingToggleRow
        id="rate-limit-429-cooldown-enabled"
        v-model="rateLimit429CooldownForm.enabled"
        :label="t('admin.settings.rateLimit429Cooldown.enabled')"
        :hint="t('admin.settings.rateLimit429Cooldown.enabledHint')"
      />
      <Collapse :open="rateLimit429CooldownForm.enabled" unmount-on-hide>
        <SettingsSubpanel>
          <SettingRow
            id="rate-limit-429-cooldown-seconds"
            field
            label-for="rate-limit-429-cooldown-seconds"
            :label="t('admin.settings.rateLimit429Cooldown.cooldownSeconds')"
            :hint="t('admin.settings.rateLimit429Cooldown.cooldownSecondsHint')"
          >
            <input
              id="rate-limit-429-cooldown-seconds"
              v-model.number="rateLimit429CooldownForm.cooldown_seconds"
              type="number"
              min="1"
              max="7200"
              class="input"
            />
          </SettingRow>
        </SettingsSubpanel>
      </Collapse>
    </SettingsSection>
  </SettingsCard>

  <!-- Stream timeout actions and escalation thresholds. -->
  <SettingsCard
    v-show="activeGatewaySection === 'general'"
    v-content-reveal="activeGatewaySection === 'general'"
    data-testid="gateway-card-stream-timeout"
    :title="t('admin.settings.streamTimeout.title')"
    :description="t('admin.settings.streamTimeout.description')"
  >
    <ContentSkeleton v-if="streamTimeoutLoading" variant="form" :rows="4" />
    <SettingsSection v-else>
      <SettingToggleRow
        id="stream-timeout-enabled"
        v-model="streamTimeoutForm.enabled"
        :label="t('admin.settings.streamTimeout.enabled')"
        :hint="t('admin.settings.streamTimeout.enabledHint')"
      />
      <Collapse :open="streamTimeoutForm.enabled" unmount-on-hide>
        <SettingsSubpanel>
          <SettingRow
            id="stream-timeout-action"
            field
            :label="t('admin.settings.streamTimeout.action')"
            :hint="t('admin.settings.streamTimeout.actionHint')"
          >
            <Select
              v-model="streamTimeoutForm.action"
              :options="streamTimeoutActionOptions"
              :aria-label="t('admin.settings.streamTimeout.action')"
            />
          </SettingRow>
          <!-- The temporary scheduling pause duration applies when the selected action is temp_unsched. -->
          <SettingRow
            v-if="streamTimeoutForm.action === 'temp_unsched'"
            id="stream-timeout-temp-unsched-minutes"
            field
            label-for="stream-timeout-temp-unsched-minutes"
            :label="t('admin.settings.streamTimeout.tempUnschedMinutes')"
            :hint="t('admin.settings.streamTimeout.tempUnschedMinutesHint')"
          >
            <input
              id="stream-timeout-temp-unsched-minutes"
              v-model.number="streamTimeoutForm.temp_unsched_minutes"
              type="number"
              min="1"
              max="60"
              class="input"
            />
          </SettingRow>
          <SettingRow
            id="stream-timeout-threshold-count"
            field
            label-for="stream-timeout-threshold-count"
            :label="t('admin.settings.streamTimeout.thresholdCount')"
            :hint="t('admin.settings.streamTimeout.thresholdCountHint')"
          >
            <input
              id="stream-timeout-threshold-count"
              v-model.number="streamTimeoutForm.threshold_count"
              type="number"
              min="1"
              max="10"
              class="input"
            />
          </SettingRow>
          <SettingRow
            id="stream-timeout-threshold-window"
            field
            label-for="stream-timeout-threshold-window"
            :label="t('admin.settings.streamTimeout.thresholdWindowMinutes')"
            :hint="t('admin.settings.streamTimeout.thresholdWindowMinutesHint')"
          >
            <input
              id="stream-timeout-threshold-window"
              v-model.number="streamTimeoutForm.threshold_window_minutes"
              type="number"
              min="1"
              max="60"
              class="input"
            />
          </SettingRow>
        </SettingsSubpanel>
      </Collapse>
    </SettingsSection>
  </SettingsCard>

  <!-- Request rectification rules shared across platforms. -->
  <SettingsCard
    v-show="activeGatewaySection === 'general'"
    v-content-reveal="activeGatewaySection === 'general'"
    data-testid="gateway-card-request-rectifier"
    :title="t('admin.settings.rectifier.title')"
    :description="t('admin.settings.rectifier.description')"
  >
    <ContentSkeleton v-if="rectifierLoading" variant="form" :rows="4" />
    <SettingsSection v-else>
      <SettingToggleRow
        id="rectifier-enabled"
        v-model="rectifierForm.enabled"
        :label="t('admin.settings.rectifier.enabled')"
        :hint="t('admin.settings.rectifier.enabledHint')"
      />
      <Collapse :open="rectifierForm.enabled" unmount-on-hide>
        <SettingsSubpanel>
          <SettingToggleRow
            id="rectifier-thinking-signature"
            v-model="rectifierForm.thinking_signature_enabled"
            :label="t('admin.settings.rectifier.thinkingSignature')"
            :hint="t('admin.settings.rectifier.thinkingSignatureHint')"
          />
          <SettingToggleRow
            id="rectifier-thinking-budget"
            v-model="rectifierForm.thinking_budget_enabled"
            :label="t('admin.settings.rectifier.thinkingBudget')"
            :hint="t('admin.settings.rectifier.thinkingBudgetHint')"
          />
          <SettingToggleRow
            id="rectifier-apikey-signature"
            v-model="rectifierForm.apikey_signature_enabled"
            :label="t('admin.settings.rectifier.apikeySignature')"
            :hint="t('admin.settings.rectifier.apikeySignatureHint')"
          />
          <!-- Custom signature patterns apply when API Key signature rectification is enabled. -->
          <RuleListEditor
            v-if="rectifierForm.apikey_signature_enabled"
            :items="rectifierForm.apikey_signature_patterns"
            :title="t('admin.settings.rectifier.apikeyPatterns')"
            :hint="t('admin.settings.rectifier.apikeyPatternsHint')"
            :add-label="t('admin.settings.rectifier.addPattern')"
            :animated="false"
            test-id="rectifier-patterns"
            @add="rectifierForm.apikey_signature_patterns.push('')"
            @remove="rectifierForm.apikey_signature_patterns.splice($event, 1)"
          >
            <template #row="{ index }">
              <input
                v-model="rectifierForm.apikey_signature_patterns[index]"
                type="text"
                class="input"
                :placeholder="t('admin.settings.rectifier.apikeyPatternPlaceholder')"
              />
            </template>
          </RuleListEditor>
        </SettingsSubpanel>
      </Collapse>
    </SettingsSection>
  </SettingsCard>
</template>

<script setup lang="ts">
import { vContentReveal } from '@/directives/contentReveal'
import ContentSkeleton from '@/components/common/ContentSkeleton.vue'
import Collapse from '@/components/common/Collapse.vue'
import SettingRow from '@/components/common/settings/SettingRow.vue'
import SettingToggleRow from '@/components/common/settings/SettingToggleRow.vue'
import SettingsCard from '@/components/common/settings/SettingsCard.vue'
import SettingsSection from '@/components/common/settings/SettingsSection.vue'
import SettingsSubpanel from '@/components/common/settings/SettingsSubpanel.vue'
import { useI18n } from 'vue-i18n'
import Select from '@/components/common/Select.vue'
import RuleListEditor from '@/components/common/RuleListEditor.vue'
import type { useGatewaySettings } from './useGatewaySettings'
import { toRef } from 'vue'
import type { GatewaySection } from './useNavigationSettings'

/**
 * GatewayPolicySettings.vue renders provider cooldown and request rectification
 * cards from the page-owned gateway controller. Cards select their category with
 * v-show so navigation retains the rule editors and their draft rows; endpoint
 * loading flags determine when each dedicated form replaces its skeleton.
 */
// controller holds the page-owned refs and actions used by these cards.
// activeGatewaySection changes their visibility while mounted editors retain draft state
// and their membership in the parent save sequence.
const props = defineProps<{
  controller: ReturnType<typeof useGatewaySettings> // Page-owned gateway actions and state.
  activeGatewaySection: GatewaySection // Current visible gateway category.
}>()
// Template bindings retain the controller refs, so edits participate in the page save snapshots.
const {
  overloadCooldownLoading,
  overloadCooldownForm,
  openAI403CooldownLoading,
  openAI403CooldownForm,
  rateLimit429CooldownLoading,
  rateLimit429CooldownForm,
  streamTimeoutLoading,
  streamTimeoutForm,
  streamTimeoutActionOptions,
  rectifierLoading,
  rectifierForm,
} = props.controller
// Navigation remains reactive when the parent changes category, including while this wrapper is hidden.
const activeGatewaySection = toRef(props, 'activeGatewaySection')
// Translation lookup follows locale changes for the labels and hints rendered by this panel.
const { t } = useI18n()
</script>
