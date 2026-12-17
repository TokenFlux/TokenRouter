import rules from '../../../../../backend/internal/creative/testdata/token_rules.json'
import { defineComponent, h, nextTick, ref } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

/**
 * CreativeStudio.adaptiveAndDiagnostics.spec.ts verifies vendor-adaptive parameter
 * controls, token pricing display, persistent composer failure banners,
 * output recovery, and structured history diagnostics. Scenarios exercise
 * model switching across custom_dimensions, pixel_presets, and
 * resolution_and_aspect modes alongside parameter restoration from failed cards.
 */

/**
 * refreshUser captures auth-store profile refresh calls triggered after task
 * submission and active-run status transitions.
 */
const { refreshUser } = vi.hoisted(() => ({ refreshUser: vi.fn() }))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ refreshUser }),
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ cachedPublicSettings: null }),
}))

vi.mock('@/composables/useBalanceDisplay', () => ({
  useBalanceDisplay: () => ({
    formatBalanceAmount: (value: number | null | undefined) => String(value ?? ''),
    balanceUnitSymbol: '$',
    prefixBalanceSymbol: (amountText: string) => `$${amountText}`,
  }),
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({ copyToClipboard: vi.fn() }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) =>
        params ? `${key}:${JSON.stringify(params)}` : key,
    }),
  }
})

vi.mock('@/api/creative', () => ({
  CREATIVE_RUN_TERMINAL_STATUSES: ['succeeded', 'failed', 'cancelled', 'result_lost'],
  getCreativeModels: vi.fn(),
  getCreativeCapabilities: vi.fn(),
  getCreativeActiveRuns: vi.fn(),
  createCreativeRun: vi.fn(),
  getCreativeRuns: vi.fn(),
  getCreativeRun: vi.fn(),
  getCreativeRunOutputContent: vi.fn(),
  ackCreativeRunOutput: vi.fn(),
}))

vi.mock('@/utils/creativeLocalStore', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/utils/creativeLocalStore')>()
  return {
    ...actual,
    saveAsset: vi.fn().mockResolvedValue({}),
    deleteAsset: vi.fn().mockResolvedValue(undefined),
    listAssets: vi.fn().mockResolvedValue([]),
    loadAsset: vi.fn().mockResolvedValue(null),
    loadSetting: vi.fn().mockResolvedValue(null),
    saveSetting: vi.fn().mockResolvedValue(undefined),
    saveRunParams: vi.fn().mockResolvedValue(undefined),
    loadRunParamsMap: vi.fn().mockResolvedValue(new Map()),
    clearAll: vi.fn().mockResolvedValue(undefined),
  }
})

import * as creativeApi from '@/api/creative'
import type { CreativeModelOption, CreativeRun } from '@/api/creative'
import { outputAssetKey, type LocalRunParams } from '@/utils/creativeLocalStore'
import { creativeOptionKey, useCreativeStudio } from '@/composables/useCreativeStudio'
import CreativeComposer from '@/components/creative/CreativeComposer.vue'
import CreativeRunHistory from '@/components/creative/CreativeRunHistory.vue'

/**
 * mockedApi, GPT_IMAGE_26, GPT_IMAGE_25, DALLE_3, and GEMINI_BANANA supply typed
 * API stubs and representative catalog fixtures across all three image size modes.
 */
const mockedApi = vi.mocked(creativeApi)

const GPT_IMAGE_26: CreativeModelOption = {
  group_id: '88',
  group_name: 'ChatGPT Image (Azure)',
  model: 'gpt-image-2.6',
  display_name: 'GPT Image 2.6',
  operations: ['generate', 'edit', 'inpaint'],
  size_mode: 'custom_dimensions',
  pixel_sizes: ['auto', '1024x1024', '1536x1024'],
  custom_size: {
    allow_auto: true,
    step: 16,
    min_width: 480,
    max_width: 3840,
    min_height: 480,
    max_height: 3840,
    min_pixels: 655360,
    max_pixels: 8294400,
    max_aspect_ratio: 3,
  },
  image_sizes: [],
  aspect_ratios: [],
  qualities: ['auto', 'low', 'medium', 'high'],
  complexities: ['low', 'medium', 'high'],
  output_formats: ['png', 'jpeg', 'webp', 'gif'],
  supports_output_compression: true,
  background_options: ['auto', 'transparent', 'opaque'],
  pricing: {
    pricing_mode: 'token',
    token_estimation: rules['gpt-image-2.6'],
    input_price_per_1m: 5,
    output_price_per_1m: 40,
    image_input_price_per_1m: 8,
    image_output_price_per_1m: 30,
  },
  price_1k: 0,
  price_2k: 0,
  price_4k: 0,
}

const GPT_IMAGE_25: CreativeModelOption = {
  group_id: '88',
  group_name: 'ChatGPT Image (Azure)',
  model: 'gpt-image-2.5',
  display_name: 'GPT Image 2.5',
  operations: ['generate', 'edit', 'inpaint'],
  size_mode: 'custom_dimensions',
  pixel_sizes: ['auto', '1024x1024', '1536x1024'],
  custom_size: {
    allow_auto: true,
    step: 16,
    min_width: 480,
    max_width: 3840,
    min_height: 480,
    max_height: 3840,
    min_pixels: 655360,
    max_pixels: 8294400,
    max_aspect_ratio: 3,
  },
  image_sizes: [],
  aspect_ratios: [],
  qualities: ['auto', 'low', 'medium', 'high'],
  output_formats: ['png', 'jpeg', 'webp'],
  supports_output_compression: true,
  background_options: ['auto', 'transparent', 'opaque'],
  pricing: {
    pricing_mode: 'token',
    token_estimation: rules['gpt-image-2.5'],
    input_price_per_1m: 5,
    output_price_per_1m: 40,
    image_input_price_per_1m: 8,
    image_output_price_per_1m: 30,
  },
  price_1k: 0,
  price_2k: 0,
  price_4k: 0,
}

const DALLE_3: CreativeModelOption = {
  group_id: '69',
  group_name: 'OpenAI Legacy',
  model: 'dall-e-3',
  display_name: 'DALL-E 3',
  operations: ['generate'],
  size_mode: 'pixel_presets',
  pixel_sizes: ['1024x1024', '1792x1024', '1024x1792'],
  image_sizes: [],
  aspect_ratios: [],
  qualities: ['standard', 'hd'],
  styles: ['vivid', 'natural'],
  output_formats: ['png'],
  background_options: [],
  pricing: {
    pricing_mode: 'image',
    unit_price: 0.04,
    image_prices: { '1024x1024': 0.04, '1792x1024': 0.08, '1024x1792': 0.08 },
  },
  price_1k: 0.04,
  price_2k: 0.08,
  price_4k: 0.08,
}

const GEMINI_BANANA: CreativeModelOption = {
  group_id: '67',
  group_name: 'Google Image',
  model: 'gemini-nano-banana-2.1',
  display_name: 'Nano Banana 2.1',
  operations: ['generate', 'edit'],
  size_mode: 'resolution_and_aspect',
  image_sizes: ['1K', '2K', '4K'],
  aspect_ratios: ['1:1', '16:9', '4:3'],
  qualities: [],
  output_formats: ['png'],
  thinking_levels: ['minimal', 'medium', 'high'],
  default_thinking_level: 'medium',
  pricing: {
    pricing_mode: 'image',
    unit_price: 0.04,
    image_prices: { '512': 0.02, '1K': 0.04, '2K': 0.08, '4K': 0.16 },
  },
  price_512: 0.02,
  price_1k: 0.04,
  price_2k: 0.08,
  price_4k: 0.16,
}

describe('Creative Studio adaptive parameters, token pricing, and diagnostics', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    vi.useFakeTimers()
    localStorage.clear()
    refreshUser.mockResolvedValue(undefined)
    mockedApi.getCreativeModels.mockResolvedValue([
      structuredClone(GPT_IMAGE_26),
      GPT_IMAGE_25,
      DALLE_3,
      GEMINI_BANANA,
    ])
    mockedApi.getCreativeCapabilities.mockResolvedValue({
      max_prompt_chars: 8000,
      max_asset_bytes: 33554432,
      max_total_input_bytes: 67108864,
      max_mask_bytes: 4194304,
      allowed_mime_types: ['image/png', 'image/jpeg', 'image/webp'],
    })
    mockedApi.createCreativeRun.mockResolvedValue({
      id: 'crun_token_1',
      status: 'queued',
      operation: 'generate',
      model: 'gpt-image-2.5',
      group_id: '88',
      pricing_mode: 'token',
      requested_output_count: 1,
      outputs: [],
    })
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
    vi.clearAllMocks()
  })

  /**
   * Automatic size and quality share one estimate while submission retains the
   * original controls. An unsupported version replaces the amount with a
   * refresh hint instead of silently displaying an outdated estimate.
   */
  it('keeps automatic controls on the wire and suppresses an unsupported estimate', async () => {
    let studio!: ReturnType<typeof useCreativeStudio>
    const wrapper = mount(
      defineComponent({
        setup() {
          studio = useCreativeStudio()
          return () => h(CreativeComposer, { studio })
        },
      }),
      { global: { stubs: { Icon: true, ModelIcon: true, 'i18n-t': true } } },
    )
    try {
      await studio.loadModels()
      studio.selectOption(creativeOptionKey(GPT_IMAGE_26))
      studio.prompt.value = 'A red mug'
      studio.quality.value = 'auto'
      studio.imageSize.value = 'auto'
      await nextTick()
      expect(studio.estimatedCost.value).toBeCloseTo(0.04363, 8)
      const price = wrapper.get('[data-testid="creative-composer-cost"]')
      price.element.parentElement!.dispatchEvent(new Event('mouseenter'))
      await nextTick()
      expect(wrapper.text()).toContain('creative.panel.tokenAutoNote')
      expect(wrapper.text()).toContain('creative.panel.tokenPricingNote')
      expect(await studio.createRun({ sourceBlobs: [], maskBlob: null })).toBe(true)
      const form = mockedApi.createCreativeRun.mock.calls[0]![0]
      expect(form.get('image_size')).toBe('auto')
      expect(form.get('quality')).toBe('auto')
      expect(form.has('width')).toBe(false)
      studio.selectedOption.value!.pricing!.token_estimation = {
        ...rules['gpt-image-2.6'],
        version: 99,
      }
      await nextTick()
      expect(wrapper.get('[data-testid="creative-composer-cost-unavailable"]').text()).toContain(
        'creative.panel.estimateUnavailable',
      )
    } finally {
      wrapper.unmount()
    }
  })

  /**
   * Switching across GPT Image 2.5, DALL-E 3, and Gemini Nano Banana 2.1 changes
   * geometry mode, supported formats, styles, and default thinking effort. The
   * composable must prune incompatible options, correct JPEG + transparent
   * background conflicts, and submit custom width/height and compression fields.
   */
  it('adapts geometry, format compression, style, and thinking defaults across vendor models', async () => {
    let studio!: ReturnType<typeof useCreativeStudio>
    const wrapper = mount(
      defineComponent({
        setup() {
          studio = useCreativeStudio()
          return () => h('div')
        },
      }),
    )

    try {
      await studio.loadModels()
      studio.selectOption(creativeOptionKey(GPT_IMAGE_25))
      expect(studio.sizeMode.value).toBe('custom_dimensions')
      expect(studio.pricingMode.value).toBe('token')
      expect(studio.imageSize.value).toBe('auto')
      expect(studio.aspectRatio.value).toBe('')

      studio.setCustomDimensions(1530, 1024, true)
      expect(studio.customWidth.value).toBe(1536)
      expect(studio.imageSize.value).toBe('1536x1024')

      studio.background.value = 'transparent'
      studio.outputFormat.value = 'jpeg'
      await nextTick()
      expect(studio.background.value).toBe('auto')

      studio.outputCompression.value = 82
      studio.prompt.value = 'architectural courtyard'
      const accepted = await studio.createRun({ sourceBlobs: [], maskBlob: null })
      expect(accepted).toBe(true)

      const form = mockedApi.createCreativeRun.mock.calls[0]![0]
      expect(form.get('width')).toBe('1536')
      expect(form.get('height')).toBe('1024')
      expect(form.get('image_size')).toBe('1536x1024')
      expect(form.get('aspect_ratio')).toBeNull()
      expect(form.get('output_format')).toBe('jpeg')
      expect(form.get('output_compression')).toBe('82')

      // Switch to DALL-E 3: compression and custom dimensions clear, vivid style applies.
      studio.selectOption(creativeOptionKey(DALLE_3))
      expect(studio.sizeMode.value).toBe('pixel_presets')
      expect(studio.imageSize.value).toBe('1024x1024')
      expect(studio.outputFormat.value).toBe('png')
      expect(studio.outputCompression.value).toBeNull()
      expect(studio.style.value).toBe('vivid')

      // Switch to Gemini Nano Banana 2.1: catalog default_thinking_level ("medium") applies.
      studio.selectOption(creativeOptionKey(GEMINI_BANANA))
      expect(studio.sizeMode.value).toBe('resolution_and_aspect')
      expect(studio.style.value).toBe('')
      expect(studio.thinkingLevel.value).toBe('medium')

      // Switch to GPT Image 2.6: complexity defaults to high, GIF resets transparent background,
      // and complexity clears when switching back to GPT Image 2.5.
      studio.selectOption(creativeOptionKey(GPT_IMAGE_26))
      expect(studio.complexity.value).toBe('high')
      studio.background.value = 'transparent'
      studio.outputFormat.value = 'gif'
      await nextTick()
      expect(studio.supportsTransparentBackground.value).toBe(false)
      expect(studio.background.value).toBe('auto')

      studio.background.value = 'transparent'
      expect(studio.canGenerate.value).toBe(false)
      expect(await studio.createRun({ sourceBlobs: [], maskBlob: null })).toBe(false)
      expect(studio.error.value).toBe('creative.panel.gifOpaqueOnly')

      studio.runParamsMap.value = new Map([
        [
          'crun_failed_gif_transparent',
          {
            runId: 'crun_failed_gif_transparent',
            createdAt: Date.now(),
            optionKey: creativeOptionKey(GPT_IMAGE_26),
            groupName: GPT_IMAGE_26.group_name,
            operation: 'generate',
            prompt: 'looping mascot',
            imageSize: '1024x1024',
            aspectRatio: '',
            customWidth: 1024,
            customHeight: 1024,
            outputFormat: 'gif',
            outputCompression: null,
            frameCount: 5,
            frameDurationMS: 200,
            quality: 'auto',
            complexity: 'high',
            background: 'transparent',
            style: '',
            inputFidelity: '',
            thinkingLevel: '',
            referenceCount: 0,
          },
        ],
      ])
      expect(studio.applyRunParams('crun_failed_gif_transparent')).toBe(true)
      expect(studio.outputFormat.value).toBe('gif')
      expect(studio.background.value).toBe('auto')

      studio.selectOption(creativeOptionKey(GPT_IMAGE_25))
      expect(studio.complexity.value).toBe('')
    } finally {
      wrapper.unmount()
    }
  })

  /**
   * Animated GIF output does not accept transparent backgrounds on OpenAI image
   * endpoints. Selecting GIF in CreativeComposer must disable the Transparent
   * chip and render the GIF-specific explanation beneath the background options.
   */
  it('disables transparent background chip and shows GIF notice when GIF format is active', async () => {
    let studio!: ReturnType<typeof useCreativeStudio>
    const wrapper = mount(
      defineComponent({
        setup() {
          studio = useCreativeStudio()
          return () => h(CreativeComposer, { studio })
        },
      }),
      {
        global: {
          plugins: [createPinia()],
          stubs: { Icon: true, ModelIcon: true, 'i18n-t': true },
        },
      },
    )

    try {
      await studio.loadModels()
      studio.selectOption(creativeOptionKey(GPT_IMAGE_26))
      studio.outputFormat.value = 'gif'
      await nextTick()

      const chips = wrapper.findAll('button.composer-chip')
      await chips[1]!.trigger('click')
      await nextTick()

      const transparentChip = wrapper
        .findAll('button.param-chip')
        .find((button) => button.text().includes('creative.backgrounds.transparent'))
      expect(transparentChip).toBeDefined()
      expect((transparentChip!.element as HTMLButtonElement).disabled).toBe(true)
      expect(wrapper.text()).toContain('creative.panel.gifOpaqueOnly')
    } finally {
      wrapper.unmount()
    }
  })

  /**
   * Failed runs previously vanished from the composer status bar after five
   * seconds. Failed banners must remain visible across elapsed timers, emit
   * inspect-run for history navigation, and disappear only on manual dismissal.
   */
  it('keeps failed run diagnostic banner visible past 5 seconds until dismissed and emits inspect-run', async () => {
    let studio!: ReturnType<typeof useCreativeStudio>
    const inspectSpy = vi.fn()
    const wrapper = mount(
      defineComponent({
        setup() {
          studio = useCreativeStudio()
          return () =>
            h(CreativeComposer, {
              studio,
              onInspectRun: inspectSpy,
            })
        },
      }),
      {
        global: {
          plugins: [createPinia()],
          stubs: { Icon: true, ModelIcon: true, 'i18n-t': true },
        },
      },
    )

    try {
      await studio.loadModels()
      studio.selectOption(creativeOptionKey(GPT_IMAGE_25))
      const failedRun: CreativeRun = {
        id: 'crun_policy_blocked',
        status: 'failed',
        operation: 'generate',
        model: 'gpt-image-2.5',
        group_id: '88',
        requested_output_count: 1,
        error_code: 'CONTENT_POLICY_BLOCKED',
        error_message: 'Request blocked by upstream safety moderation.',
        outputs: [],
      }
      studio.currentRun.value = failedRun
      studio.runHistory.value = [failedRun]
      await flushPromises()
      await nextTick()

      // Advance well past the former 5-second auto-hide timeout.
      vi.advanceTimersByTime(12_000)
      await nextTick()

      const statusLine = wrapper.get('[data-testid="creative-status-line"]')
      expect(statusLine.text()).toContain('creative.diagnostics.codes.CONTENT_POLICY_BLOCKED.title')
      expect(statusLine.text()).toContain('Request blocked by upstream safety moderation.')

      await wrapper.get('[data-testid="creative-status-inspect"]').trigger('click')
      expect(inspectSpy).toHaveBeenCalledWith('crun_policy_blocked')

      await wrapper.get('[data-testid="creative-status-dismiss"]').trigger('click')
      await nextTick()
      expect(wrapper.find('[data-testid="creative-status-line"]').exists()).toBe(false)
    } finally {
      wrapper.unmount()
    }
  })

  /**
   * Opening Creative Studio when runHistory contains older failed or result_lost
   * tasks must not surface a stale failure banner above the composer. Active
   * session failures must dismiss in one click and render uniform param-chip controls.
   */
  it('ignores historical failures on initial load, dismisses session failures in one click, and uses uniform param-chip buttons', async () => {
    const oldExpiredRun: CreativeRun = {
      id: 'crun_old_expired',
      status: 'result_lost',
      operation: 'generate',
      model: 'gpt-image-2.5',
      group_id: '88',
      requested_output_count: 1,
      error_code: 'RESULT_EXPIRED',
      error_message: 'transient output expired before client acknowledgment',
      outputs: [],
    }
    const oldFailedRun: CreativeRun = {
      id: 'crun_old_failed',
      status: 'failed',
      operation: 'generate',
      model: 'gpt-image-2.5',
      group_id: '88',
      requested_output_count: 1,
      error_code: 'UPSTREAM_UNAVAILABLE',
      error_message:
        'The upstream image service is temporarily unavailable. Held quota has been released.',
      outputs: [],
    }
    const activeRun: CreativeRun = {
      id: 'crun_live_1',
      status: 'running',
      operation: 'generate',
      model: 'gpt-image-2.5',
      group_id: '88',
      requested_output_count: 1,
      outputs: [],
    }

    mockedApi.getCreativeRuns.mockResolvedValueOnce({
      items: [activeRun, oldExpiredRun, oldFailedRun],
      total: 3,
      page: 1,
      page_size: 20,
      pages: 1,
    })
    mockedApi.getCreativeActiveRuns.mockResolvedValueOnce({
      items: [activeRun],
      has_more: false,
    })

    let studio!: ReturnType<typeof useCreativeStudio>
    const wrapper = mount(
      defineComponent({
        setup() {
          studio = useCreativeStudio()
          return () => h(CreativeComposer, { studio })
        },
      }),
      {
        global: {
          plugins: [createPinia()],
          stubs: { Icon: true, ModelIcon: true, 'i18n-t': true },
        },
      },
    )

    try {
      await studio.loadModels()
      studio.selectOption(creativeOptionKey(GPT_IMAGE_25))
      await studio.refreshHistory()
      await flushPromises()
      await nextTick()

      // Active run progress shows, while historical failures remain silent.
      expect(studio.bannerFailedRun.value).toBeNull()
      expect(wrapper.get('[data-testid="creative-status-line"]').text()).toContain(
        'creative.status.running',
      )

      // Active run transitions to failed on the next poll.
      const newlyFailedRun: CreativeRun = {
        ...activeRun,
        status: 'failed',
        error_code: 'CONTENT_POLICY_BLOCKED',
        error_message:
          'Request was blocked by the model safety policy. Adjust sensitive descriptions or reference images and try again.',
      }
      mockedApi.getCreativeRuns.mockResolvedValueOnce({
        items: [newlyFailedRun, oldExpiredRun, oldFailedRun],
        total: 3,
        page: 1,
        page_size: 20,
        pages: 1,
      })
      mockedApi.getCreativeActiveRuns.mockResolvedValueOnce({
        items: [],
        has_more: false,
      })
      await studio.refreshHistory()
      await flushPromises()
      await nextTick()

      const banner = wrapper.get('[data-testid="creative-status-line"]')
      expect(banner.text()).toContain('creative.diagnostics.codes.CONTENT_POLICY_BLOCKED.title')
      // Generic server fallback English text is suppressed in favor of localized title.
      expect(banner.text()).not.toContain('Request was blocked by the model safety policy')

      // One click closes the banner completely without revealing oldExpiredRun or oldFailedRun.
      await wrapper.get('[data-testid="creative-status-dismiss"]').trigger('click')
      await nextTick()
      expect(wrapper.find('[data-testid="creative-status-line"]').exists()).toBe(false)

      // Open the parameter popover and verify concentric shell classes plus leading icons on every param-chip.
      const chips = wrapper.findAll('button.composer-chip')
      await chips[1]!.trigger('click')
      await nextTick()
      expect(wrapper.find('.segmented').exists()).toBe(false)
      expect(wrapper.find('.chip-popover').exists()).toBe(true)
      const paramButtons = wrapper.findAll('button.param-chip')
      const paramChips = paramButtons.map((btn) => btn.text())
      expect(paramChips).toContain('PNG')
      expect(paramChips).toContain('JPEG')
      expect(paramChips).toContain('WEBP')
      for (const btn of paramButtons) {
        expect(btn.find('icon-stub').exists() || btn.find('.ratio-preview').exists()).toBe(true)
      }
      expect(paramChips.some((text) => text.includes('creative.complexities.'))).toBe(false)

      // Switch to GPT Image 2.6 and confirm complexity option chips render and update studio.complexity.
      studio.selectOption(creativeOptionKey(GPT_IMAGE_26))
      await nextTick()
      const chips26 = wrapper.findAll('button.param-chip')
      const chipLabels26 = chips26.map((btn) => btn.text())
      expect(chipLabels26.some((text) => text.includes('creative.complexities.low'))).toBe(true)
      expect(chipLabels26.some((text) => text.includes('creative.complexities.medium'))).toBe(true)
      expect(chipLabels26.some((text) => text.includes('creative.complexities.high'))).toBe(true)
      const mediumComplexityBtn = chips26.find((btn) =>
        btn.text().includes('creative.complexities.medium'),
      )
      await mediumComplexityBtn!.trigger('click')
      expect(studio.complexity.value).toBe('medium')
    } finally {
      wrapper.unmount()
    }
  })

  /**
   * Failed history entries carry categorized error codes, sanitized upstream
   * text, and observed multimodal token usage. Expanding a failed row must
   * render the diagnostic card and token summary. The fallback label requires
   * explicit provenance and the reuse button still restores the original inputs.
   */
  it('renders structured failure diagnostic card, token usage, and one-click parameter reuse in history', async () => {
    const failedRun: CreativeRun = {
      id: 'crun_diag_1',
      status: 'failed',
      operation: 'generate',
      model: 'gpt-image-2.5',
      group_id: '88',
      pricing_mode: 'token',
      requested_output_count: 1,
      image_size: '1536x1024',
      output_format: 'webp',
      error_code: 'MODEL_NO_IMAGE_RETURNED',
      error_message: 'Model returned a text explanation without image data.',
      usage: {
        input_tokens: 84,
        output_tokens: 140,
      },
      outputs: [],
    }
    const savedParams: LocalRunParams = {
      runId: failedRun.id,
      optionKey: '88::gpt-image-2.5',
      groupName: 'ChatGPT Image (Azure)',
      operation: 'generate',
      prompt: 'draw something',
      imageSize: '1536x1024',
      aspectRatio: '',
      outputFormat: 'webp',
      outputCompression: 85,
      quality: 'high',
      background: 'auto',
      thinkingLevel: '',
      referenceCount: 0,
      createdAt: 1,
    }
    const applyRunParams = vi.fn(() => true)
    const mockStudio = {
      runHistory: ref([failedRun]),
      currentRun: ref(failedRun),
      loadingHistory: ref(false),
      outputAssetMap: ref(new Map()),
      runParamsMap: ref(new Map([[failedRun.id, savedParams]])),
      refreshHistory: vi.fn(),
      importOutputToCanvas: vi.fn(),
      applyRunParams,
    }

    const wrapper = mount(CreativeRunHistory, {
      props: { studio: mockStudio as unknown as ReturnType<typeof useCreativeStudio> },
      global: { stubs: { Icon: true } },
    })

    try {
      ;(wrapper.vm as unknown as { openRun: (id: string) => void }).openRun(failedRun.id)
      await nextTick()

      const card = wrapper.get('[data-testid="creative-run-diagnostic"]')
      expect(card.text()).toContain('creative.diagnostics.codes.MODEL_NO_IMAGE_RETURNED.title')
      expect(card.text()).toContain('Model returned a text explanation without image data.')
      expect(card.text()).toContain('creative.diagnostics.codes.MODEL_NO_IMAGE_RETURNED.hint')

      expect(wrapper.get('[data-testid="creative-run-token-usage"]').text()).toContain(
        'creative.result.tokenUsage',
      )

      expect(wrapper.text()).not.toContain('creative.result.estimatedUsage')
      mockStudio.runHistory.value[0]!.usage_source = 'estimated'
      await nextTick()
      expect(wrapper.get('[data-testid="creative-run-token-usage"]').text()).toContain(
        'creative.result.estimatedUsage',
      )
      const tags = wrapper.findAll('.history-param-tag').map((el) => el.text())
      expect(tags.some((text) => text.includes('WEBP'))).toBe(true)
      expect(tags.some((text) => text.includes('85%'))).toBe(true)

      await wrapper.get('[data-testid="creative-diagnostic-reuse"]').trigger('click')
      expect(applyRunParams).toHaveBeenCalledWith(failedRun.id)
    } finally {
      wrapper.unmount()
    }
  })

  /**
   * Hold a download and its acknowledgement separately. A failed sibling must
   * stay missing while the retrying output advances from loading to preview.
   */
  it('shows download feedback per output until the local image is available', async () => {
    const run: CreativeRun = {
      id: 'crun_downloading',
      status: 'succeeded',
      operation: 'generate',
      model: 'gpt-image-2.5',
      group_id: '88',
      requested_output_count: 2,
      outputs: [
        { output_index: 0, status: 'succeeded' },
        { output_index: 1, status: 'succeeded' },
      ],
    }
    const download = Promise.withResolvers<Blob>()
    const ack = Promise.withResolvers<void>()
    mockedApi.getCreativeRuns.mockResolvedValueOnce({ items: [run], total: 1 })
    mockedApi.getCreativeActiveRuns.mockResolvedValueOnce({ items: [], has_more: false })
    mockedApi.getCreativeRunOutputContent
      .mockRejectedValueOnce({ status: 404 })
      .mockImplementationOnce(() => download.promise)
    mockedApi.ackCreativeRunOutput.mockImplementationOnce(() => ack.promise)
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.stubGlobal(
      'URL',
      class extends URL {
        static createObjectURL = () => 'blob:preview'
        static revokeObjectURL = vi.fn()
      },
    )

    let studio!: ReturnType<typeof useCreativeStudio>
    const wrapper = mount(
      defineComponent({
        setup() {
          studio = useCreativeStudio()
          return () => h(CreativeRunHistory, { studio, open: true })
        },
      }),
      { global: { stubs: { Icon: true } } },
    )
    try {
      studio.missingOutputKeys.value.add(outputAssetKey(run.id, 1))
      const refresh = studio.refreshHistory()
      await flushPromises()
      await wrapper.get('.run-status').trigger('click')
      const [missing, pending] = wrapper.findAll('.history-output')
      expect(missing.text()).toBe('creative.result.missing')
      expect(pending.get('[role="status"]').text()).toBe('creative.result.downloading')
      expect(pending.find('.animate-spin').exists()).toBe(true)
      expect(pending.find('button').exists()).toBe(false)

      const onProgress = mockedApi.getCreativeRunOutputContent.mock.calls[1][3]!
      onProgress({ loaded: 1 })
      await nextTick()
      expect(pending.find('[role="progressbar"]').exists()).toBe(false)
      onProgress({ loaded: 2, total: 5 })
      await nextTick()
      const progress = pending.get('[role="progressbar"]')
      const arc = progress.get('svg.animate-spin circle[stroke-dasharray]')
      expect(progress.attributes('aria-valuenow')).toBe('40')
      expect(arc.attributes('stroke-dashoffset')).toBe('60')
      expect(progress.get('span').text()).toBe('40%')
      expect(progress.get('span').element.closest('.animate-spin')).toBeNull()
      expect(missing.text()).toBe('creative.result.missing')
      onProgress({ loaded: 4, total: 5 })
      await nextTick()
      expect(progress.attributes('aria-valuenow')).toBe('80')
      expect(arc.attributes('stroke-dashoffset')).toBe('20')
      expect(progress.get('span').text()).toBe('80%')

      download.resolve(new Blob(['image'], { type: 'image/png' }))
      await flushPromises()
      expect(mockedApi.ackCreativeRunOutput).toHaveBeenCalledTimes(1)
      expect(pending.find('[role="status"]').exists()).toBe(false)
      expect(pending.find('[role="progressbar"]').exists()).toBe(false)
      expect(pending.get('img').attributes('src')).toBe('blob:preview')
      expect(pending.find('button[aria-label="creative.history.download"]').exists()).toBe(true)
      ack.resolve()
      await refresh
    } finally {
      wrapper.unmount()
      vi.unstubAllGlobals()
    }
  })

  /**
   * Post-generation result_lost runs keep outputs[0].status === 'succeeded' in
   * server metadata to record billable provider work. When local IndexedDB has
   * no cached Blob for that output, history must render the RESULT_EXPIRED
   * diagnostic card rather than a broken missing-asset placeholder.
   */
  it('renders RESULT_EXPIRED diagnostic card for result_lost runs whose succeeded output has no local asset', async () => {
    const expiredRun: CreativeRun = {
      id: 'crun_expired_post_gen',
      status: 'result_lost',
      operation: 'generate',
      model: 'gpt-image-2.5',
      group_id: '88',
      requested_output_count: 1,
      image_size: 'auto',
      error_code: 'DELIVERY_LOST',
      error_message: 'transient result expired or worker lost before client acknowledgment',
      outputs: [
        {
          output_index: 0,
          status: 'succeeded',
          mime_type: 'image/png',
        },
      ],
    }
    const savedParams = {
      runId: expiredRun.id,
      groupId: '88',
      groupName: 'ChatGPT Image',
      model: 'gpt-image-2.5',
      operation: 'generate' as const,
      prompt: 'misty pine valley',
      imageSize: 'auto',
      aspectRatio: '',
      outputFormat: 'png',
      outputCompression: null,
      quality: 'auto',
      background: 'auto',
      thinkingLevel: '',
      referenceCount: 0,
      createdAt: 1,
    }
    const applyRunParams = vi.fn(() => true)
    const mockStudio = {
      runHistory: ref([expiredRun]),
      currentRun: ref(expiredRun),
      loadingHistory: ref(false),
      outputAssetMap: ref(new Map()),
      runParamsMap: ref(new Map([[expiredRun.id, savedParams]])),
      refreshHistory: vi.fn(),
      importOutputToCanvas: vi.fn(),
      applyRunParams,
    }

    const wrapper = mount(CreativeRunHistory, {
      props: { studio: mockStudio as unknown as ReturnType<typeof useCreativeStudio> },
      global: { stubs: { Icon: true } },
    })

    try {
      ;(wrapper.vm as unknown as { openRun: (id: string) => void }).openRun(expiredRun.id)
      await nextTick()

      const card = wrapper.get('[data-testid="creative-run-diagnostic"]')
      expect(card.text()).toContain('creative.diagnostics.codes.RESULT_EXPIRED.title')
      expect(card.text()).toContain('creative.diagnostics.codes.RESULT_EXPIRED.hint')
      expect(wrapper.find('[data-testid="creative-run-diagnostic-message"]').exists()).toBe(false)

      await wrapper.get('[data-testid="creative-diagnostic-reuse"]').trigger('click')
      expect(applyRunParams).toHaveBeenCalledWith(expiredRun.id)
    } finally {
      wrapper.unmount()
    }
  })
})
