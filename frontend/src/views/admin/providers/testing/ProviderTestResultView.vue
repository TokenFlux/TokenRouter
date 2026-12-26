<template>
  <div
    class="flex min-h-0 flex-1 flex-col gap-4"
    :data-testid="decision ? 'systemone-test-result' : 'provider-test-result'"
  >
    <div v-if="$slots.leading" class="flex min-w-0 shrink-0 items-center gap-2">
      <slot name="leading"></slot>
    </div>

    <div
      class="grid shrink-0 grid-cols-3 divide-x divide-gray-200 rounded-surface border border-gray-200 dark:divide-dark-600 dark:border-dark-600"
    >
      <div v-for="metric in metrics" :key="metric.key" class="min-w-0 px-4 py-3">
        <div class="truncate text-xs text-gray-500 dark:text-dark-400">{{ metric.label }}</div>
        <div
          class="mt-1.5 truncate font-mono text-base font-semibold tabular-nums text-gray-900 dark:text-dark-50"
          :title="metric.value"
        >
          {{ metric.value }}
        </div>
      </div>
    </div>

    <div
      class="flex min-h-64 flex-1 flex-col overflow-hidden rounded-surface border border-gray-200 dark:border-dark-600"
    >
      <div
        class="flex h-11 shrink-0 items-center justify-between gap-2 border-b border-gray-200 px-4 dark:border-dark-600"
      >
        <span class="truncate text-sm font-medium text-gray-700 dark:text-dark-200">
          {{ outputLabel }}
        </span>
        <div class="flex items-center gap-1">
          <button
            type="button"
            class="btn-icon-sm text-gray-500 enabled:hover:bg-surface-hover enabled:hover:text-gray-700 disabled:cursor-not-allowed disabled:opacity-40 dark:text-dark-400 dark:enabled:hover:text-dark-100"
            :disabled="!copyText"
            :title="t('admin.providers.testDialog.copy')"
            :aria-label="t('admin.providers.testDialog.copy')"
            @click="copyOutput"
          >
            <Icon name="copy" size="sm" />
          </button>
          <div v-segmented class="segmented" role="radiogroup" :aria-label="outputLabel">
            <button
              v-for="item in viewOptions"
              :key="item.value"
              type="button"
              role="radio"
              :aria-checked="outputView === item.value"
              :class="[
                'segmented-item px-2.5 py-1 text-xs',
                { 'segmented-item-active': outputView === item.value },
              ]"
              @click="outputView = item.value"
            >
              {{ item.label }}
            </button>
          </div>
        </div>
      </div>

      <p
        v-if="
          decision &&
          run.decisionResult &&
          decisionInput !== undefined &&
          decisionInput !== run.decisionInput
        "
        class="shrink-0 px-4 py-2 text-xs text-gray-500 dark:text-dark-400"
        role="status"
        data-testid="decision-stale-input"
      >
        {{ t('admin.providers.decisionTest.inputChanged') }}
      </p>
      <div
        ref="outputRef"
        class="min-h-0 flex-1 overflow-auto overscroll-contain p-4"
        data-testid="provider-test-output"
      >
        <SettingsNotice
          v-if="run.status === 'error' && outputView !== 'log'"
          tone="error"
          class="mb-3 break-words"
        >
          {{ run.errorMessage }}
        </SettingsNotice>
        <template v-if="outputView === 'reply'">
          <SystemOneTestAnswers
            v-if="decision && run.status !== 'error'"
            :result="run.decisionResult"
            :questions="run.decisionQuestions"
            :preview="run.decisionPreview"
            :usage-valid="run.decisionUsageValid"
            :running="running"
          />
          <div
            v-else-if="!decision && run.replyText"
            class="whitespace-pre-wrap break-words text-sm leading-relaxed text-gray-800 dark:text-dark-100"
          >
            {{ run.replyText
            }}<span
              v-if="running"
              class="ml-0.5 inline-block h-4 w-1.5 animate-pulse bg-primary-500 align-text-bottom"
            ></span>
          </div>

          <div v-if="!decision && run.audios.length > 0" class="mt-3 space-y-2">
            <audio
              v-for="(audio, index) in run.audios"
              :key="`${index}-${audio.url.length}-${audio.url.slice(-24)}`"
              controls
              :src="audio.url"
              class="w-full"
              data-testid="provider-test-audio"
            />
          </div>

          <div v-if="!decision && run.images.length > 0" class="mt-3 flex flex-wrap gap-3">
            <button
              v-for="(image, index) in run.images"
              :key="`${image.url}-${index}`"
              type="button"
              class="group/img relative overflow-hidden rounded-surface border control-surface transition"
              @click="previewImageUrl = image.url"
            >
              <img
                :src="image.thumbnailUrl || image.url"
                referrerpolicy="no-referrer"
                :alt="t('admin.providers.imagePreviewAlt', { index: index + 1 })"
                class="max-h-64 w-full object-contain"
              />
              <span
                class="absolute inset-0 flex items-center justify-center bg-black/0 transition-colors group-hover/img:bg-black/20"
              >
                <Icon
                  name="eye"
                  size="lg"
                  class="text-white opacity-0 drop-shadow-lg transition-opacity group-hover/img:opacity-100"
                />
              </span>
            </button>
          </div>

          <div
            v-if="!decision && !hasReply && run.status !== 'error'"
            class="flex h-full min-h-40 flex-col items-center justify-center gap-2 px-4 text-center"
          >
            <Icon
              v-if="running"
              name="loader"
              size="lg"
              class="animate-spin text-primary-500"
              :animate-on-hover="false"
            />
            <Icon v-else name="beaker" size="lg" class="text-gray-300 dark:text-dark-600" />
            <div class="text-sm font-medium text-gray-700 dark:text-dark-200">{{ emptyTitle }}</div>
            <p class="max-w-sm text-xs text-gray-500 dark:text-dark-400">
              {{ emptyDescription }}
            </p>
          </div>
        </template>

        <template v-else-if="outputView === 'json'">
          <pre
            v-if="decisionJSON"
            class="whitespace-pre-wrap break-words font-mono text-xs leading-relaxed text-gray-800 dark:text-dark-100"
            >{{ decisionJSON }}</pre>
          <div
            v-else-if="run.status !== 'error'"
            class="flex h-full min-h-40 flex-col items-center justify-center gap-2 text-center text-sm text-gray-500 dark:text-dark-400"
          >
            <Icon name="document" size="lg" class="text-gray-300 dark:text-dark-600" />
            <span>{{ emptyDescription }}</span>
          </div>
        </template>

        <template v-else>
          <div v-if="run.logLines.length > 0" class="space-y-1 font-mono text-xs leading-relaxed">
            <div
              v-for="(line, index) in run.logLines"
              :key="index"
              :class="['break-words', LOG_TONE_CLASSES[line.tone]]"
            >
              {{ line.text }}
            </div>
          </div>
          <div
            v-else
            class="flex h-full min-h-40 flex-col items-center justify-center gap-2 text-center text-sm text-gray-500 dark:text-dark-400"
          >
            <Icon name="terminal" size="lg" class="text-gray-300 dark:text-dark-600" />
            <span>{{ t('admin.providers.testDialog.logEmpty') }}</span>
          </div>
        </template>
      </div>
    </div>

    <!-- Expanded test-image preview. -->
    <Teleport to="body">
      <MotionTransition name="fade">
        <div
          v-if="previewImageUrl"
          class="fixed inset-0 z-tooltip flex items-center justify-center bg-[var(--overlay-bg-strong)] p-4"
          @click.self="previewImageUrl = ''"
        >
          <button
            type="button"
            class="absolute right-4 top-4 rounded-full bg-black/50 p-2 text-white transition-colors hover:bg-black/70"
            :aria-label="t('common.close')"
            @click="previewImageUrl = ''"
          >
            <Icon name="x" size="lg" />
          </button>
          <img
            :src="previewImageUrl"
            referrerpolicy="no-referrer"
            :alt="t('admin.providers.imageLightboxAlt')"
            class="max-h-[90vh] max-w-[90vw] rounded-control object-contain shadow-2xl"
          />
        </div>
      </MotionTransition>
    </Teleport>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import MotionTransition from '@/components/common/MotionTransition.vue'
import SettingsNotice from '@/components/common/settings/SettingsNotice.vue'
import Icon from '@/components/icons/Icon.vue'
import { vSegmented } from '@/directives/segmented'
import { useClipboard } from '@/composables/useClipboard'
import { formatTokens } from '@/utils/format'
import type { ProviderTestLogTone, ProviderTestRun } from './providerTestRun'
import SystemOneTestAnswers from './SystemOneTestAnswers.vue'

/**
 * ProviderTestResultView.vue renders a shared test run as reply content, decision answers,
 * JSON, or event logs. It displays browser timings separately from validated decision token
 * usage. Missing metrics keep a placeholder, and valid zero token counts remain visible when
 * the completion event marks usage valid.
 */

/**
 * props supplies the shared run and output kind; the result view derives display state without
 * controlling request execution.
 */
const props = defineProps<{
  run: ProviderTestRun // shared reactive test output
  decision?: boolean // render decision answer mode
  /** Current draft identity labels retained results when the administrator edits images, state, or questions. */
  decisionInput?: string | null
}>()

/**
 * Translation and clipboard services support result labels and the copy action for the
 * currently selected textual output.
 */
const { t } = useI18n()
const { copyToClipboard } = useClipboard()

/**
 * LOG_TONE_CLASSES maps executor log tones to readable status colors in the light and dark
 * output panels.
 */
const LOG_TONE_CLASSES: Record<ProviderTestLogTone, string> = {
  info: 'text-primary-600 dark:text-primary-400',
  muted: 'text-gray-500 dark:text-dark-400',
  success: 'text-green-600 dark:text-green-400',
  error: 'text-red-600 dark:text-red-400',
}

/**
 * Output view, image preview, and scroll target are local presentation state retained while the
 * mounted result component receives run updates.
 */
const outputRef = ref<HTMLElement | null>(null)
const outputView = ref<'reply' | 'json' | 'log'>('reply')
const previewImageUrl = ref('')
/**
 * Missing-metric and result predicates keep absent measurements distinct from numeric zero and
 * choose the text or decision output presentation.
 */
const missingMetric = '—'
const running = computed(() => props.run.status === 'connecting')
const hasReply = computed(() =>
  props.decision
    ? !!props.run.decisionResult
    : !!props.run.replyText || props.run.images.length > 0 || props.run.audios.length > 0,
)
/**
 * Decision display values format the response for copying and require the separate usage-valid
 * flag before exposing token counts.
 */
const decisionJSON = computed(() =>
  props.run.decisionResult ? JSON.stringify(props.run.decisionResult, null, 2) : '',
)
const outputLabel = computed(() =>
  t(props.decision ? 'admin.providers.decisionTest.output' : 'admin.providers.testDialog.output'),
)
const tokenUsage = computed(() => {
  const usage = props.run.decisionResult?.usage
  if (!props.run.decisionUsageValid || !usage) return missingMetric
  return `${formatTokens(usage.input_tokens)} / ${formatTokens(usage.output_tokens)}`
})

/**
 * viewOptions offers reply and log tabs for every test and adds the JSON tab for structured
 * decision results.
 */
const viewOptions = computed(() => [
  {
    value: 'reply' as const,
    label: t(
      props.decision
        ? 'admin.providers.decisionTest.viewResult'
        : 'admin.providers.testDialog.viewReply',
    ),
  },
  ...(props.decision ? [{ value: 'json' as const, label: 'JSON' }] : []),
  { value: 'log' as const, label: t('admin.providers.testDialog.viewLog') },
])

/**
 * formatSeconds renders browser milliseconds as seconds with two fractional digits. A null
 * measurement uses the missing-metric placeholder, preserving the difference between absent
 * timing and a measured zero.
 */
const formatSeconds = (value: number | null) =>
  // Convert browser milliseconds while retaining a distinct missing-timing placeholder.
  value == null ? missingMetric : `${(value / 1000).toFixed(2)} s`

/**
 * metrics uses the same three-column layout for both modes, replacing first-output latency with
 * validated token usage for decisions.
 */
const metrics = computed(() =>
  props.decision
    ? [
        {
          key: 'model',
          label: t('admin.providers.testDialog.metricModel'),
          value: props.run.decisionResult?.model || props.run.resolvedModel || missingMetric,
        },
        {
          key: 'total',
          label: t('admin.providers.testDialog.metricTotal'),
          value: formatSeconds(props.run.totalMs),
        },
        {
          key: 'usage',
          label: t('admin.providers.decisionTest.metricUsage'),
          value: tokenUsage.value,
        },
      ]
    : [
        {
          key: 'model',
          label: t('admin.providers.testDialog.metricModel'),
          value: props.run.resolvedModel || missingMetric,
        },
        {
          key: 'first',
          label: t('admin.providers.testDialog.metricFirstToken'),
          value: formatSeconds(props.run.firstTokenMs),
        },
        {
          key: 'total',
          label: t('admin.providers.testDialog.metricTotal'),
          value: formatSeconds(props.run.totalMs),
        },
      ],
)

/**
 * Empty-state labels distinguish active calculation, completed requests without content, and a
 * run that has not produced a result.
 */
const emptyTitle = computed(() => {
  if (props.decision && running.value) return t('admin.providers.decisionTest.waitingTitle')
  if (running.value) return t('admin.providers.testDialog.waitingTitle')
  if (props.run.status === 'success') return t('admin.providers.testDialog.noContentTitle')
  return t('admin.providers.testDialog.emptyTitle')
})
const emptyDescription = computed(() => {
  if (props.decision && running.value) return t('admin.providers.decisionTest.running')
  if (running.value) return t('admin.providers.testDialog.waitingDescription')
  if (props.run.status === 'success') return t('admin.providers.testDialog.noContentDescription')
  return t(
    props.decision
      ? 'admin.providers.decisionTest.empty'
      : 'admin.providers.testDialog.emptyDescription',
  )
})

/**
 * copyText follows the selected log view, then the decision result JSON or accumulated text
 * reply for the copy action.
 */
const copyText = computed(() =>
  outputView.value === 'log'
    ? props.run.logLines.map((line) => line.text).join('\n')
    : props.decision
      ? decisionJSON.value
      : props.run.replyText,
)

// Wait for rendered output before adjusting scroll position; streamed text follows the bottom,
// while decision answers begin at the first question.
watch(
  () => [
    props.run.replyText.length,
    props.run.logLines.length,
    props.run.decisionResult,
    outputView.value,
  ],
  async () => {
    await nextTick()
    if (outputRef.value) {
      outputRef.value.scrollTop =
        props.decision && outputView.value !== 'log' ? 0 : outputRef.value.scrollHeight
    }
  },
)

watch(
  () => props.decision,
  (decision) => {
    if (!decision && outputView.value === 'json') outputView.value = 'reply'
  },
)

/**
 * copyOutput copies the text selected by the current output view and displays a localized
 * success message. Empty output does nothing; decision replies use their formatted result JSON.
 */
const copyOutput = () => {
  if (!copyText.value) return
  copyToClipboard(copyText.value, t('admin.providers.outputCopied'))
}
</script>
