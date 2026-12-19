<template>
  <SettingsSection data-testid="upstream-usage-config">
    <SettingToggleRow
      :id="`${uid}-enabled`"
      v-model="enabledModel"
      :label="t('admin.providers.upstreamUsage.title')"
      :hint="t('admin.providers.upstreamUsage.hint')"
      testid="upstream-usage-enabled"
    />

    <Collapse :open="enabledModel && (!adapterInfo.automatic || !!baseUrlInfo)" unmount-on-hide>
      <SettingsSubpanel>
        <div v-if="!adapterInfo.automatic">
          <label class="input-label">{{ t('admin.providers.upstreamUsage.adapter') }}</label>
          <Select
            v-model="adapterModel"
            :options="adapterOptions"
            data-testid="upstream-usage-adapter"
          />
        </div>
        <div v-if="baseUrlInfo">
          <label class="input-label">{{ t('admin.providers.upstreamUsage.baseUrl') }}</label>
          <input
            v-model="baseUrlModel"
            type="text"
            class="input"
            :placeholder="
              baseUrlInfo.defaultRoot ?? t('admin.providers.upstreamUsage.baseUrlPlaceholder')
            "
            data-testid="upstream-usage-base-url"
          />
          <p class="input-hint">{{ t(baseUrlInfo.hintKey) }}</p>
        </div>
        <div v-if="adapter === 'getoken'" data-provider-field="getoken-balance-query-key">
          <label :for="`${uid}-getoken-key`" class="input-label">{{
            t('admin.providers.upstreamUsage.geTokenBalanceQueryKey')
          }}</label>
          <input
            :id="`${uid}-getoken-key`"
            v-model="geTokenBalanceQueryKey"
            type="password"
            class="input font-mono"
            autocomplete="new-password"
            :placeholder="
              hasGeTokenBalanceQueryKey
                ? t('admin.providers.upstreamUsage.geTokenKeySaved')
                : t('admin.providers.upstreamUsage.geTokenKeyPlaceholder')
            "
            data-testid="upstream-usage-getoken-key"
          />
          <p class="input-hint">{{ t('admin.providers.upstreamUsage.geTokenKeyHint') }}</p>
        </div>
        <template v-else-if="adapter === 'new_api'">
          <div>
            <label class="input-label">{{
              t('admin.providers.upstreamUsage.walletAccessToken')
            }}</label>
            <input
              v-model="walletAccessTokenModel"
              type="password"
              class="input font-mono"
              autocomplete="new-password"
              :placeholder="t('admin.providers.upstreamUsage.walletAccessTokenPlaceholder')"
              data-testid="upstream-usage-wallet-access-token"
            />
            <p class="input-hint">{{ t('admin.providers.upstreamUsage.walletAccessTokenHint') }}</p>
          </div>
          <div>
            <label class="input-label">{{ t('admin.providers.upstreamUsage.walletUserId') }}</label>
            <input
              v-model="walletUserIdModel"
              type="text"
              inputmode="numeric"
              class="input"
              :placeholder="t('admin.providers.upstreamUsage.walletUserIdPlaceholder')"
              data-testid="upstream-usage-wallet-user-id"
            />
            <p class="input-hint">{{ t('admin.providers.upstreamUsage.walletUserIdHint') }}</p>
          </div>
        </template>
      </SettingsSubpanel>
    </Collapse>
  </SettingsSection>
</template>

<script setup lang="ts">
import Collapse from '@/components/common/Collapse.vue'
import SettingsSection from '@/components/common/settings/SettingsSection.vue'
import SettingsSubpanel from '@/components/common/settings/SettingsSubpanel.vue'
import SettingToggleRow from '@/components/common/settings/SettingToggleRow.vue'

import { computed, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import Select from '@/components/common/Select.vue'
import type { SelectOption } from '@/types/ui'
import type { UpstreamUsageAdapter } from '@/api/admin/providers.types'
import {
  isManualUpstreamUsageAdapter,
  MANUAL_USAGE_ADAPTERS,
  UPSTREAM_USAGE_ADAPTERS,
} from '@/utils/upstreamUsage'

// UpstreamUsageConfigEditor.vue edits a provider usage-query adapter, management address,
// and wallet credentials. Each input emits its own value to the parent form. The
// parent passes the resolved adapter, and UPSTREAM_USAGE_ADAPTERS decides whether the
// manual selector and the management address appear. GeToken and New API keep
// independent wallet credentials.

// props exposes caller-owned inputs used by the template and derived state in this
// component.
const props = withDefaults(
  defineProps<{
    // enabled, adapter, and baseUrl describe the management query. walletAccessToken and
    // walletUserId belong to New API wallet authentication; parent hydration and patch
    // construction keep blank token drafts and clear blank nonsecret user identifiers.
    enabled: boolean // Parent-owned feature enable draft.
    // Resolved adapter for the drafted provider: a platform-selected vendor adapter or
    // the manual relay choice.
    adapter: UpstreamUsageAdapter
    baseUrl: string // Independent management query address.
    hasGeTokenBalanceQueryKey?: boolean // Stored key presence without its value.
    // New API replacement token; EditProviderModal keeps the server-stored secret when
    // this draft is empty.
    walletAccessToken?: string
    walletUserId?: string // New API wallet user identifier.
  }>(),
  {
    enabled: true,
    adapter: 'sub2api',
    baseUrl: '',
    hasGeTokenBalanceQueryKey: false,
    walletAccessToken: '',
    walletUserId: '',
  },
)

// geTokenBalanceQueryKey holds only the administrator's replacement key.
const geTokenBalanceQueryKey = defineModel<string>('geTokenBalanceQueryKey', { default: '' })

// emit publishes typed draft changes and actions to the parent that owns this component.
const emit = defineEmits<{
  'update:enabled': [value: boolean] // Replacement enabled draft value.
  'update:adapter': [value: UpstreamUsageAdapter] // Replacement adapter draft value.
  'update:baseUrl': [value: string] // Replacement base url draft value.
  'update:walletAccessToken': [value: string] // Replacement wallet access token draft value.
  'update:walletUserId': [value: string] // Replacement wallet user id draft value.
}>()

// t resolves interface labels from the active component locale while reactive consumers
// update their displayed text.
const { t } = useI18n()
// uid supplies one stable instance ID so labels target their own input when several
// editors are mounted.
const uid = useId()

// adapterOptions lists manually selectable usage formats with localized names while their
// wire values remain stable for parent payload construction.
const adapterOptions = computed<SelectOption[]>(() =>
  MANUAL_USAGE_ADAPTERS.map(({ value, labelKey }) => ({ value, label: t(labelKey) })),
)

// adapterInfo and baseUrlInfo describe the controls the resolved adapter needs: the
// manual selector for relay formats and the management address with its default.
const adapterInfo = computed(() => UPSTREAM_USAGE_ADAPTERS[props.adapter])
const baseUrlInfo = computed(() => adapterInfo.value.baseUrl)

// enabledModel forwards the query switch to the parent and reflects its current value in
// the shared toggle row.
const enabledModel = computed({
  get: () => props.enabled,
  set: (value: boolean) => emit('update:enabled', value),
})

// adapterModel accepts registered manual adapter values and ignores cleared or unknown
// selector values before emitting a parent update.
const adapterModel = computed({
  get: () => props.adapter,
  set: (value: string | number | boolean | null) => {
    if (!isManualUpstreamUsageAdapter(value)) return
    // A management override for another service must not receive this adapter's credential.
    if (
      props.baseUrl &&
      baseUrlInfo.value?.defaultRoot !== UPSTREAM_USAGE_ADAPTERS[value].baseUrl?.defaultRoot
    ) {
      emit('update:baseUrl', '')
    }
    emit('update:adapter', value)
  },
})

// baseUrlModel forwards the independent management address draft to the parent without
// normalizing its text inside this editor.
const baseUrlModel = computed({
  get: () => props.baseUrl,
  set: (value: string) => emit('update:baseUrl', value),
})

// walletAccessTokenModel forwards replacement token text. EditProviderModal initializes
// this draft empty for redacted credentials and writes a replacement only when the
// administrator enters nonblank text.
const walletAccessTokenModel = computed({
  get: () => props.walletAccessToken,
  set: (value: string) => emit('update:walletAccessToken', value),
})

// walletUserIdModel forwards the optional wallet user ID. EditProviderModal removes its
// nonsecret credential key when this draft is empty and writes the trimmed value
// otherwise.
const walletUserIdModel = computed({
  get: () => props.walletUserId,
  set: (value: string) => emit('update:walletUserId', value),
})
</script>
