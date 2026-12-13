<template>
  <div
    ref="rootRef"
    class="composer-shell canvas-island relative w-[min(600px,calc(100vw-2rem))] max-w-full"
  >
    <Collapse :open="statusLine !== null" unmount-on-hide>
      <div
        v-if="statusLine"
        class="flex h-8 items-center gap-2 border-b border-black/6 px-4 text-xs dark:border-dark-600"
        :class="STATUS_TONE_CLASSES[statusLine.tone]"
        role="status"
        aria-live="polite"
        data-testid="creative-status-line"
      >
        <Icon
          :name="statusLine.icon"
          size="xs"
          class="flex-shrink-0"
          :class="statusLine.tone === 'active' && 'animate-spin'"
          :animate-on-hover="false"
        />
        <span class="whitespace-nowrap font-medium">{{ statusLine.text }}</span>
        <span
          v-if="statusLine.detail"
          class="min-w-0 flex-1 truncate text-gray-500 dark:text-dark-400"
          :title="statusLine.detail"
          >{{ statusLine.detail }}</span
        >
        <span
          v-if="statusLine.elapsed"
          class="ml-auto flex-shrink-0 tabular-nums text-gray-400 dark:text-dark-400"
          >{{ statusLine.elapsed }}</span
        >
        <div
          v-if="statusLine.runId || statusLine.dismissable"
          class="ml-auto flex flex-shrink-0 items-center gap-1.5"
        >
          <button
            v-if="statusLine.runId"
            type="button"
            class="rounded-compact px-1.5 py-0.5 font-medium text-ink-ui transition-colors hover:bg-surface-hover hover:text-ink"
            data-testid="creative-status-inspect"
            @click="emit('inspect-run', statusLine.runId)"
          >
            {{ t('creative.composer.viewRunDetails') }}
          </button>
          <button
            v-if="statusLine.dismissable"
            type="button"
            class="inline-flex h-5 w-5 items-center justify-center rounded-compact text-gray-400 transition-colors hover:bg-surface-hover hover:text-gray-700 dark:text-dark-400 dark:hover:text-white"
            :title="t('creative.composer.dismissStatus')"
            :aria-label="t('creative.composer.dismissStatus')"
            data-testid="creative-status-dismiss"
            @click="dismissStatusLine"
          >
            <Icon name="x" size="xs" :animate-on-hover="false" />
          </button>
        </div>
      </div>
    </Collapse>

    <textarea
      ref="textareaRef"
      v-model="prompt"
      rows="2"
      class="composer-textarea block w-full resize-none bg-transparent px-4 pb-1.5 pt-3.5 text-sm leading-relaxed text-ink outline-none placeholder:text-ink-muted"
      :class="studio.busy.value && 'opacity-60'"
      :placeholder="t('creative.panel.promptPlaceholder')"
      @keydown="onKeydown"
    ></textarea>

    <div class="flex items-center gap-1 px-2 pb-2">
      <span class="relative min-w-0">
        <button
          type="button"
          class="composer-chip"
          :class="openPanel === 'model' && 'composer-chip-active'"
          :title="t('creative.composer.model')"
          :aria-expanded="openPanel === 'model'"
          @click="togglePanel('model', $event)"
        >
          <ModelIcon
            v-if="selectedModelName"
            :model="selectedModelName"
            size="14px"
            class="flex-shrink-0"
          />
          <Icon v-else name="sparkles" size="sm" class="flex-shrink-0" />
          <span class="max-w-32 truncate">{{ modelChipLabel }}</span>
          <Icon
            name="chevronDown"
            size="xs"
            class="flex-shrink-0 opacity-60 transition-transform"
            :class="openPanel === 'model' && 'rotate-180'"
            :animate-on-hover="false"
          />
        </button>
        <MotionTransition name="pop-float">
          <div v-if="openPanel === 'model'" class="chip-popover" :style="popoverStyle">
            <div class="max-h-menu overflow-y-auto">
              <div
                v-if="showModelsEmptyHint"
                class="flex flex-col items-center justify-center gap-2 px-4 py-6 text-center text-sm text-gray-500 dark:text-dark-400"
              >
                <Icon name="inbox" size="lg" class="text-gray-300 dark:text-dark-600" />
                <span>{{ modelsEmptyHintText }}</span>
              </div>
              <button
                v-for="option in studio.models.value"
                :key="creativeOptionKey(option)"
                type="button"
                class="composer-option"
                :class="
                  studio.selectedOptionKey.value === creativeOptionKey(option) &&
                  'composer-option-active'
                "
                @click="selectModel(option)"
              >
                <ModelIcon :model="option.model" size="16px" class="flex-shrink-0" />
                <span class="min-w-0 flex-1">
                  <span class="block truncate text-sm font-medium">{{
                    option.display_name || option.model
                  }}</span>
                  <span
                    class="block truncate text-xs font-normal text-gray-400 dark:text-dark-400"
                    >{{
                      option.display_name && option.display_name !== option.model
                        ? `${option.model} · ${option.group_name}`
                        : option.group_name
                    }}</span
                  >
                </span>
                <Icon
                  v-if="studio.selectedOptionKey.value === creativeOptionKey(option)"
                  name="check"
                  size="sm"
                  class="flex-shrink-0"
                  :animate-on-hover="false"
                />
              </button>
            </div>
          </div>
        </MotionTransition>
      </span>

      <span class="relative min-w-0">
        <button
          type="button"
          class="composer-chip"
          :class="openPanel === 'params' && 'composer-chip-active'"
          :title="t('creative.composer.params')"
          :aria-expanded="openPanel === 'params'"
          @click="togglePanel('params', $event)"
        >
          <Icon name="sliders" size="sm" class="flex-shrink-0" />
          <span class="max-w-40 truncate tabular-nums">{{ paramsChipLabel }}</span>
          <Icon
            name="chevronDown"
            size="xs"
            class="flex-shrink-0 opacity-60 transition-transform"
            :class="openPanel === 'params' && 'rotate-180'"
            :animate-on-hover="false"
          />
        </button>
        <MotionTransition name="pop-float">
          <div v-if="openPanel === 'params'" class="chip-popover" :style="popoverStyle">
            <div class="max-h-[min(70vh,32rem)] space-y-4 overflow-y-auto px-1 py-0.5">
              <div
                v-if="!studio.selectedOption.value"
                class="text-xs text-gray-500 dark:text-dark-400"
              >
                {{ t('creative.composer.selectModelFirst') }}
              </div>
              <div v-if="studio.sizeMode.value === 'custom_dimensions'" class="space-y-2.5">
                <p class="param-label">{{ t('creative.panel.quickDimensions') }}</p>
                <div class="flex flex-wrap gap-1.5">
                  <button
                    v-for="preset in studio.pixelPresetOptions.value"
                    :key="preset"
                    type="button"
                    class="param-chip"
                    :class="studio.imageSize.value === preset && 'param-chip-active'"
                    @click="studio.selectSizePreset(preset)"
                  >
                    <Icon
                      v-if="preset.toLowerCase() === 'auto'"
                      name="sparkles"
                      size="xs"
                      class="opacity-70"
                      aria-hidden="true"
                    />
                    <span
                      v-else
                      class="ratio-preview"
                      :style="pixelRatioPreviewStyle(preset)"
                    ></span>
                    {{
                      preset.toLowerCase() === 'auto'
                        ? t('creative.composer.autoSize')
                        : formatPixelPresetLabel(preset, false)
                    }}
                  </button>
                </div>
                <div
                  class="grid grid-cols-[1fr_auto_1fr] items-end gap-2"
                  data-testid="creative-custom-dimensions"
                >
                  <label class="text-xs font-medium text-gray-500 dark:text-dark-400">
                    {{ t('creative.panel.customWidth') }}
                    <input
                      :value="studio.customWidth.value"
                      type="number"
                      class="input mt-1 tabular-nums"
                      :class="
                        studio.imageSize.value.toLowerCase() !== 'auto' &&
                        !studio.customDimensionValidation.value.valid &&
                        'input-error'
                      "
                      :min="customSpec.min_width"
                      :max="customSpec.max_width"
                      :step="customSpec.step"
                      @input="onCustomWidthInput"
                      @blur="snapCustomInputs"
                    />
                  </label>
                  <button
                    type="button"
                    class="btn-icon-sm mb-0.5 text-gray-500 hover:bg-surface-hover hover:text-ink dark:text-dark-300 dark:hover:text-white"
                    :title="t('creative.panel.swapDimensions')"
                    :aria-label="t('creative.panel.swapDimensions')"
                    @click="studio.swapCustomDimensions()"
                  >
                    <Icon name="swap" size="sm" />
                  </button>
                  <label class="text-xs font-medium text-gray-500 dark:text-dark-400">
                    {{ t('creative.panel.customHeight') }}
                    <input
                      :value="studio.customHeight.value"
                      type="number"
                      class="input mt-1 tabular-nums"
                      :class="
                        studio.imageSize.value.toLowerCase() !== 'auto' &&
                        !studio.customDimensionValidation.value.valid &&
                        'input-error'
                      "
                      :min="customSpec.min_height"
                      :max="customSpec.max_height"
                      :step="customSpec.step"
                      @input="onCustomHeightInput"
                      @blur="snapCustomInputs"
                    />
                  </label>
                </div>
                <p
                  v-if="dimensionValidationMessage"
                  class="text-xs text-red-600 dark:text-red-400"
                  data-testid="creative-dimension-error"
                >
                  {{ dimensionValidationMessage }}
                </p>
                <p
                  v-else-if="studio.imageSize.value.toLowerCase() !== 'auto'"
                  class="text-xs tabular-nums text-gray-400 dark:text-dark-400"
                >
                  {{
                    formatPixelPresetLabel(
                      `${studio.customWidth.value}x${studio.customHeight.value}`,
                      true,
                    )
                  }}
                </p>
              </div>
              <div
                v-else-if="
                  studio.sizeMode.value === 'pixel_presets' &&
                  studio.pixelPresetOptions.value.length
                "
              >
                <p class="param-label">{{ t('creative.panel.imageSize') }}</p>
                <div class="flex flex-wrap gap-1.5">
                  <button
                    v-for="preset in studio.pixelPresetOptions.value"
                    :key="preset"
                    type="button"
                    class="param-chip"
                    :class="studio.imageSize.value === preset && 'param-chip-active'"
                    @click="studio.selectSizePreset(preset)"
                  >
                    <Icon
                      v-if="preset.toLowerCase() === 'auto'"
                      name="sparkles"
                      size="xs"
                      class="opacity-70"
                      aria-hidden="true"
                    />
                    <span
                      v-else
                      class="ratio-preview"
                      :style="pixelRatioPreviewStyle(preset)"
                    ></span>
                    {{
                      preset.toLowerCase() === 'auto'
                        ? t('creative.composer.autoSize')
                        : formatPixelPresetLabel(preset, true)
                    }}
                  </button>
                </div>
              </div>
              <template v-for="group in leadingParamGroups" v-else :key="group.key">
                <div>
                  <p class="param-label">{{ group.label }}</p>
                  <div class="flex flex-wrap gap-1.5">
                    <button
                      v-for="option in group.options"
                      :key="option.value"
                      type="button"
                      class="param-chip"
                      :class="group.value === option.value && 'param-chip-active'"
                      @click="group.select(option.value)"
                    >
                      <Icon
                        :name="option.icon"
                        size="xs"
                        class="flex-shrink-0 opacity-70"
                        :animate-on-hover="false"
                        aria-hidden="true"
                      />
                      {{ option.label }}
                    </button>
                  </div>
                </div>
              </template>
              <div v-if="studio.outputFormatOptions.value.length > 1">
                <p class="param-label">{{ t('creative.panel.outputFormat') }}</p>
                <div class="flex flex-wrap gap-1.5">
                  <button
                    v-for="format in studio.outputFormatOptions.value"
                    :key="format"
                    type="button"
                    class="param-chip"
                    :class="studio.outputFormat.value === format && 'param-chip-active'"
                    @click="studio.outputFormat.value = format"
                  >
                    <Icon
                      :name="resolveOutputFormatIcon(format)"
                      size="xs"
                      class="flex-shrink-0 opacity-70"
                      :animate-on-hover="false"
                      aria-hidden="true"
                    />
                    {{ format.toUpperCase() }}
                  </button>
                </div>
              </div>
              <div v-if="studio.supportsCompression.value">
                <label class="param-label block">
                  {{ t('creative.panel.outputCompression') }}
                  <input
                    :value="studio.outputCompression.value ?? ''"
                    type="number"
                    class="input mt-1 tabular-nums"
                    min="0"
                    max="100"
                    step="1"
                    :placeholder="t('creative.panel.outputCompressionPlaceholder')"
                    @input="onCompressionInput"
                  />
                </label>
              </div>
              <div v-if="studio.outputFormat.value === 'gif'" class="grid grid-cols-2 gap-3">
                <label class="param-label">
                  {{ t('creative.panel.frameCount') }}
                  <input
                    v-model.number="studio.frameCount.value"
                    type="number"
                    class="input mt-1"
                    :min="studio.selectedOption.value?.gif_frame_count?.min ?? 2"
                    :max="studio.selectedOption.value?.gif_frame_count?.max ?? 16"
                    step="1"
                  />
                </label>
                <label class="param-label">
                  {{ t('creative.panel.frameDuration') }}
                  <input
                    v-model.number="studio.frameDurationMS.value"
                    type="number"
                    class="input mt-1"
                    :min="studio.selectedOption.value?.gif_frame_duration_ms?.min ?? 20"
                    :max="studio.selectedOption.value?.gif_frame_duration_ms?.max ?? 2000"
                    step="10"
                  />
                </label>
              </div>
              <div v-if="studio.aspectRatioOptions.value.length">
                <p class="param-label">{{ t('creative.panel.aspectRatio') }}</p>
                <div class="flex flex-wrap gap-1.5">
                  <button
                    v-for="ratio in studio.aspectRatioOptions.value"
                    :key="ratio"
                    type="button"
                    class="param-chip"
                    :class="studio.aspectRatio.value === ratio && 'param-chip-active'"
                    @click="setAspectRatio(ratio)"
                  >
                    <Icon
                      v-if="ratio === 'auto'"
                      name="sparkles"
                      size="xs"
                      class="opacity-70"
                      aria-hidden="true"
                    />
                    <span v-else class="ratio-preview" :style="ratioPreviewStyle(ratio)"></span>
                    {{ ratio === 'auto' ? t('creative.composer.autoRatio') : ratio }}
                  </button>
                </div>
              </div>
              <div v-if="studio.backgroundOptions.value.length">
                <p class="param-label">{{ t('creative.panel.background') }}</p>
                <div class="flex flex-wrap gap-1.5">
                  <button
                    v-for="bg in studio.backgroundOptions.value"
                    :key="bg"
                    type="button"
                    class="param-chip disabled:cursor-not-allowed disabled:opacity-45"
                    :class="studio.background.value === bg && 'param-chip-active'"
                    :disabled="!studio.supportsTransparentBackground.value && bg === 'transparent'"
                    @click="studio.background.value = bg"
                  >
                    <Icon
                      :name="resolveBackgroundIcon(bg)"
                      size="xs"
                      class="flex-shrink-0 opacity-70"
                      :animate-on-hover="false"
                      aria-hidden="true"
                    />
                    {{ t(`creative.backgrounds.${bg}`, bg) }}
                  </button>
                </div>
                <p
                  v-if="
                    !studio.supportsTransparentBackground.value &&
                    studio.backgroundOptions.value.includes('transparent')
                  "
                  class="mt-1.5 text-xs text-gray-400 dark:text-dark-400"
                >
                  {{
                    studio.outputFormat.value === 'gif'
                      ? t('creative.panel.gifOpaqueOnly')
                      : t('creative.panel.jpegOpaqueOnly')
                  }}
                </p>
              </div>
              <template v-for="group in trailingParamGroups" :key="group.key">
                <div>
                  <p class="param-label">{{ group.label }}</p>
                  <div class="flex flex-wrap gap-1.5">
                    <button
                      v-for="option in group.options"
                      :key="option.value"
                      type="button"
                      class="param-chip"
                      :class="group.value === option.value && 'param-chip-active'"
                      @click="group.select(option.value)"
                    >
                      <Icon
                        :name="option.icon"
                        size="xs"
                        class="flex-shrink-0 opacity-70"
                        :animate-on-hover="false"
                        aria-hidden="true"
                      />
                      {{ option.label }}
                    </button>
                  </div>
                </div>
              </template>
            </div>
          </div>
        </MotionTransition>
      </span>

      <span class="relative min-w-0">
        <button
          type="button"
          class="composer-chip"
          :class="openPanel === 'operation' && 'composer-chip-active'"
          :title="t('creative.composer.operation')"
          :aria-expanded="openPanel === 'operation'"
          @click="togglePanel('operation', $event)"
        >
          <Icon :name="OPERATION_ICONS[studio.operation.value]" size="sm" class="flex-shrink-0" />
          <span class="max-w-24 truncate">{{ operationChipLabel }}</span>
          <Icon
            name="chevronDown"
            size="xs"
            class="flex-shrink-0 opacity-60 transition-transform"
            :class="openPanel === 'operation' && 'rotate-180'"
            :animate-on-hover="false"
          />
        </button>
        <MotionTransition name="pop-float">
          <div v-if="openPanel === 'operation'" class="chip-popover" :style="popoverStyle">
            <p
              v-if="!studio.operationOptions.value.length"
              class="px-2.5 py-2 text-xs text-gray-500 dark:text-dark-400"
            >
              {{ t('creative.composer.selectModelFirst') }}
            </p>
            <button
              v-for="op in studio.operationOptions.value"
              :key="op"
              type="button"
              class="composer-option"
              :class="studio.operation.value === op && 'composer-option-active'"
              @click="selectOperation(op)"
            >
              <Icon :name="OPERATION_ICONS[op]" size="sm" class="flex-shrink-0" />
              <span class="min-w-0 flex-1">
                <span class="block text-sm font-medium">{{
                  t(`creative.operations.${op}`, op)
                }}</span>
                <span class="block text-xs font-normal text-gray-400 dark:text-dark-400">{{
                  t(`creative.operationsDesc.${op}`)
                }}</span>
              </span>
              <Icon
                v-if="studio.operation.value === op"
                name="check"
                size="sm"
                class="flex-shrink-0"
                :animate-on-hover="false"
              />
            </button>
          </div>
        </MotionTransition>
      </span>

      <div class="ml-auto flex items-center gap-3">
        <span
          v-if="estimatedCostText !== null"
          class="group relative inline-flex items-center"
          @mouseenter="costTooltipOpen = true"
          @mouseleave="costTooltipOpen = false"
          @focusin="costTooltipOpen = true"
          @focusout="costTooltipOpen = false"
        >
          <i18n-t
            :keypath="estimatedCostKeypath"
            tag="span"
            scope="global"
            class="composer-cost"
            :tabindex="studio.pricingMode.value === 'token' ? 0 : undefined"
            data-testid="creative-composer-cost"
          >
            <template #cost>
              <span class="composer-cost-amount">
                <span class="composer-cost-unit">{{ balanceUnitSymbol }}</span>
                <span>{{ estimatedCostText }}</span>
              </span>
            </template>
          </i18n-t>
          <div
            v-if="studio.pricingMode.value === 'token' && costTooltipOpen"
            role="tooltip"
            class="tooltip-panel pointer-events-none absolute bottom-full right-0 z-tooltip mb-2 w-64 space-y-1 rounded-control p-2.5 text-xs leading-relaxed shadow-lg"
          >
            <p v-if="tokenRatesSummaryText" class="tabular-nums opacity-90">
              {{ tokenRatesSummaryText }}
            </p>
            <p>{{ t('creative.panel.tokenPricingNote') }}</p>
            <p v-if="studio.quality.value === 'auto' || studio.imageSize.value === 'auto'">
              {{ t('creative.panel.tokenAutoNote') }}
            </p>
            <p v-if="studio.outputFormat.value === 'gif'">
              {{ t('creative.panel.tokenGifNote') }}
            </p>
          </div>
        </span>
        <span
          v-else-if="studio.pricingMode.value === 'token'"
          class="composer-cost"
          data-testid="creative-composer-cost-unavailable"
        >
          {{ t('creative.panel.estimateUnavailable') }}
        </span>
        <button
          ref="sendButtonRef"
          type="button"
          class="composer-send"
          :disabled="!studio.canGenerate.value"
          :title="t('creative.composer.send')"
          @click="emit('generate')"
        >
          <Icon
            v-if="studio.busy.value"
            name="loader"
            size="sm"
            class="animate-spin"
            :animate-on-hover="false"
          />
          <Icon v-else name="arrowUp" size="sm" />
        </button>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { onClickOutside, useEventListener } from '@vueuse/core'
import Collapse from '@/components/common/Collapse.vue'
import MotionTransition from '@/components/common/MotionTransition.vue'
import ModelIcon from '@/components/common/ModelIcon.vue'
import Icon from '@/components/icons/Icon.vue'
import type { IconName } from '@/components/icons/registry'
import { useAppStore } from '@/stores/app'
import { useBalanceDisplay } from '@/composables/useBalanceDisplay'
import type { CreativeCanvasGuide, useCreativeStudio } from '@/composables/useCreativeStudio'
import { creativeOptionKey } from '@/composables/useCreativeStudio'
import {
  CREATIVE_RUN_TERMINAL_STATUSES,
  type CreativeModelOption,
  type CreativeOperation,
  type CreativeRun,
} from '@/api/creative'
import {
  DEFAULT_CUSTOM_SIZE_SPEC,
  KNOWN_CREATIVE_DIAGNOSTIC_CODES,
  formatCreativeDiagnosticDetail,
  formatPixelPresetLabel,
  parsePixelDimensions,
  resolveEffectiveDiagnosticCode,
} from '@/utils/creativePricingAndGeometry'
import { formatCreativeRunElapsed } from '@/utils/creativeRunTime'

/**
 * CreativeComposer.vue presents the generation prompt, model choices, and
 * parameter controls shared with useCreativeStudio. The composer writes
 * directly to the supplied reactive studio and emits generation requests for
 * the parent to collect canvas inputs. Parameter popovers are sized and
 * positioned within the composer, with narrow layouts clamped against the
 * viewport.
 *
 * One status line prioritizes explicit errors, active-session failure banners,
 * brief cancellation feedback, missing canvas input, and active task progress.
 * Active tasks are selected from history so another running request remains
 * visible after the most recently submitted task completes. Separate timers
 * control elapsed-time updates and cancellation feedback, and both are cleared
 * when the component unmounts.
 */

/**
 * Studio represents the shared reactive generation controls returned by
 * useCreativeStudio.
 */
type Studio = ReturnType<typeof useCreativeStudio>

/**
 * Props supplies shared studio state and optional missing-input guidance from
 * the canvas.
 */
interface Props {
  /**
   * The parent owns this reactive studio object; the component reads its state
   * and invokes its actions while sharing the same refs.
   */
  studio: Studio
  /**
   * Canvas guidance is displayed after errors and terminal feedback, before
   * ordinary active-task progress in the status line.
   */
  guide?: CreativeCanvasGuide | null
}

/**
 * Emits requests generation after the parent collects current canvas image
 * inputs.
 */
interface Emits {
  /**
   * The generate event asks the parent to collect current canvas inputs and
   * submit a task. This component owns prompt controls while the parent owns
   * source and mask extraction.
   */
  (e: 'generate'): void
  /**
   * The inspect-run event opens the history sidebar expanded to the named
   * failed or result-lost run for detailed diagnosis and prompt editing.
   */
  (e: 'inspect-run', runId: string): void
}

/**
 * props, studio, emit, and t bind shared generation state and translated
 * controls to parent submission events.
 */
const props = withDefaults(defineProps<Props>(), {
  guide: null,
})
const studio = props.studio
const emit = defineEmits<Emits>()
const { t } = useI18n()
/**
 * appStore and balance display helpers provide feature availability and the
 * current account currency presentation.
 */
const appStore = useAppStore()
const { formatBalanceAmount, balanceUnitSymbol, prefixBalanceSymbol } = useBalanceDisplay()

/**
 * formatDisplayCost rounds a dollar amount to up to three decimals (or up to
 * five decimals for positive sub-mill estimates) and trims trailing
 * insignificant zeros using account currency preferences.
 */
function formatDisplayCost(cost: number | null): string | null {
  if (cost === null) return null
  const maxDigits = cost > 0 && cost < 0.001 ? 5 : 3
  const normalized = Number(cost.toFixed(maxDigits))
  let fractionDigits = 0
  while (fractionDigits < maxDigits && Number(normalized.toFixed(fractionDigits)) !== normalized) {
    fractionDigits += 1
  }
  return formatBalanceAmount(normalized, { fractionDigits, withSymbol: false })
}

/**
 * estimatedCostText formats the single live price. A missing rule keeps the
 * amount absent so the composer can show the unavailable message instead.
 */
const estimatedCostText = computed(() => formatDisplayCost(studio.estimatedCost.value))

/**
 * estimatedCostKeypath selects the localized price template matching image,
 * GIF animation, per_request, or token pricing modes.
 */
const estimatedCostKeypath = computed(() => {
  if (studio.pricingMode.value === 'token') return 'creative.panel.estimatedCostToken'
  if (studio.pricingMode.value === 'per_request') return 'creative.panel.estimatedCostPerRun'
  if (studio.outputFormat.value === 'gif') return 'creative.panel.estimatedCostTotal'
  return 'creative.panel.estimatedCost'
})

/**
 * costTooltipOpen and tokenRatesSummaryText control the hover/focus rate detail
 * panel shown when the active model bills by multimodal tokens.
 */
const costTooltipOpen = ref(false)
const tokenRatesSummaryText = computed(() => {
  const pricing = studio.selectedOption.value?.pricing
  if (!pricing || studio.pricingMode.value !== 'token') return ''
  const fmt = (rate?: number) => prefixBalanceSymbol(formatDisplayCost(rate ?? 0) ?? '0')
  return t('creative.panel.tokenRatesSummary', {
    input: fmt(pricing.input_price_per_1m),
    imageInput: fmt(pricing.image_input_price_per_1m ?? pricing.input_price_per_1m),
    imageOutput: fmt(pricing.image_output_price_per_1m ?? pricing.output_price_per_1m),
  })
})

/**
 * customSpec returns normalized non-null bounds for custom_dimensions controls.
 */
const customSpec = computed(() => studio.customSizeSpec.value ?? DEFAULT_CUSTOM_SIZE_SPEC)

/**
 * dimensionValidationMessage maps custom-dimension constraint failures to
 * localized bounds feedback when custom pixel inputs are active.
 */
const dimensionValidationMessage = computed(() => {
  if (
    studio.sizeMode.value !== 'custom_dimensions' ||
    studio.imageSize.value.toLowerCase() === 'auto'
  ) {
    return ''
  }
  const result = studio.customDimensionValidation.value
  if (result.valid || !result.reason) return ''
  const s = result.spec
  switch (result.reason) {
    case 'step_mismatch':
      return t('creative.panel.dimensionBounds.step_mismatch', { step: s.step })
    case 'width_out_of_range':
      return t('creative.panel.dimensionBounds.width_out_of_range', {
        min: s.min_width,
        max: s.max_width,
      })
    case 'height_out_of_range':
      return t('creative.panel.dimensionBounds.height_out_of_range', {
        min: s.min_height,
        max: s.max_height,
      })
    case 'min_pixels': {
      const step = Math.max(1, s.step)
      const square = Math.ceil(Math.sqrt(s.min_pixels) / step) * step
      return t('creative.panel.dimensionBounds.min_pixels', {
        min: s.min_pixels.toLocaleString(),
        square,
      })
    }
    case 'max_pixels':
      return t('creative.panel.dimensionBounds.max_pixels', {
        max: s.max_pixels.toLocaleString(),
      })
    case 'aspect_ratio':
      return t('creative.panel.dimensionBounds.aspect_ratio', { max: s.max_aspect_ratio })
    default:
      return t('creative.panel.dimensionBounds.invalid_number')
  }
})

/**
 * TEXTAREA_MAX_HEIGHT and TERMINAL_STATUS_VISIBLE_MS bound prompt expansion
 * and temporary cancellation feedback.
 */
const TEXTAREA_MAX_HEIGHT = 160
const TERMINAL_STATUS_VISIBLE_MS = 5000

/**
 * OPERATION_ICONS maps each generation operation to the icon displayed on its
 * selector chip.
 */
const OPERATION_ICONS: Record<CreativeOperation, IconName> = {
  generate: 'sparkles',
  edit: 'modalityImage',
  inpaint: 'brush',
}

/**
 * rootRef, textareaRef, and sendButtonRef connect popover positioning, prompt
 * focus, and parent submission animation to mounted elements.
 */
const rootRef = ref<HTMLDivElement | null>(null)
const textareaRef = ref<HTMLTextAreaElement | null>(null)
const sendButtonRef = ref<HTMLButtonElement | null>(null)
/**
 * openPanel allows one model, parameter, or operation popover at a time and
 * closes on outside interaction.
 */
const openPanel = ref<'model' | 'params' | 'operation' | null>(null)
/**
 * popoverStyle and panelAnchor keep the active popover inside the composer as
 * window dimensions change.
 */
const popoverStyle = ref<{
  left: string // chip-relative CSS pixel offset
  width: string // horizontal dimension pixels
}>({ left: '0px', width: '' })
let panelAnchor: HTMLElement | null = null

/**
 * Close the active panel and clear its positioning anchor together so
 * subsequent resize events do not reposition a dismissed popover.
 */
onClickOutside(rootRef, () => {
  openPanel.value = null
  panelAnchor = null
})

/**
 * prompt proxies the studio prompt so text entry and parent example selection
 * share the same value.
 */
const prompt = computed({
  get: () => studio.prompt.value,
  set: (value: string) => {
    studio.prompt.value = value
  },
})

/**
 * StatusTone selects the visual treatment of the composer status message.
 */
type StatusTone = 'active' | 'danger' | 'muted' | 'guide'

/**
 * StatusLine describes the prioritized composer message. tone, icon, and text
 * define its main display; detail and elapsed supply additional context only
 * for status paths that provide them.
 */
interface StatusLine {
  tone: StatusTone // status text treatment
  icon: IconName // status indicator icon
  text: string // primary status message
  detail?: string // optional supporting status text
  elapsed?: string // optional formatted elapsed time
  runId?: string // optional failed run identifier for detail inspection
  dismissable?: boolean // true when user can manually dismiss this message
}

/**
 * STATUS_TONE_CLASSES assigns text colors to active work, failures, muted
 * results, and canvas guidance messages.
 */
const STATUS_TONE_CLASSES: Record<StatusTone, string> = {
  active: 'text-primary-700 dark:text-primary-500',
  danger: 'text-red-600 dark:text-red-400',
  muted: 'text-gray-600 dark:text-dark-300',
  guide: 'text-gray-700 dark:text-dark-100',
}

/**
 * cancelledStatusVisible and terminalStatusTimer briefly show cancelled feedback
 * while failed and result_lost runs persist until dismissed by the user.
 */
const cancelledStatusVisible = ref(false)
let terminalStatusTimer: ReturnType<typeof setTimeout> | null = null
/**
 * now and clockTimer update elapsed text once per second while history still
 * contains an active task.
 */
const now = ref(Date.now())
let clockTimer: ReturnType<typeof setInterval> | null = null

/**
 * activeRun finds the first nonterminal history task so concurrent work remains
 * visible after the current task completes.
 */
const activeRun = computed(
  () =>
    studio.runHistory.value.find((run) => !CREATIVE_RUN_TERMINAL_STATUSES.includes(run.status)) ??
    null,
)

/**
 * diagnosticTitle resolves the localized error category heading for a failed or
 * expired creative run.
 */
function diagnosticTitle(run: CreativeRun): string {
  const code = resolveEffectiveDiagnosticCode(run.error_code, run.error_message, run.status)
  if (code && KNOWN_CREATIVE_DIAGNOSTIC_CODES.has(code)) {
    return t(`creative.diagnostics.codes.${code}.title`)
  }
  return t(`creative.status.${run.status}`, run.status)
}

/**
 * statusLine prioritizes client errors, active submissions, active-session run
 * failures, brief cancellation notices, and canvas input guidance.
 */
const statusLine = computed<StatusLine | null>(() => {
  if (studio.error.value) {
    return {
      tone: 'danger',
      icon: 'exclamationCircle',
      text: studio.error.value,
      dismissable: true,
    }
  }
  if (studio.busy.value) {
    return {
      tone: 'active',
      icon: 'loader',
      text: t('creative.status.submitting'),
    }
  }
  const failed = studio.bannerFailedRun.value
  if (failed) {
    const code = resolveEffectiveDiagnosticCode(
      failed.error_code,
      failed.error_message,
      failed.status,
    )
    const detail = formatCreativeDiagnosticDetail(code, failed.error_message)
    return {
      tone: 'danger',
      icon: 'exclamationCircle',
      text: diagnosticTitle(failed),
      detail: detail || undefined,
      runId: failed.id,
      dismissable: true,
    }
  }
  const current = studio.currentRun.value
  if (current && current.status === 'cancelled' && cancelledStatusVisible.value) {
    return {
      tone: 'muted',
      icon: 'ban',
      text: t('creative.status.cancelled'),
      detail: current.error_message,
    }
  }
  if (props.guide) {
    return { tone: 'guide', icon: 'infoCircle', text: t(`creative.canvas.${props.guide}Hint`) }
  }
  if (studio.polling.value && activeRun.value) {
    const status = activeRun.value.status
    return {
      tone: 'active',
      icon: 'loader',
      text: t(`creative.status.${status}`),
      detail: activeRun.value.model,
      elapsed: formatCreativeRunElapsed(activeRun.value, now.value),
    }
  }
  return null
})

/**
 * dismissStatusLine clears either the transient submission error or the
 * active-session failure banner shown in the status bar.
 */
function dismissStatusLine(): void {
  if (studio.error.value) {
    studio.error.value = ''
    return
  }
  if (studio.bannerFailedRun.value) {
    studio.dismissRunFailure(studio.bannerFailedRun.value.id)
  }
}

/**
 * Keep brief visibility timing only for cancelled runs while letting failed and
 * result_lost runs persist until manual dismissal.
 */
watch(
  () => studio.currentRun.value?.status,
  (status, previous) => {
    if (!status || status === previous) return
    if (terminalStatusTimer) clearTimeout(terminalStatusTimer)
    terminalStatusTimer = null
    cancelledStatusVisible.value = status === 'cancelled'
    if (cancelledStatusVisible.value) {
      terminalStatusTimer = setTimeout(() => {
        cancelledStatusVisible.value = false
      }, TERMINAL_STATUS_VISIBLE_MS)
    }
  },
)

/**
 * Start one elapsed clock while an active history task exists and stop it after
 * the last active task leaves the list.
 */
watch(
  activeRun,
  (run) => {
    if (run && !clockTimer) {
      now.value = Date.now()
      clockTimer = setInterval(() => {
        now.value = Date.now()
      }, 1000)
    } else if (!run && clockTimer) {
      clearInterval(clockTimer)
      clockTimer = null
    }
  },
  { immediate: true },
)

/**
 * Clear both display timers when the composer unmounts so hidden component
 * state stops receiving terminal-feedback and elapsed-clock updates.
 */
onBeforeUnmount(() => {
  if (terminalStatusTimer) clearTimeout(terminalStatusTimer)
  if (clockTimer) clearInterval(clockTimer)
})

/**
 * showModelsEmptyHint and modelsEmptyHintText distinguish a completed empty
 * catalog from an administrator-disabled creative feature.
 */
const showModelsEmptyHint = computed(
  () => !studio.loadingModels.value && studio.models.value.length === 0,
)

const modelsEmptyHintText = computed(() =>
  appStore.cachedPublicSettings?.creative_enabled === false
    ? t('creative.panel.studioDisabled')
    : t('creative.panel.noModelsAvailable'),
)

/**
 * selectedModelName and modelChipLabel supply the current model identity or the
 * prompt to select a model.
 */
const selectedModelName = computed(() => studio.selectedOption.value?.model ?? null)

const modelChipLabel = computed(() => {
  const option = studio.selectedOption.value
  return option ? option.display_name || option.model : t('creative.composer.selectModel')
})

/**
 * paramsChipLabel combines active geometry and quality values into the compact
 * parameter selector label according to the model's size_mode.
 */
const paramsChipLabel = computed(() => {
  const parts: string[] = []
  if (studio.sizeMode.value === 'custom_dimensions' || studio.sizeMode.value === 'pixel_presets') {
    if (studio.imageSize.value) {
      parts.push(
        studio.imageSize.value.toLowerCase() === 'auto'
          ? t('creative.composer.autoSize')
          : formatPixelPresetLabel(studio.imageSize.value, false),
      )
    }
  } else {
    if (studio.imageSizeOptions.value.length && studio.imageSize.value)
      parts.push(studio.imageSize.value)
    if (studio.aspectRatioOptions.value.length && studio.aspectRatio.value) {
      parts.push(
        studio.aspectRatio.value === 'auto'
          ? t('creative.composer.autoRatio')
          : studio.aspectRatio.value,
      )
    }
  }
  if (studio.qualityOptions.value.length && studio.quality.value) {
    parts.push(t(`creative.qualities.${studio.quality.value}`, studio.quality.value))
  }
  return parts.length ? parts.join(' · ') : t('creative.composer.params')
})

/**
 * operationChipLabel translates the current operation with its raw value
 * available when a translation is absent.
 */
const operationChipLabel = computed(() =>
  t(`creative.operations.${studio.operation.value}`, studio.operation.value),
)

/**
 * ParamGroup connects one model parameter to its value, available options, and
 * select callback. The composer filters groups with empty options and uses
 * select to update the matching studio field.
 */
interface ParamGroup {
  key: string // parameter group identifier
  label: string // displayed parameter label
  value: string // current parameter value
  options: Array<{
    value: string // current parameter value
    label: string // displayed parameter label
    icon: IconName // leading semantic icon displayed on the option chip
  }> // available parameter choices
  /**
   * select writes a chosen string value to the corresponding shared studio
   * parameter.
   */
  select: (value: string) => void
}

/**
 * Parameter icon lookup tables map normalized parameter values to semantic
 * leading icons so every popover option chip maintains visual parity with
 * dimension and aspect-ratio chips.
 */
const RESOLUTION_TIER_ICONS: Record<string, IconName> = {
  '512': 'minimize',
  '1k': 'modalityImage',
  '2k': 'layers',
  '4k': 'sparkles',
  '8k': 'crown',
}

const OUTPUT_FORMAT_ICONS: Record<string, IconName> = {
  png: 'layers',
  jpeg: 'modalityImage',
  jpg: 'modalityImage',
  webp: 'globe',
  gif: 'play',
}

const BACKGROUND_OPTION_ICONS: Record<string, IconName> = {
  auto: 'sparkles',
  transparent: 'selection',
  opaque: 'square',
}

const QUALITY_OPTION_ICONS: Record<string, IconName> = {
  auto: 'sparkles',
  low: 'bolt',
  standard: 'modalityImage',
  medium: 'modalityImage',
  high: 'badge',
  hd: 'badge',
  xhigh: 'fire',
  max: 'crown',
}

const COMPLEXITY_OPTION_ICONS: Record<string, IconName> = {
  low: 'bolt',
  medium: 'layers',
  high: 'cpu',
}

const STYLE_OPTION_ICONS: Record<string, IconName> = {
  vivid: 'creative',
  natural: 'sun',
}

const FIDELITY_OPTION_ICONS: Record<string, IconName> = {
  low: 'modalityImage',
  high: 'eye',
}

const THINKING_OPTION_ICONS: Record<string, IconName> = {
  none: 'ban',
  minimal: 'bolt',
  low: 'lightbulb',
  medium: 'brain',
  high: 'cpu',
  xhigh: 'fire',
  max: 'crown',
}

/**
 * resolveResolutionTierIcon selects the icon representing a resolution tier chip.
 */
function resolveResolutionTierIcon(size: string): IconName {
  return RESOLUTION_TIER_ICONS[size.trim().toLowerCase()] ?? 'modalityImage'
}

/**
 * resolveOutputFormatIcon selects the icon representing an image output format chip.
 */
function resolveOutputFormatIcon(format: string): IconName {
  return OUTPUT_FORMAT_ICONS[format.trim().toLowerCase()] ?? 'modalityImage'
}

/**
 * resolveBackgroundIcon selects the icon representing a background mode chip.
 */
function resolveBackgroundIcon(background: string): IconName {
  return BACKGROUND_OPTION_ICONS[background.trim().toLowerCase()] ?? 'square'
}

/**
 * leadingParamGroups supplies image size before aspect ratio, hiding the group
 * when the selected model has no size choices.
 */
const leadingParamGroups = computed<ParamGroup[]>(() => {
  if (studio.sizeMode.value !== 'resolution_and_aspect' || !studio.imageSizeOptions.value.length) {
    return []
  }
  return [
    {
      key: 'size',
      label: t('creative.panel.imageSize'),
      value: studio.imageSize.value,
      options: studio.imageSizeOptions.value.map((size) => ({
        value: size,
        label: size,
        icon: resolveResolutionTierIcon(size),
      })),
      select: (value) => {
        studio.imageSize.value = value
      },
    },
  ]
})

/**
 * trailingParamGroups supplies supported quality, complexity, style, reference
 * fidelity, and thinking choices and omits empty choice lists.
 */
const trailingParamGroups = computed<ParamGroup[]>(() => {
  const groups: ParamGroup[] = [
    {
      key: 'quality',
      label: t('creative.panel.quality'),
      value: studio.quality.value,
      options: studio.qualityOptions.value.map((option) => ({
        value: option,
        label: t(`creative.qualities.${option}`, option),
        icon: QUALITY_OPTION_ICONS[option.trim().toLowerCase()] ?? 'sliders',
      })),
      select: (value) => {
        studio.quality.value = value
      },
    },
    {
      key: 'complexity',
      label: t('creative.panel.complexity'),
      value: studio.complexity.value,
      options: studio.complexityOptions.value.map((option) => ({
        value: option,
        label: t(`creative.complexities.${option}`, option),
        icon: COMPLEXITY_OPTION_ICONS[option.trim().toLowerCase()] ?? 'sliders',
      })),
      select: (value) => {
        studio.complexity.value = value
      },
    },
    {
      key: 'style',
      label: t('creative.panel.style'),
      value: studio.style.value,
      options: studio.styleOptions.value.map((option) => ({
        value: option,
        label: t(`creative.styles.${option}`, option),
        icon: STYLE_OPTION_ICONS[option.trim().toLowerCase()] ?? 'brush',
      })),
      select: (value) => {
        studio.style.value = value
      },
    },
    {
      key: 'inputFidelity',
      label: t('creative.panel.inputFidelity'),
      value: studio.inputFidelity.value,
      options: studio.inputFidelityOptions.value.map((option) => ({
        value: option,
        label: t(`creative.inputFidelities.${option}`, option),
        icon: FIDELITY_OPTION_ICONS[option.trim().toLowerCase()] ?? 'eye',
      })),
      select: (value) => {
        studio.inputFidelity.value = value
      },
    },
    {
      key: 'thinkingLevel',
      label: t('creative.panel.thinkingLevel'),
      value: studio.thinkingLevel.value,
      options: studio.thinkingLevelOptions.value.map((option) => ({
        value: option,
        label: t(`creative.thinkingLevels.${option}`, option),
        icon: THINKING_OPTION_ICONS[option.trim().toLowerCase()] ?? 'brain',
      })),
      select: (value) => {
        studio.thinkingLevel.value = value
      },
    },
  ]
  return groups.filter((group) => group.options.length > 0)
})

/**
 * onCustomWidthInput updates customWidth from user typing without snapping until blur.
 */
function onCustomWidthInput(event: Event): void {
  const raw = Number((event.target as HTMLInputElement).value)
  if (Number.isFinite(raw)) {
    studio.setCustomDimensions(raw, studio.customHeight.value, false)
  }
}

/**
 * onCustomHeightInput updates customHeight from user typing without snapping until blur.
 */
function onCustomHeightInput(event: Event): void {
  const raw = Number((event.target as HTMLInputElement).value)
  if (Number.isFinite(raw)) {
    studio.setCustomDimensions(studio.customWidth.value, raw, false)
  }
}

/**
 * snapCustomInputs rounds customWidth and customHeight to the model's pixel step
 * multiple when focus leaves a custom dimension input.
 */
function snapCustomInputs(): void {
  if (studio.imageSize.value.toLowerCase() === 'auto') return
  studio.setCustomDimensions(studio.customWidth.value, studio.customHeight.value, true)
}

/**
 * onCompressionInput updates outputCompression as a nullable integer 0..100,
 * treating an empty input string as omitted model default compression.
 */
function onCompressionInput(event: Event): void {
  const rawText = (event.target as HTMLInputElement).value.trim()
  if (!rawText) {
    studio.outputCompression.value = null
    return
  }
  const parsed = Number(rawText)
  if (Number.isFinite(parsed)) {
    studio.outputCompression.value = Math.min(100, Math.max(0, Math.round(parsed)))
  }
}

/**
 * pixelRatioPreviewStyle computes preview box proportions from a WIDTHxHEIGHT
 * preset string.
 */
function pixelRatioPreviewStyle(preset: string): {
  width: string // horizontal dimension pixels
  height: string // vertical dimension pixels
} {
  const parsed = parsePixelDimensions(preset)
  if (!parsed) return { width: '14px', height: '14px' }
  return ratioPreviewStyle(`${parsed.width}:${parsed.height}`)
}

/**
 * togglePanel opens or closes one parameter panel and records its chip anchor.
 * Opening computes its current layout immediately; closing clears the anchor
 * used by later window resize events.
 */
function togglePanel(panel: 'model' | 'params' | 'operation', event: MouseEvent): void {
  openPanel.value = openPanel.value === panel ? null : panel
  panelAnchor = openPanel.value ? (event.currentTarget as HTMLElement) : null
  if (panelAnchor) layoutPopover(panelAnchor)
}

/**
 * layoutPopover sizes and positions the active popover within the composer. Its
 * width respects the composer and viewport limits; the computed left offset is
 * relative to the chip wrapper that owns absolute positioning.
 */
function layoutPopover(anchor: HTMLElement | null): void {
  const root = rootRef.value
  const chipSpan = anchor?.parentElement
  if (!root || !chipSpan) return
  const rootWidth = root.clientWidth
  /**
   * Keep popover width within the composer and viewport allowance.
   */
  const width = Math.min(320, rootWidth, window.innerWidth - 56)
  const chipOffset = chipSpan.offsetLeft
  const left = Math.min(Math.max(chipOffset, 0), Math.max(rootWidth - width, 0))
  /**
   * Convert the clamped composer-space position to the chip wrapper's local
   * offset, including negative offsets when right-edge chips need leftward
   * placement.
   */
  popoverStyle.value = { left: `${left - chipOffset}px`, width: `${width}px` }
}

useEventListener(window, 'resize', () => layoutPopover(panelAnchor))

/**
 * selectModel applies the selected group-model option and closes the model
 * panel.
 */
function selectModel(option: CreativeModelOption): void {
  studio.selectOption(creativeOptionKey(option))
  openPanel.value = null
}

/**
 * selectOperation stores the requested generation operation and closes the
 * operation panel.
 */
function selectOperation(op: CreativeOperation): void {
  studio.operation.value = op
  openPanel.value = null
}

/**
 * setAspectRatio writes the selected ratio into the shared studio form.
 */
function setAspectRatio(ratio: string): void {
  studio.aspectRatio.value = ratio
}

/**
 * ratioPreviewStyle converts ratio text into bounded pixel dimensions for its
 * icon. Nonnumeric and zero parts use one, the smaller side targets fourteen
 * pixels, and each resulting side is capped at twenty-two pixels.
 */
function ratioPreviewStyle(ratio: string): {
  width: string // horizontal dimension pixels
  height: string // vertical dimension pixels
} {
  const [w, h] = ratio.split(':').map((part) => Number(part) || 1)
  const base = 14
  /**
   * Scale the shorter ratio side to the preview baseline.
   */
  const scale = base / Math.min(w, h)
  /**
   * Cap each preview dimension to fit the ratio chip.
   */
  const width = Math.min(22, Math.round(w * scale))
  const height = Math.min(22, Math.round(h * scale))
  return { width: `${width}px`, height: `${height}px` }
}

/**
 * onKeydown emits generation for Ctrl or Command plus Enter when submission is
 * available. The shortcut prevents its default action; ordinary Enter remains
 * available for prompt line breaks.
 */
function onKeydown(event: KeyboardEvent): void {
  if ((event.ctrlKey || event.metaKey) && event.key === 'Enter') {
    event.preventDefault()
    if (studio.canGenerate.value) emit('generate')
  }
}

/**
 * autosize measures the prompt textarea after clearing its previous explicit
 * height. It caps the resulting height at the configured maximum, leaving
 * overflow handling to the existing textarea styling.
 */
function autosize(): void {
  const el = textareaRef.value
  if (!el) return
  el.style.height = 'auto'
  el.style.height = `${Math.min(el.scrollHeight, TEXTAREA_MAX_HEIGHT)}px`
}

/**
 * Measure after Vue has updated textarea content so reused history prompts
 * resize from their newly rendered value, just like manual input.
 */
watch([prompt, textareaRef], autosize, { flush: 'post' })

/**
 * fillPrompt replaces the shared prompt and schedules focus at its end. A
 * missing textarea still receives the prompt value, while a mounted textarea is
 * focused on the next animation frame.
 */
function fillPrompt(text: string): void {
  prompt.value = text
  const el = textareaRef.value
  if (!el) return
  requestAnimationFrame(() => {
    el.focus()
    el.setSelectionRange(text.length, text.length)
  })
}

defineExpose({ sendButtonRef, fillPrompt })
</script>

<style scoped>
/* The composer combines dialog and control radius tokens for its outer shell, matching the larger floating input shape documented by the UI conventions. */
.composer-shell {
  --composer-radius: calc(var(--radius-dialog) + var(--radius-control));
  border-radius: var(--composer-radius);
}

.composer-textarea {
  max-height: 160px;
  overflow-y: auto;
}

/* Pill radius (16px at h-8) sits concentrically inside the 24px composer shell with 8px bottom-row padding and matches the circular send button. */
.composer-chip {
  @apply inline-flex h-8 min-w-0 max-w-full items-center gap-1.5 rounded-full px-3 text-xs font-medium text-gray-600 transition-colors;
  @apply hover:bg-surface-hover hover:text-gray-900;
  @apply dark:text-dark-100 dark:hover:text-white;
}

.composer-chip-active {
  @apply bg-surface-hover text-ink hover:bg-surface-strong hover:text-ink;
  @apply dark:bg-surface-strong dark:text-white dark:hover:bg-surface-strong dark:hover:text-white;
}

/* Outer surface radius (12px) minus 6px padding aligns concentrically with 6px rounded-compact option rows; initial dimensions are replaced by layoutPopover when opened. */
.chip-popover {
  @apply absolute bottom-full left-0 z-30 mb-2 w-[min(320px,calc(100vw-3.5rem))] overflow-hidden rounded-surface border border-black/8 bg-surface p-1.5 shadow-lg;
  @apply dark:border-dark-600;
}

.composer-option {
  @apply flex w-full items-center gap-2.5 rounded-compact px-2.5 py-2 text-left text-ink-ui transition-colors duration-fast;
  @apply hover:bg-surface-hover hover:text-ink;
}

.composer-option-active {
  @apply font-medium text-primary-700 hover:bg-surface-hover hover:text-primary-700;
  @apply dark:text-primary-500 dark:hover:text-primary-500;
}

.param-label {
  @apply mb-2 text-xs font-medium text-gray-500 dark:text-dark-400;
}

.param-chip {
  @apply inline-flex items-center gap-1.5 rounded-control border border-gray-200 px-2.5 py-1.5 text-xs text-gray-600 transition-colors;
  @apply hover:border-gray-300 hover:text-gray-900;
  @apply dark:border-dark-600 dark:text-dark-100 dark:hover:border-dark-500 dark:hover:text-white;
}

.param-chip-active {
  @apply border-black/30 bg-surface font-medium text-ink hover:border-black/30 hover:text-ink;
  @apply dark:border-dark-400 dark:text-white dark:hover:border-dark-400 dark:hover:text-white;
}

/* ratioPreviewStyle supplies bounded inline dimensions so each chip can show its aspect ratio while retaining this shared border treatment. */
.ratio-preview {
  @apply inline-block flex-shrink-0 rounded-compact border-[1.5px] border-current opacity-70;
}

.composer-cost {
  @apply inline-flex items-baseline gap-1 whitespace-nowrap text-xs text-gray-400 max-sm:hidden;
  @apply dark:text-dark-400;
}

.composer-cost-amount {
  @apply inline-flex items-baseline gap-0.5 text-sm font-medium tabular-nums text-gray-700;
  @apply dark:text-dark-100;
}

/* Account currency symbols can be emoji; reduced size and opacity keep their visual weight close to the adjacent amount. */
.composer-cost-unit {
  @apply text-xs opacity-70;
}

.composer-send {
  @apply inline-flex h-9 w-9 flex-shrink-0 items-center justify-center rounded-full bg-primary-600 text-white transition-colors hover:bg-primary-700;
  @apply disabled:cursor-not-allowed disabled:bg-surface-strong disabled:text-gray-400;
  @apply dark:disabled:text-dark-500;
}
</style>
