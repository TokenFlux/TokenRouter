<template>
  <BaseDialog
    :show="show"
    :title="t('admin.providers.testDialog.title', { name: provider?.name ?? '' })"
    width="wide"
    :body-scroll="false"
    flush
    @close="handleClose"
  >
    <template #header-icon>
      <!-- The provider brand icon follows the shared model-brand display, with monochrome artwork inheriting the current text color. -->
      <span
        v-if="provider"
        class="flex h-10 w-10 shrink-0 items-center justify-center rounded-control border border-gray-200 bg-surface-subtle text-gray-900 dark:border-dark-600 dark:text-white"
      >
        <ProviderIcon v-if="hasProviderBrandIcon" :brand="provider.platform" size="22px" />
        <PlatformIcon
          v-else
          :platform="provider.platform"
          size="lg"
          :class="platformIconClass(provider.platform)"
        />
      </span>
    </template>

    <template #header-actions>
      <SettingsSegmented
        v-if="!isToolOnlyPlan"
        v-model="testScope"
        :options="scopeOptions"
        :ariaLabel="t('admin.providers.testDialog.scope')"
        :disabled="busy"
        class="hidden shrink-0 sm:inline-flex"
      />
    </template>

    <div
      class="flex min-h-0 flex-1 flex-col overflow-y-auto md:h-[38rem] md:flex-initial md:flex-row md:overflow-hidden"
    >
      <!-- The left panel edits parameters for the current test request. -->
      <aside
        :aria-label="t('admin.providers.testDialog.settings')"
        class="flex shrink-0 flex-col gap-5 border-b border-gray-200 bg-surface-subtle px-4 py-5 dark:border-dark-600 sm:px-6 md:w-72 md:overflow-y-auto md:border-b-0 md:border-r"
      >
        <SettingsSegmented
          v-if="!isToolOnlyPlan"
          v-model="testScope"
          :options="scopeOptions"
          :ariaLabel="t('admin.providers.testDialog.scope')"
          :disabled="busy"
          block
          class="sm:hidden"
        />

        <div class="text-sm font-semibold text-gray-900 dark:text-dark-50">
          {{ t('admin.providers.testDialog.settings') }}
        </div>

        <div v-if="groupOptions.length" class="space-y-1.5">
          <label class="input-label" for="provider-test-group">{{
            t('admin.providers.columns.groups')
          }}</label>
          <Select
            id="provider-test-group"
            v-model="selectedGroupId"
            :options="groupOptions"
            :disabled="busy"
            data-testid="provider-test-group"
          />
        </div>

        <div v-if="imageTestAvailable" class="space-y-1.5">
          <div class="input-label">{{ t('admin.providers.testDialog.type') }}</div>
          <SettingsSegmented
            v-model="testType"
            :options="testTypeOptions"
            :ariaLabel="t('admin.providers.testDialog.type')"
            :disabled="busy"
            block
          />
        </div>

        <div v-if="testScope === 'single' && requiresModelSelection" class="space-y-1.5">
          <label class="input-label" :for="modelFieldId">{{
            t('admin.providers.testDialog.model')
          }}</label>
          <Select
            :id="modelFieldId"
            data-testid="provider-test-model"
            v-model="selectedModelId"
            :options="availableModels"
            :disabled="loadingModels || busy"
            value-key="id"
            label-key="id"
            creatable
            :placeholder="
              loadingModels ? t('common.loading') : t('admin.providers.testDialog.modelPlaceholder')
            "
          />
        </div>

        <p
          v-if="requiresModelSelection && !loadingModels && availableModels.length === 0"
          class="input-hint"
          data-testid="provider-test-models-empty"
        >
          {{ t('admin.providers.testDialog.modelsEmpty') }}
        </p>

        <div v-if="testType === 'text'" class="space-y-1.5">
          <label class="input-label" :for="protocolFieldId">{{
            t('admin.providers.testDialog.protocol')
          }}</label>
          <Select
            :id="protocolFieldId"
            v-model="testProtocol"
            :options="protocolOptions"
            :disabled="busy || !isProtocolSelectable || isCompactTestMode"
            :placeholder="t('admin.providers.testDialog.protocolNone')"
            data-testid="provider-test-protocol"
          />
          <p v-if="protocolHint" class="input-hint">{{ protocolHint }}</p>
        </div>

        <div v-if="isOpenAIProvider && testType === 'text'" class="space-y-1.5">
          <label class="input-label" :for="modeFieldId">{{
            t('admin.providers.openai.testMode')
          }}</label>
          <Select
            :id="modeFieldId"
            v-model="testMode"
            :options="openAITestModeOptions"
            :disabled="busy"
          />
        </div>

        <div v-if="testScope === 'batch'" class="space-y-1.5">
          <label class="input-label" :for="concurrencyFieldId">{{
            t('admin.providers.testDialog.batch.concurrency')
          }}</label>
          <Select
            :id="concurrencyFieldId"
            v-model="batch.concurrency"
            :options="concurrencyOptions"
            :disabled="busy"
            data-testid="provider-batch-concurrency"
          />
        </div>

        <DeepSeekSearchFields
          v-if="testScope === 'single' && testProtocol === 'deepseek_search'"
          :key="`${provider?.id}-${show}`"
          :disabled="busy"
          :has-file="readingToolFile || !!uploadedToolFile"
          @change="updateSearchInput"
        />

        <div v-if="testScope === 'single' && testProtocol === 'deepseek_ocr'" class="space-y-1.5">
          <label class="input-label" :for="ocrPurposeFieldId">{{
            t('admin.providers.deepseekToolTest.ocrPurposeLabel')
          }}</label>
          <Select
            :id="ocrPurposeFieldId"
            v-model="ocrPurpose"
            :options="ocrPurposeOptions"
            :disabled="busy"
            data-testid="provider-test-ocr-purpose"
          />
        </div>

        <div v-if="testScope === 'single' && testProtocol === 'deepseek_tts'" class="space-y-1.5">
          <label class="input-label" :for="ttsVoiceFieldId">{{
            t('admin.providers.deepseekToolTest.voiceIdLabel')
          }}</label>
          <input
            :id="ttsVoiceFieldId"
            v-model="ttsVoiceId"
            type="text"
            class="input"
            :placeholder="t('admin.providers.deepseekToolTest.voiceIdPlaceholder')"
            :disabled="busy"
            data-testid="provider-test-tts-voice"
          />
        </div>

        <div
          v-if="
            testScope === 'single' &&
            (testProtocol === 'deepseek_ocr' ||
              testProtocol === 'deepseek_asr' ||
              (searchByImage && !searchInput.image_url))
          "
          class="space-y-1.5"
        >
          <label class="input-label" :for="toolFileFieldId">{{
            t('admin.providers.deepseekToolTest.fileLabel')
          }}</label>
          <input
            :id="toolFileFieldId"
            ref="toolFileInputRef"
            type="file"
            :accept="toolFileAccept"
            class="sr-only"
            :disabled="busy"
            data-testid="provider-test-tool-file"
            @change="handleToolFileChange"
          />
          <div class="flex items-center gap-2">
            <button
              type="button"
              class="btn btn-secondary flex-1 truncate"
              :disabled="busy"
              data-testid="provider-test-tool-file-trigger"
              @click="openToolFilePicker"
            >
              {{ uploadedToolFile?.name || t('admin.providers.deepseekToolTest.chooseFile') }}
            </button>
            <button
              v-if="uploadedToolFile || toolUploadError"
              type="button"
              class="btn-icon-sm text-gray-500 transition-colors enabled:hover:bg-surface-hover enabled:hover:text-gray-700 dark:text-dark-400 dark:enabled:hover:text-dark-100"
              :disabled="busy"
              :title="t('admin.providers.deepseekToolTest.clearFile')"
              :aria-label="t('admin.providers.deepseekToolTest.clearFile')"
              data-testid="provider-test-tool-file-clear"
              @click="clearUploadedToolFile"
            >
              <Icon name="x" size="sm" />
            </button>
          </div>
          <p v-if="toolUploadError" class="text-xs text-red-600 dark:text-red-400">
            {{ toolUploadError }}
          </p>
          <p v-else class="input-hint">{{ toolFileSampleHint }}</p>
        </div>

        <SystemOneTestForm
          v-if="isDecisionProvider"
          :key="`${provider?.id}-${show}`"
          :disabled="busy"
          @change="updateDecisionForm"
        />
        <TextArea
          v-else-if="showPromptInput"
          v-model="testPrompt"
          :label="promptInputLabel"
          :placeholder="promptInputPlaceholder"
          :disabled="busy"
          data-testid="provider-test-prompt"
          rows="4"
        />
      </aside>

      <!-- The right panel shows a single result or batch models; on narrow screens it expands with content in the shared scroll area. -->
      <section
        :aria-label="t('admin.providers.testDialog.results')"
        class="flex min-w-0 flex-col px-4 py-5 sm:px-6 md:min-h-0 md:flex-1"
      >
        <ProviderTestResultView
          v-if="testScope === 'single'"
          :run="singleRun"
          :decision="isDecisionProvider"
          :decision-input="decisionInput"
        />
        <ProviderTestBatchPanel
          v-else
          :batch="batch"
          :decision="isDecisionProvider"
          :decision-input="decisionInput"
        />
      </section>
    </div>

    <footer class="flex shrink-0 items-center justify-end gap-3 px-4 py-3 sm:px-6">
      <button type="button" class="btn btn-secondary" @click="handleClose">
        {{ t('common.close') }}
      </button>

      <button
        v-if="testScope === 'single'"
        type="button"
        class="btn btn-primary"
        data-testid="provider-test-start"
        :disabled="!canTestSingle"
        @click="startTest"
      >
        <Icon
          v-if="singleRunning"
          name="loader"
          size="sm"
          class="animate-spin"
          :animate-on-hover="false"
        />
        <Icon v-else-if="singleRun.status === 'idle'" name="play" size="sm" />
        <Icon v-else name="refresh" size="sm" />
        {{ singleButtonLabel }}
      </button>

      <template v-else-if="batch.running">
        <button
          type="button"
          class="btn btn-secondary"
          data-testid="provider-batch-stop"
          :disabled="batch.stopping"
          @click="batch.stop()"
        >
          {{
            batch.stopping
              ? t('admin.providers.testDialog.batch.stoppingShort')
              : t('admin.providers.testDialog.batch.stop')
          }}
        </button>
      </template>

      <template v-else>
        <button
          v-if="batch.failedModels.length > 0"
          type="button"
          class="btn btn-secondary"
          data-testid="provider-batch-retry"
          :disabled="isDecisionProvider && !decisionPayload"
          @click="startBatch(batch.failedModels, true)"
        >
          {{ t('admin.providers.testDialog.batch.retry', { count: batch.failedModels.length }) }}
        </button>
        <button
          type="button"
          class="btn btn-primary"
          data-testid="provider-batch-start"
          :disabled="batch.selected.size === 0 || (isDecisionProvider && !decisionPayload)"
          @click="startBatch(selectedBatchModels, false)"
        >
          <Icon name="play" size="sm" />
          {{ t('admin.providers.testDialog.batch.start', { count: batch.selected.size }) }}
        </button>
      </template>
    </footer>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ProviderIcon from '@/components/common/ProviderIcon.vue'
import PlatformIcon from '@/components/common/PlatformIcon.vue'
import Select from '@/components/common/Select.vue'
import TextArea from '@/components/common/TextArea.vue'
import SettingsSegmented from '@/components/common/settings/SettingsSegmented.vue'
import Icon from '@/components/icons/Icon.vue'
import { isCnProviderPlatform } from '@/components/provider/form/providerEndpoints'
import { adminAPI } from '@/api/admin'
import { platformIconClass } from '@/utils/platformColors'
import { resolveProviderBrand } from '@/utils/providerBrand'
import type { Provider } from '@/api/admin/providers.types'
import type { ClaudeModel } from '@/api/models.types'
import DeepSeekSearchFields from './DeepSeekSearchFields.vue'
import ProviderTestBatchPanel from './ProviderTestBatchPanel.vue'
import ProviderTestResultView from './ProviderTestResultView.vue'
import SystemOneTestForm from './SystemOneTestForm.vue'
import type { SystemOneTestPayload, SystemOneTestPreview } from './systemOneTest'
import { systemOneInputKey } from './systemOneTest'
import {
  defaultProviderTestProtocol,
  hasNonToolTestProtocol,
  isDeepSeekToolTestProtocol,
  providerTestProtocolPlan,
  type ProviderTestProtocol,
} from './providerTestProtocols'
import {
  createProviderTestRun,
  executeProviderTest,
  resetProviderTestRun,
  type DeepSeekToolTestInput,
  type ProviderTestRequestBody,
} from './providerTestRun'
import { BATCH_CONCURRENCY_OPTIONS, useProviderBatchTest } from './useProviderBatchTest'

/**
 * ProviderTestModal.vue owns provider connection-test controls, model loading, and single or
 * batch execution. Administrators choose the group, model, output type, or standalone DeepSeek
 * tool parameters, while platform and authentication rules determine which protocol selectors
 * and compact modes are available. Decision providers submit the validated SystemOne form
 * instead of a text prompt.
 *
 * The dialog aborts active requests and invalidates pending local file reads via toolFileReadSeq
 * when visibility or provider identity changes and on unmount. Single output and batch rows have
 * separate state, with a shared busy condition preventing a second interactive start. Opening
 * resets controls before loading the model catalog. Catalog requests themselves have no
 * cancellation or generation check, so their completion is separate from the test lifecycle.
 */

/**
 * props identifies the visible provider dialog; the opening watcher resets controls when
 * visibility or provider identity changes.
 */
const props = defineProps<{
  show: boolean // parent-controlled dialog visibility
  provider: Provider | null // current provider or empty selection
  /** initialGroupId selects the initial membership when it belongs to this provider; other values use the first membership. */
  initialGroupId?: number
}>()

/**
 * emit asks the owning provider page to close the dialog after active requests receive
 * cancellation.
 */
const emit = defineEmits<{
  /**
   * close requests that the parent hide the provider connection-test dialog.
   */
  (e: 'close'): void
}>()

/**
 * The translation function supplies reactive dialog labels, default prompts, and messages
 * passed to both test executors.
 */
const { t } = useI18n()

/**
 * Field identifiers connect the dialog labels to model, protocol, mode, concurrency, and
 * standalone DeepSeek tool controls in its template.
 */
const modelFieldId = 'provider-test-model'
const protocolFieldId = 'provider-test-protocol'
const modeFieldId = 'provider-test-mode'
const concurrencyFieldId = 'provider-test-concurrency'
const ocrPurposeFieldId = 'provider-test-ocr-purpose'
const ttsVoiceFieldId = 'provider-test-tts-voice'
const toolFileFieldId = 'provider-test-tool-file'

/**
 * MAX_TOOL_TEST_FILE_BYTES caps standalone tool test uploads to 10 MiB before base64
 * encoding so administrator probes stay bounded in browser and server memory.
 */
const MAX_TOOL_TEST_FILE_BYTES = 10 * 1024 * 1024

/**
 * testScope and scopeOptions select single output or the batch panel while retaining their
 * separate result state.
 */
const testScope = ref<'single' | 'batch'>('single')
const scopeOptions = computed(() => [
  { value: 'single' as const, label: t('admin.providers.testDialog.scopeSingle') },
  { value: 'batch' as const, label: t('admin.providers.testDialog.scopeBatch') },
])

/**
 * singleRun, singleRunning, and singleController hold one request result and the cancellation
 * handle owned by this dialog.
 */
const singleRun = createProviderTestRun()
const singleRunning = computed(() => singleRun.status === 'connecting')
let singleController: AbortController | null = null

/**
 * batch exposes the reactive worker scheduler; busy combines its running state with the single
 * test state.
 */
const batch = reactive(useProviderBatchTest(t))
const busy = computed(() => singleRunning.value || batch.running)

/**
 * Group choices come from provider memberships. Opening prefers the active list filter,
 * then the first membership; ungrouped providers submit no group override.
 */
const selectedGroupId = ref<number | undefined>()
const groupOptions = computed(() => {
  const groups = props.provider?.groups ?? []
  const ids = props.provider?.group_ids ?? groups.map((group) => group.id)
  return ids.map((id) => ({
    value: id,
    label: groups.find((group) => group.id === id)?.name || `#${id}`,
  }))
})

/**
 * Model choices, selection, loading feedback, and prompt defaults are reset or refreshed when
 * the provider dialog opens.
 */
const availableModels = ref<ClaudeModel[]>([])
const selectedModelId = ref('')
const loadingModels = ref(false)
const testPrompt = ref('')
let lastDefaultPrompt = ''

/**
 * hasProviderBrandIcon selects the available branded icon, with the template using PlatformIcon
 * for platforms without brand artwork.
 */
const hasProviderBrandIcon = computed(() =>
  Boolean(resolveProviderBrand(props.provider?.platform).iconKey),
)

/**
 * Decision state follows the selected SystemOne protocol, which Jev fixes and other providers
 * may choose among their enabled protocols. It selects the SystemOne form and receives its
 * validated payload, including null while the form is invalid.
 */
const isDecisionProvider = computed(() => testProtocol.value === 'systemone')
const decisionPayload = ref<SystemOneTestPayload | null>(null)
const decisionPreview = ref<SystemOneTestPreview>()
const decisionInput = computed(() => systemOneInputKey(decisionPayload.value))

/**
 * updateDecisionForm captures the current validated decision and its browser preview metadata.
 * The preview travels separately from upstream JSON and is copied by each single or batch run
 * when it starts, preserving the selected image for completed Box answers.
 */
function updateDecisionForm(payload: SystemOneTestPayload | null, preview: SystemOneTestPreview) {
  decisionPayload.value = payload
  decisionPreview.value = preview
}

/**
 * Platform predicates control compact testing and native protocol choices without modifying the
 * saved provider credential configuration.
 */
const isOpenAIProvider = computed(() => props.provider?.platform === 'openai')
const isCNProvider = computed(() => isCnProviderPlatform(props.provider?.platform))

/**
 * UploadedToolFile retains an optional administrator file decoded as base64 for standalone
 * DeepSeek tool connection tests.
 */
interface UploadedToolFile {
  name: string // selected filename sent in multipart framing
  mimeType: string // browser-reported or empty MIME type
  base64: string // raw base64-encoded file bytes
}

/**
 * Standalone DeepSeek tool controls hold OCR purpose, TTS voice_id, and optional media
 * file upload state scoped to the active single-endpoint test.
 */
const ocrPurpose = ref<'rich_layout_recognition' | 'text_recognition'>('rich_layout_recognition')
const ttsVoiceId = ref('stella')
const uploadedToolFile = ref<UploadedToolFile | null>(null)
const toolUploadError = ref('')
const readingToolFile = ref(false)
const toolFileInputRef = ref<HTMLInputElement | null>(null)
let toolFileReadSeq = 0
const ocrPurposeOptions = [
  { value: 'rich_layout_recognition' as const, label: 'rich_layout_recognition' },
  { value: 'text_recognition' as const, label: 'text_recognition' },
]

/**
 * Protocol state combines provider endpoint capabilities with an administrator choice used only
 * by the current connection test.
 */
const protocolPlan = computed(() => providerTestProtocolPlan(props.provider))
const testProtocol = ref<ProviderTestProtocol | 'native' | 'all'>('native')
const searchInput = ref<DeepSeekToolTestInput>({})
const searchValid = ref(true)
const searchByImage = computed(
  () =>
    testProtocol.value === 'deepseek_search' && searchInput.value.search_type === 'image_to_image',
)

function updateSearchInput(input: DeepSeekToolTestInput, valid: boolean) {
  if (input.image_url && toolUploadError.value) clearUploadedToolFile()
  searchInput.value = input
  searchValid.value = valid
}

const isDeepSeekToolProtocol = computed(() => isDeepSeekToolTestProtocol(testProtocol.value))
const isToolOnlyPlan = computed(
  () => protocolPlan.value.options.length > 0 && !hasNonToolTestProtocol(protocolPlan.value),
)
const hasDeepSeekToolOptions = computed(() =>
  protocolPlan.value.options.some((item) => isDeepSeekToolTestProtocol(item.value)),
)
const requiresModelSelection = computed(
  () => !isDeepSeekToolProtocol.value && !(testProtocol.value === 'all' && isToolOnlyPlan.value),
)
/**
 * protocolOptions omits model-less standalone DeepSeek tools in batch scope and appends the
 * all-protocol choice only when two or more non-tool CN protocols are available.
 */
const protocolOptions = computed(() => {
  const visiblePlanOptions =
    testScope.value === 'batch'
      ? protocolPlan.value.options.filter((item) => !isDeepSeekToolTestProtocol(item.value))
      : protocolPlan.value.options
  const options: Array<{
    value: typeof testProtocol.value // protocol selector option value
    label: string // protocol selector display label
  }> = visiblePlanOptions.map((item) => ({
    value: item.value,
    label: `${item.label} · ${item.path}`,
  }))
  const visibleNonToolCount = visiblePlanOptions.filter(
    (item) => !isDeepSeekToolTestProtocol(item.value),
  ).length
  // Selectable CN providers with multiple text endpoints can omit a single protocol override
  // so the test endpoint exercises its configured text protocol sequence.
  if (isCNProvider.value && visibleNonToolCount > 1) {
    options.push({ value: 'all', label: t('admin.providers.testDialog.protocolAll') })
  }
  return options
})
/**
 * isProtocolSelectable enables the protocol dropdown only when the provider plan allows
 * switching and the active single-or-batch scope exposes at least two choices.
 */
const isProtocolSelectable = computed(
  () => protocolPlan.value.selectable && protocolOptions.value.length > 1,
)
// A provider or scope change can remove the current choice; reset it before subsequent requests
// use an unsupported protocol selection.
watch(protocolOptions, (options) => {
  if (!options.some((item) => item.value === testProtocol.value)) {
    testProtocol.value =
      options[0]?.value ?? defaultProviderTestProtocol(props.provider, protocolPlan.value)
  }
})
watch(isToolOnlyPlan, (toolOnly) => {
  if (toolOnly && testScope.value !== 'single') {
    testScope.value = 'single'
  }
})

/**
 * Test mode and output type control payload construction, editable prompts, and the
 * corresponding platform-specific selector choices.
 */
const testMode = ref<'default' | 'compact' | 'legacy_compact'>('default')
const testType = ref<'text' | 'image'>('text')

/**
 * isCompactTestMode hides prompt editing when an OpenAI compact test uses its fixed backend
 * payload and Responses endpoint.
 */
const isCompactTestMode = computed(() => isOpenAIProvider.value && testMode.value !== 'default')
watch(testMode, (mode) => {
  if (mode !== 'default' && protocolPlan.value.selectable) testProtocol.value = 'responses'
})
/**
 * OpenAI mode labels distinguish normal tests from compact modes, while protocolHint explains
 * fixed endpoints or compact endpoint selection.
 */
const openAITestModeOptions = computed(() => [
  { value: 'default', label: t('admin.providers.openai.testModeDefault') },
  { value: 'compact', label: t('admin.providers.openai.testModeCompact') },
  { value: 'legacy_compact', label: t('admin.providers.openai.testModeLegacyCompact') },
])
const protocolHint = computed(() => {
  if (isCompactTestMode.value) return t('admin.providers.testDialog.protocolCompact')
  if (protocolOptions.value.length === 0) return ''
  if (!isProtocolSelectable.value) return t('admin.providers.testDialog.protocolFixed')
  if (testProtocol.value === 'all' && hasDeepSeekToolOptions.value && !isToolOnlyPlan.value) {
    return t('admin.providers.testDialog.protocolAllSkipsTools')
  }
  return ''
})

/**
 * concurrencyOptions renders the scheduler-supported worker counts as selectable values and
 * matching numeric labels in the batch controls.
 */
const concurrencyOptions = BATCH_CONCURRENCY_OPTIONS.map((value) => ({
  value,
  label: String(value),
}))

/**
 * requestProtocol omits explicit protocol for image tests, fixed text endpoints, and
 * all-protocol selection, while preserving explicit standalone DeepSeek tool protocols even
 * when a provider enables only one tool endpoint.
 */
const requestProtocol = computed<ProviderTestProtocol | undefined>(() => {
  if (testType.value !== 'text') return undefined
  if (testScope.value === 'single' && isDeepSeekToolTestProtocol(testProtocol.value)) {
    return testProtocol.value
  }
  if (!isProtocolSelectable.value) return undefined
  if (isCompactTestMode.value) return 'responses'
  if (testProtocol.value === 'native' || testProtocol.value === 'all') return undefined
  return testProtocol.value
})

/**
 * imageTestAvailable enables the output-type selector for OpenAI, Gemini, and Grok providers
 * that expose image connection testing.
 */
const imageTestAvailable = computed(() => {
  const platform = props.provider?.platform
  return platform === 'openai' || platform === 'gemini' || platform === 'grok'
})

/**
 * testTypeOptions supplies the translated text and image choices with the corresponding
 * modality icons for the segmented control.
 */
const testTypeOptions = computed(() => [
  {
    value: 'text' as const,
    label: t('admin.providers.testDialog.typeText'),
    icon: 'modalityText' as const,
  },
  {
    value: 'image' as const,
    label: t('admin.providers.testDialog.typeImage'),
    icon: 'modalityImage' as const,
  },
])

/**
 * Prompt visibility, labels, placeholders, and optional file accept rules follow the chosen
 * output type and standalone DeepSeek tool endpoint so the editor describes the active request.
 */
const showPromptInput = computed(
  () =>
    !isCompactTestMode.value &&
    testProtocol.value !== 'deepseek_ocr' &&
    testProtocol.value !== 'deepseek_asr',
)
const toolFileAccept = computed(() =>
  searchByImage.value
    ? '.png,.jpg,.jpeg,.webp,.gif'
    : testProtocol.value === 'deepseek_ocr'
      ? '.png,.jpg,.jpeg,.webp,.pdf'
      : '.wav,.opus,.mp3,.ogg',
)
const toolFileSampleHint = computed(() =>
  searchByImage.value
    ? t('admin.providers.deepseekToolTest.searchSampleHint')
    : testProtocol.value === 'deepseek_ocr'
      ? t('admin.providers.deepseekToolTest.ocrSampleHint')
      : t('admin.providers.deepseekToolTest.asrSampleHint'),
)
const promptInputLabel = computed(() => {
  if (testType.value === 'image') return t('admin.providers.imagePromptLabel')
  if (testProtocol.value === 'deepseek_search') {
    if (searchByImage.value) return t('admin.providers.deepseekToolTest.optionalQuery')
    return t('admin.providers.deepseekToolTest.searchQueryLabel')
  }
  if (testProtocol.value === 'deepseek_fetch') {
    return t('admin.providers.deepseekToolTest.fetchUrlLabel')
  }
  if (testProtocol.value === 'deepseek_tts') {
    return t('admin.providers.deepseekToolTest.ttsTextLabel')
  }
  return t('admin.providers.textPromptLabel')
})
const promptInputPlaceholder = computed(() => {
  if (testType.value === 'image') return t('admin.providers.imagePromptPlaceholder')
  if (testProtocol.value === 'deepseek_search') {
    if (searchByImage.value) return t('admin.providers.deepseekToolTest.imageQueryPlaceholder')
    return t('admin.providers.deepseekToolTest.searchQueryPlaceholder')
  }
  if (testProtocol.value === 'deepseek_fetch') {
    return t('admin.providers.deepseekToolTest.fetchUrlPlaceholder')
  }
  if (testProtocol.value === 'deepseek_tts') {
    return t('admin.providers.deepseekToolTest.ttsTextPlaceholder')
  }
  return t('admin.providers.textPromptPlaceholder')
})

/**
 * bytesToBase64 encodes raw binary upload bytes into standard base64 in bounded chunks so large
 * test media files cannot overflow argument-list limits.
 */
function bytesToBase64(bytes: Uint8Array): string {
  let binary = ''
  const chunkSize = 0x8000
  for (let offset = 0; offset < bytes.length; offset += chunkSize) {
    const slice = bytes.subarray(offset, offset + chunkSize)
    binary += String.fromCharCode(...slice)
  }
  return btoa(binary)
}

/**
 * openToolFilePicker triggers the hidden file input for tool sample replacement.
 */
function openToolFilePicker() {
  toolFileInputRef.value?.click()
}

/**
 * clearUploadedToolFile advances toolFileReadSeq to invalidate any in-flight file read and
 * clears custom tool media alongside upload validation errors. Resetting the underlying
 * input element lets the administrator reselect the same local file path on a subsequent attempt.
 */
function clearUploadedToolFile() {
  toolFileReadSeq++
  readingToolFile.value = false
  uploadedToolFile.value = null
  toolUploadError.value = ''
  if (toolFileInputRef.value) {
    toolFileInputRef.value.value = ''
  }
}

/**
 * handleToolFileChange validates that a selected tool upload is non-empty and at most
 * 10 MiB before decoding its bytes into base64. Empty or oversized files clear the file input
 * immediately and surface a localized error that can be dismissed to restore built-in samples.
 *
 * Asynchronous arrayBuffer reads are guarded by toolFileReadSeq while readingToolFile disables
 * submission until decoding finishes. If the user clears the selection, picks another file,
 * changes protocols, or closes the dialog mid-read, stale completions are discarded without
 * overwriting newer state.
 */
async function handleToolFileChange(event: Event) {
  const input = event.target as HTMLInputElement | null
  const file = input?.files?.[0]
  if (!file) {
    clearUploadedToolFile()
    return
  }
  const seq = ++toolFileReadSeq
  if (file.size === 0) {
    readingToolFile.value = false
    uploadedToolFile.value = null
    toolUploadError.value = t('admin.providers.deepseekToolTest.fileEmpty')
    if (input) input.value = ''
    return
  }
  if (file.size > MAX_TOOL_TEST_FILE_BYTES) {
    readingToolFile.value = false
    uploadedToolFile.value = null
    toolUploadError.value = t('admin.providers.deepseekToolTest.fileTooLarge')
    if (input) input.value = ''
    return
  }
  readingToolFile.value = true
  toolUploadError.value = ''
  try {
    const buffer = await file.arrayBuffer()
    // Drop late arrayBuffer completions when clear, replacement upload, protocol change, or modal close advanced toolFileReadSeq.
    if (seq !== toolFileReadSeq) return
    if (buffer.byteLength === 0) {
      uploadedToolFile.value = null
      toolUploadError.value = t('admin.providers.deepseekToolTest.fileEmpty')
      if (input) input.value = ''
      return
    }
    uploadedToolFile.value = {
      name: file.name,
      mimeType: file.type || '',
      base64: bytesToBase64(new Uint8Array(buffer)),
    }
    toolUploadError.value = ''
  } catch {
    if (seq !== toolFileReadSeq) return
    uploadedToolFile.value = null
    toolUploadError.value = t('admin.providers.deepseekToolTest.fileReadFailed')
    if (input) input.value = ''
  } finally {
    if (seq === toolFileReadSeq) {
      readingToolFile.value = false
    }
  }
}

/**
 * canTestSingle requires an idle dialog, completed file reading, a model when testing
 * model-scoped endpoints, no file validation error, and a valid decision payload for SystemOne.
 */
const canTestSingle = computed(
  () =>
    !busy.value &&
    !readingToolFile.value &&
    (!requiresModelSelection.value || !!selectedModelId.value.trim()) &&
    !toolUploadError.value &&
    (testProtocol.value !== 'deepseek_search' || searchValid.value) &&
    (!isDecisionProvider.value || !!decisionPayload.value),
)

/**
 * singleButtonLabel distinguishes active work, the initial idle run, and a repeat action after
 * a terminal result is available.
 */
const singleButtonLabel = computed(() => {
  if (singleRunning.value) return t('admin.providers.testDialog.running')
  if (singleRun.status === 'idle') return t('admin.providers.startTest')
  return t('admin.providers.testDialog.rerun')
})

/**
 * selectedBatchModels filters selection through catalog order so the batch receives models in
 * their displayed catalog sequence.
 */
const selectedBatchModels = computed(() =>
  batch.models.filter((model) => batch.selected.has(model)),
)

// Cancel test requests before resetting dialog controls; catalog loading then repopulates model
// choices for the opening provider selection.
watch(
  () => [props.show, props.provider?.id] as const,
  async ([open]) => {
    abortAll()
    if (open && props.provider) {
      selectedGroupId.value =
        groupOptions.value.find((group) => group.value === props.initialGroupId)?.value ??
        groupOptions.value[0]?.value
      testScope.value = 'single'
      testPrompt.value = ''
      lastDefaultPrompt = ''
      testMode.value = 'default'
      testType.value = 'text'
      ocrPurpose.value = 'rich_layout_recognition'
      ttsVoiceId.value = 'stella'
      clearUploadedToolFile()
      testProtocol.value = defaultProviderTestProtocol(props.provider, protocolPlan.value)
      updateDefaultPrompt()
      resetProviderTestRun(singleRun)
      batch.reset([])
      await loadAvailableModels()
    }
  },
)

/**
 * resolveDefaultPrompt selects the default text, image, search, fetch, or TTS input matching
 * the currently selected output type and protocol.
 */
function resolveDefaultPrompt(): string {
  if (testType.value === 'image') return t('admin.providers.imagePromptDefault')
  if (testProtocol.value === 'deepseek_search') {
    if (searchByImage.value) return ''
    return t('admin.providers.deepseekToolTest.searchQueryDefault')
  }
  if (testProtocol.value === 'deepseek_fetch') {
    return t('admin.providers.deepseekToolTest.fetchUrlDefault')
  }
  if (testProtocol.value === 'deepseek_tts') {
    return t('admin.providers.deepseekToolTest.ttsTextDefault')
  }
  return t('admin.providers.textPromptDefault')
}

/**
 * updateDefaultPrompt replaces an empty or previously automatic prompt with the current
 * output-type or tool default. A nonempty custom prompt remains intact when model selection or
 * protocol changes.
 */
function updateDefaultPrompt() {
  const nextDefaultPrompt = resolveDefaultPrompt()
  if (!testPrompt.value.trim() || testPrompt.value === lastDefaultPrompt) {
    testPrompt.value = nextDefaultPrompt
    lastDefaultPrompt = nextDefaultPrompt
  }
}
watch([selectedModelId, testType, testProtocol, searchByImage], updateDefaultPrompt)
watch([testProtocol, searchByImage], () => {
  clearUploadedToolFile()
})

watch(testType, (nextType) => {
  if (nextType === 'image') {
    testMode.value = 'default'
  }
})

/**
 * loadAvailableModels fetches the current provider catalog and resets batch selection after
 * settlement. All inference tests start with an empty manual selection.
 */
const loadAvailableModels = async () => {
  if (!props.provider) return

  loadingModels.value = true
  selectedModelId.value = ''
  try {
    const models = await adminAPI.providers.getAvailableModels(props.provider.id)
    availableModels.value = models
  } catch (error) {
    console.error('Failed to load available models:', error)
    // Clearing failed catalog results leaves manual model entry available and prevents the
    // batch panel from offering stale catalog models.
    availableModels.value = []
    selectedModelId.value = ''
  } finally {
    loadingModels.value = false
    batch.reset(availableModels.value.map((model) => model.id))
  }
}

/**
 * buildRequestBody builds one request using the current dialog controls. Decision payloads take
 * precedence for Jev, compact requests suppress prompt text, single-scope DeepSeek tools attach
 * deepseek_tool parameters, and every request carries the selected group profile.
 */
const buildRequestBody = (model: string): ProviderTestRequestBody => {
  if (isDecisionProvider.value && decisionPayload.value) {
    return {
      group_id: selectedGroupId.value,
      model_id: model,
      test_type: 'decision',
      systemone: decisionPayload.value,
      decisionPreview: decisionPreview.value,
    }
  }
  const body: ProviderTestRequestBody = {
    group_id: selectedGroupId.value,
    model_id: model,
    prompt: showPromptInput.value ? testPrompt.value.trim() : '',
    test_type: testType.value,
  }
  if (isOpenAIProvider.value) {
    body.mode = testMode.value
  }
  if (requestProtocol.value) {
    body.protocol = requestProtocol.value
  }
  if (testScope.value !== 'single') return body
  const file = uploadedToolFile.value
  const upload = file
    ? { file_base64: file.base64, file_name: file.name, mime_type: file.mimeType || undefined }
    : undefined
  switch (testProtocol.value) {
    case 'deepseek_search':
      body.deepseek_tool = { ...searchInput.value, ...(searchByImage.value ? upload : undefined) }
      break
    case 'deepseek_ocr':
      body.deepseek_tool = { purpose: ocrPurpose.value, ...upload }
      break
    case 'deepseek_asr':
      body.deepseek_tool = upload
      break
    case 'deepseek_tts':
      body.deepseek_tool = { voice_id: ttsVoiceId.value.trim() || 'stella' }
      break
  }
  return body
}

/**
 * abortAll cancels single and batch test requests and invalidates pending local file reads. It
 * clears the single controller immediately, while batch state cleanup follows asynchronous
 * worker settlement.
 */
const abortAll = () => {
  toolFileReadSeq++
  readingToolFile.value = false
  singleController?.abort()
  singleController = null
  batch.abort()
}

/**
 * handleClose aborts active test requests before notifying the parent to close the dialog. The
 * parent controls visibility, and a later visibility watcher may repeat the cancellation
 * safely.
 */
const handleClose = () => {
  abortAll()
  emit('close')
}

/**
 * startTest begins a single request when a provider is present and canTestSingle holds (either a
 * selected model for model-scoped endpoints or a ready standalone DeepSeek tool selection). It
 * replaces the prior controller and awaits the shared executor, which owns output and terminal
 * status updates.
 */
const startTest = async () => {
  if (!props.provider || !canTestSingle.value) return
  singleController?.abort()
  singleController = new AbortController()
  await executeProviderTest({
    providerId: props.provider.id,
    providerName: props.provider.name,
    body: buildRequestBody(requiresModelSelection.value ? selectedModelId.value : ''),
    run: singleRun,
    signal: singleController.signal,
    t,
  })
}

/**
 * startBatch starts selected targets or retries through the shared batch scheduler. It
 * snapshots target order, rejects busy or invalid decision-form starts, and lets each worker
 * build its request from current controls.
 */
const startBatch = (targets: string[], retry: boolean) => {
  if (!props.provider || busy.value || (isDecisionProvider.value && !decisionPayload.value)) return
  void batch.start({
    targets: [...targets],
    retry,
    providerId: props.provider.id,
    providerName: props.provider.name,
    buildBody: buildRequestBody,
  })
}
// Component teardown cancels test traffic even when the parent removes the dialog without first
// emitting its close event.
onBeforeUnmount(abortAll)
</script>
