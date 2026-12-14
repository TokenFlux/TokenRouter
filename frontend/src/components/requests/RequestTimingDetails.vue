<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import HelpTooltip from '@/components/common/HelpTooltip.vue'
import Icon from '@/components/icons/Icon.vue'
import RequestTimeline from './RequestTimeline.vue'
import type { UsageLogTiming } from '@/api/usage.types'

// RequestTimingDetails.vue opens a compact timing inspector from a usage row.
// The tooltip releases the selected phase only after a completed dismissal.
withDefaults(
  defineProps<{
    timing: UsageLogTiming
    stream?: boolean
  }>(),
  { stream: undefined },
)
const { t } = useI18n()
</script>

<template>
  <HelpTooltip
    trigger="both"
    class="self-center"
    interactive
    unmount-on-hide
    :accessible-label="t('usage.detailedTiming')"
    width-class="w-[28rem]"
  >
    <template #trigger="{ open, panelId }">
      <button
        type="button"
        class="flex h-4 w-4 shrink-0 items-center justify-center rounded-full bg-surface-subtle text-gray-400 transition-colors hover:bg-surface-hover hover:text-gray-900 focus-visible:ring-2 focus-visible:ring-primary-500/40 dark:text-gray-500 dark:hover:text-white"
        aria-haspopup="dialog"
        :aria-controls="panelId"
        :aria-expanded="open"
        :aria-label="t('usage.detailedTiming')"
      >
        <Icon name="infoCircle" size="xs" />
      </button>
    </template>
    <RequestTimeline :timing="timing" :stream="stream" compact />
  </HelpTooltip>
</template>
