<template>
  <ProviderUsageQueryButton
    v-if="queryEnabled"
    :loading="loading"
    :title="t('admin.providers.upstreamUsage.query')"
    :aria-label="t('admin.providers.upstreamUsage.query')"
    @click="query"
  />
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { Provider } from '@/api/admin/providers.types'
import ProviderUsageQueryButton from './ProviderUsageQueryButton.vue'
import { isUpstreamUsageQueryEnabled } from '@/utils/upstreamUsage'

/**
 * ProviderUpstreamUsageQueryButton.vue exposes the administrator-triggered upstream usage query
 * action for one provider. Configuration controls button visibility, and the parent owns
 * loading state and request execution. Every click delegates a forced refresh through the
 * optional callback.
 */

/**
 * props supplies the row, loading feedback, and optional query callback used by the explicit
 * upstream refresh button.
 */
const props = withDefaults(
  defineProps<{
    provider: Provider // current provider row record
    loading?: boolean // parent query request activity
    /**
     * Optional parent callback owns request execution and receives force true for each
     * administrator click.
     */
    request?:
      | ((
          provider: Provider,
          options?: {
            force?: boolean // bypass parent usage cache
          },
        ) => void)
      | null
  }>(),
  {
    loading: false,
    request: null,
  },
)

/**
 * The translator supplies the query tooltip, while queryEnabled follows the saved provider
 * query configuration to control visibility.
 */
const { t } = useI18n()

/**
 * queryEnabled follows the provider query configuration; disabled-query explanations remain
 * with the owning usage display component.
 */
const queryEnabled = computed(() => isUpstreamUsageQueryEnabled(props.provider))

/**
 * query requests a forced upstream usage refresh for the current provider. An absent request
 * callback leaves the action inert; request lifetime and loading updates remain the parent
 * responsibility.
 */
const query = () => {
  props.request?.(props.provider, { force: true })
}
</script>
