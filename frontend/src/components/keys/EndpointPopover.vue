<script setup lang="ts">
import HelpTooltip from '@/components/common/HelpTooltip.vue'
import Icon from '@/components/icons/Icon.vue'
import { onBeforeUnmount, shallowRef } from 'vue'
import { useI18n } from 'vue-i18n'
import { useClipboard } from '@/composables/useClipboard'
import { COPY_FEEDBACK_MS } from '@/constants/ui'
import type { APIEndpoint } from '@/api/settings.types'

// EndpointPopover.vue displays named connection addresses in the supplied order
// with per-row clipboard feedback and optional speed tests.

withDefaults(
  defineProps<{
    endpoints: APIEndpoint[] // Copyable addresses with their display names and descriptions.
    showSpeedTest?: boolean // Management transports omit the external diagnostic link.
  }>(),
  { showSpeedTest: true },
)

const { t } = useI18n()
const { copyToClipboard } = useClipboard()
const copied = shallowRef<APIEndpoint | null>(null)
let copiedResetTimer: number | undefined
let disposed = false

// Equal URLs may represent separate named entries. Confirm only the chosen row.
async function copy(item: APIEndpoint) {
  const success = await copyToClipboard(item.endpoint, t('keys.endpoints.copied'))
  if (!success || disposed) return
  copied.value = item
  window.clearTimeout(copiedResetTimer)
  copiedResetTimer = window.setTimeout(() => {
    copied.value = null
  }, COPY_FEEDBACK_MS)
}

// isCopied keeps the indicator on the same ID across reordering but drops it if the address changes.
function isCopied(item: APIEndpoint) {
  return copied.value?.id === item.id && copied.value.endpoint === item.endpoint
}

// tooltipHint selects the copy instruction or confirmation for the hovered endpoint.
function tooltipHint(item: APIEndpoint): string {
  return isCopied(item) ? t('keys.endpoints.copiedHint') : t('keys.endpoints.clickToCopy')
}

// speedTestUrl encodes the endpoint into the external HTTP speed-test URL.
function speedTestUrl(endpoint: string): string {
  return `https://www.tcptest.cn/http/${encodeURIComponent(endpoint)}`
}

onBeforeUnmount(() => {
  disposed = true
  window.clearTimeout(copiedResetTimer)
})
</script>

<template>
  <div v-if="endpoints.length" class="flex flex-wrap gap-2">
    <div
      v-for="item in endpoints"
      :key="item.id"
      class="flex min-w-0 items-center gap-1.5 rounded-control border control-surface px-2.5 py-1.5 text-xs [overflow-wrap:anywhere]"
    >
      <span class="font-medium text-ink-secondary">{{ item.name }}</span>
      <span class="text-gray-300 dark:text-dark-500">|</span>

      <!-- Override HelpTooltip's inline icon margin because the chip flex gap already spaces the endpoint from the divider. -->
      <HelpTooltip class="!ml-0" trigger="hover" width-class="w-max" :closable="false">
        <template #trigger>
          <!-- Keep the resting URL clean inside the chip while retaining .text-link's brand underline on hover and keyboard focus. -->
          <code
            class="cursor-pointer font-mono text-link no-underline hover:underline focus-visible:underline"
            role="button"
            tabindex="0"
            @click="copy(item)"
            @keydown.enter.prevent="copy(item)"
            @keydown.space.prevent="copy(item)"
            >{{ item.endpoint }}</code
          >
        </template>
        <div class="max-w-sm space-y-1 text-left">
          <p v-if="item.description" class="break-words text-xs leading-relaxed">
            {{ item.description }}
          </p>
          <p
            class="text-xs leading-relaxed"
            :class="item.description ? 'text-gray-300 dark:text-dark-300' : ''"
          >
            {{ tooltipHint(item) }}
          </p>
        </div>
      </HelpTooltip>

      <button
        type="button"
        class="rounded-compact p-0.5 transition-colors hover:bg-surface-hover"
        :class="
          isCopied(item)
            ? 'text-emerald-500 dark:text-emerald-400'
            : 'text-gray-400 hover:text-gray-900 focus:text-gray-900 dark:text-gray-500 dark:hover:text-white dark:focus:text-white'
        "
        :aria-label="tooltipHint(item)"
        @click="copy(item)"
      >
        <Icon
          name="check"
          size="xs"
          :animate-on-hover="false"
          v-if="isCopied(item)"
          class="h-3 w-3"
        />
        <Icon name="copy" size="xs" v-else class="h-3 w-3" />
      </button>

      <a
        v-if="showSpeedTest"
        :href="speedTestUrl(item.endpoint)"
        target="_blank"
        rel="noopener noreferrer"
        class="rounded-compact p-0.5 text-gray-400 transition-colors hover:bg-surface-hover hover:text-amber-500 dark:text-gray-500 dark:hover:text-amber-400"
        :title="t('keys.endpoints.speedTest')"
      >
        <Icon name="bolt" size="xs" class="h-3 w-3" />
      </a>
    </div>
  </div>
</template>
