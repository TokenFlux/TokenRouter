import { describe, expect, it } from 'vitest'
import samples from '../../../../backend/internal/billing/pricing/testdata/token_estimates.json'
import rules from '../../../../backend/internal/billing/pricing/testdata/token_rules.json'
import type { CreativeModelOption } from '@/api/creative'
import {
  classifyImageBillingTier,
  estimateCreativeCostUSD,
  estimateCreativeTokenBuckets,
  formatCreativeDiagnosticDetail,
  formatDimensionRatioBadge,
  formatPixelPresetLabel,
  parsePixelDimensions,
  resolveEffectiveDiagnosticCode,
  resolveEffectivePricingMode,
  resolveEffectiveSizeMode,
  resolvePixelPresetChoices,
  snapDimensionToStep,
  validateCustomDimensions,
} from '@/utils/creativePricingAndGeometry'

/**
 * creativePricingAndGeometry.spec.ts verifies model geometry resolution, custom
 * dimension snapping and bounds validation, and unit or multimodal token cost
 * estimation. Fixtures cover OpenAI custom_dimensions and pixel_presets models
 * alongside Gemini resolution_and_aspect models so client-side validation and
 * live price previews remain aligned with backend admission and hold rules.
 */

/**
 * makeTokenModel constructs a GPT Image 2.5 catalog fixture with custom_dimensions
 * geometry and per-million multimodal token pricing matching online Group 88.
 */
function makeTokenModel(overrides: Partial<CreativeModelOption> = {}): CreativeModelOption {
  return {
    group_id: '88',
    group_name: 'ChatGPT Image (Azure)',
    model: 'gpt-image-2.5',
    display_name: 'GPT Image 2.5',
    operations: ['generate', 'edit', 'inpaint'],
    size_mode: 'custom_dimensions',
    pixel_sizes: ['auto', '1024x1024', '1536x1024', '3840x2160'],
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
    ...overrides,
  }
}

describe('creativePricingAndGeometry', () => {
  /**
   * Models advertise distinct size_mode values or legacy fallback fields across
   * server versions. Resolution must select custom_dimensions, pixel_presets,
   * or resolution_and_aspect without misclassifying legacy tier payloads.
   */
  it('resolves size modes and pricing modes with legacy fallbacks', () => {
    const customModel = makeTokenModel()
    expect(resolveEffectiveSizeMode(customModel)).toBe('custom_dimensions')
    expect(resolveEffectivePricingMode(customModel)).toBe('token')

    const presetModel = makeTokenModel({
      size_mode: undefined,
      custom_size: null,
      pixel_sizes: ['1024x1024', '1792x1024'],
      image_sizes: [],
      pricing: { pricing_mode: 'per_request', unit_price: 0.08 },
    })
    expect(resolveEffectiveSizeMode(presetModel)).toBe('pixel_presets')
    expect(resolveEffectivePricingMode(presetModel)).toBe('per_request')
    expect(resolveEffectiveSizeMode(null)).toBe('resolution_and_aspect')
    expect(resolveEffectivePricingMode(null)).toBe('image')
  })

  /**
   * Custom pixel inputs must align to 16-pixel multiples within edge, aspect
   * ratio, and 4K pixel-area caps. Snapping rounds arbitrary numbers on blur while
   * validation identifies each distinct violated constraint.
   */
  it('snaps custom dimensions to 16-pixel steps and validates edge, area, and ratio bounds', () => {
    expect(snapDimensionToStep(1001, 480, 3840, 16)).toBe(1008)
    expect(snapDimensionToStep(256, 480, 3840, 16)).toBe(480)
    expect(snapDimensionToStep(5000, 480, 3840, 16)).toBe(3840)

    const spec = makeTokenModel().custom_size
    expect(validateCustomDimensions(2560, 1440, spec).valid).toBe(true)
    expect(validateCustomDimensions(816, 816, spec).valid).toBe(true)
    expect(validateCustomDimensions(1000, 1024, spec)).toMatchObject({
      valid: false,
      reason: 'step_mismatch',
    })
    expect(validateCustomDimensions(256, 1024, spec)).toMatchObject({
      valid: false,
      reason: 'width_out_of_range',
    })
    expect(validateCustomDimensions(800, 800, spec)).toMatchObject({
      valid: false,
      reason: 'min_pixels',
    })
    expect(validateCustomDimensions(3200, 1024, spec)).toMatchObject({
      valid: false,
      reason: 'aspect_ratio',
    })
    expect(validateCustomDimensions(3840, 3840, spec)).toMatchObject({
      valid: false,
      reason: 'max_pixels',
    })
  })

  /**
   * Server fallback diagnostic strings and supplier-branded moderation templates
   * duplicate localized category hints in the UI. Normalization must reclassify
   * generic safety prose and delivery expiry codes while keeping distinct model messages.
   */
  it('normalizes legacy moderation diagnostic codes and hides redundant server fallback prose', () => {
    expect(
      formatCreativeDiagnosticDetail('IMAGE_RESPONSE_TOO_LARGE', 'Upstream response too large'),
    ).toBe('')
    expect(
      formatCreativeDiagnosticDetail(
        'IMAGE_OUTPUT_TOO_LARGE',
        'Generated image exceeds the file size limit',
      ),
    ).toBe('')
    expect(
      formatCreativeDiagnosticDetail(
        'INVALID_IMAGE_RESPONSE',
        'Upstream image response contains invalid JSON',
      ),
    ).toBe('')
    const adobeSafetyMsg =
      "内容审核未通过：您的提示词或参考图可能涉及 Adobe 内容政策不允许的元素（受版权保护的角色等）。 / Content blocked by Adobe's safety policy."
    const normalizedCode = resolveEffectiveDiagnosticCode(
      'COPYRIGHT_OR_RECITATION_BLOCKED',
      adobeSafetyMsg,
      'failed',
    )
    expect(normalizedCode).toBe('CONTENT_POLICY_BLOCKED')
    expect(formatCreativeDiagnosticDetail(normalizedCode, adobeSafetyMsg)).toBe('')
    expect(
      formatCreativeDiagnosticDetail(
        'CONTENT_POLICY_BLOCKED',
        'Request was blocked by the model safety policy. Adjust sensitive descriptions or reference images and try again.',
      ),
    ).toBe('')
    expect(
      formatCreativeDiagnosticDetail(
        'RESULT_EXPIRED',
        'transient output expired before client acknowledgment',
      ),
    ).toBe('')
    expect(
      resolveEffectiveDiagnosticCode(
        'DELIVERY_LOST',
        'transient result expired or worker lost before client acknowledgment',
        'result_lost',
      ),
    ).toBe('RESULT_EXPIRED')
    expect(
      formatCreativeDiagnosticDetail(
        'RESULT_EXPIRED',
        'transient result expired or worker lost before client acknowledgment',
      ),
    ).toBe('')
    expect(
      formatCreativeDiagnosticDetail(
        'MODEL_NO_IMAGE_RETURNED',
        'Model returned a text explanation without image data.',
      ),
    ).toBe('Model returned a text explanation without image data.')
  })

  /**
   * Preset strings and custom pixel pairs need readable labels and billing tier
   * classification. Parsing extracts width and height while formatting appends
   * reduced aspect ratios and longest-edge tier buckets.
   */
  it('formats pixel preset labels with reduced aspect ratios and classifies billing tiers', () => {
    expect(parsePixelDimensions('1536x1024')).toEqual({ width: 1536, height: 1024 })
    expect(parsePixelDimensions('auto')).toBeNull()
    expect(formatDimensionRatioBadge(1536, 1024)).toBe('3:2')
    expect(formatPixelPresetLabel('1536x1024', true)).toBe('1536 × 1024 (3:2)')
    expect(classifyImageBillingTier('512')).toBe('512')
    expect(classifyImageBillingTier('1024x1024')).toBe('1K')
    expect(classifyImageBillingTier('1200x1600')).toBe('2K')
    expect(classifyImageBillingTier('1536x1024')).toBe('2K')
    expect(classifyImageBillingTier('3840x2160')).toBe('4K')
    expect(classifyImageBillingTier('auto')).toBe('2K')
    expect(classifyImageBillingTier('')).toBe('2K')
  })

  /**
   * These receipts also exercise the Go estimator. Public alias names deliberately
   * hide the model family so only catalog parameters can produce the right
   * estimate, even when the provider chose a different automatic quality.
   */
  it.each(samples)('prices $model $size $quality from the shared quote', (sample) => {
    const option = makeTokenModel({
      model: 'private-deployment',
      pricing: {
        pricing_mode: 'token',
        token_estimation: sample.model.startsWith('gpt-image-2.5')
          ? rules['gpt-image-2.5']
          : rules['gpt-image-2.6'],
        input_price_per_1m: 400,
        image_output_price_per_1m: 2400,
      },
    })
    const input = {
      option,
      prompt: 'A red mug',
      operation: 'generate',
      imageSize: sample.size,
      customWidth: 2048,
      customHeight: 2048,
      quality: sample.quality,
      thinkingLevel: '',
      outputFormat: 'png',
      frameCount: 9,
      referenceCount: 4,
    }
    expect(estimateCreativeTokenBuckets(input)).toEqual({
      inputTokens: 32,
      outputTokens: sample.tokens,
      imageInputTokens: 0,
      imageOutputTokens: sample.tokens,
    })
    expect(estimateCreativeCostUSD(input)).toBeCloseTo(sample.hold, 10)
  })

  /**
   * The browser must match the server on ties in both orientations and on
   * staged rounding. Animated edits repeat only the frame output contribution.
   */
  it('applies grid rounding, frame counts, input allowances and tier tables', () => {
    const input = {
      option: makeTokenModel(),
      prompt: 'a mug',
      operation: 'inpaint',
      imageSize: 'auto',
      customWidth: 2048,
      customHeight: 2048,
      quality: 'auto',
      thinkingLevel: '',
      outputFormat: 'png',
      frameCount: 1,
      referenceCount: 1,
    }
    const pricing = input.option.pricing!
    expect(estimateCreativeTokenBuckets(input)).toEqual({
      inputTokens: 2232,
      outputTokens: 439,
      imageInputTokens: 2200,
      imageOutputTokens: 439,
    })
    pricing.token_estimation = rules['gpt-image-2.6']
    for (const [imageSize, quality, expected] of [
      ['2048x896', 'medium', 763],
      ['896x2048', 'medium', 763],
      ['1024x800', 'low', 572],
      ['1024x1024', 'xhigh', 3122],
      ['1024x1024', 'max', 7024],
    ] as const) {
      expect(
        estimateCreativeTokenBuckets({ ...input, imageSize, quality })?.imageOutputTokens,
      ).toBe(expected)
    }
    expect(
      estimateCreativeTokenBuckets({
        ...input,
        operation: 'edit',
        outputFormat: 'gif',
        frameCount: 3,
      }),
    ).toEqual({
      inputTokens: 1132,
      imageInputTokens: 1100,
      outputTokens: 4347,
      imageOutputTokens: 4347,
    })
    pricing.token_estimation = rules['gpt-image-1']
    expect(
      estimateCreativeTokenBuckets({ ...input, imageSize: '1536x1024' })?.imageOutputTokens,
    ).toBe(1584)
    pricing.token_estimation = rules['nano-banana-pro']
    expect(
      estimateCreativeTokenBuckets({
        ...input,
        imageSize: '4K',
        operation: 'edit',
        thinkingLevel: 'high',
      }),
    ).toEqual({
      inputTokens: 592,
      imageInputTokens: 560,
      outputTokens: 4048,
      imageOutputTokens: 2000,
    })
    pricing.token_estimation = rules['gemini-nano-banana-3']
    expect(estimateCreativeTokenBuckets({ ...input, imageSize: '8K' })?.imageOutputTokens).toBe(
      11340,
    )
    expect(estimateCreativeTokenBuckets({ ...input, imageSize: '4K' })?.imageOutputTokens).toBe(
      3780,
    )
  })

  /**
   * Mixed client and server versions can omit estimation parameters. Keep
   * unavailable prices separate from valid zero prices and never guess a grid.
   */
  it('suppresses absent or unsupported rules and preserves free rates', () => {
    const option = makeTokenModel()
    const input = {
      option,
      prompt: 'test',
      operation: 'generate',
      imageSize: 'auto',
      customWidth: 0,
      customHeight: 0,
      quality: 'auto',
      thinkingLevel: '',
      outputFormat: 'png',
      frameCount: 1,
      referenceCount: 0,
    }
    const pricing = option.pricing!
    pricing.input_price_per_1m = 0
    pricing.image_output_price_per_1m = 0
    expect(estimateCreativeCostUSD(input)).toBe(0)
    pricing.token_estimation = { ...rules['gpt-image-2'], version: 99 }
    expect(estimateCreativeCostUSD(input)).toBeNull()
    delete pricing.token_estimation
    expect(estimateCreativeCostUSD(input)).toBeNull()
  })

  /**
   * A narrowed size specification can exclude advertised presets, including
   * automatic geometry. Keep only sizes that can be submitted directly.
   */
  it('filters out presets outside the selected limits', () => {
    const narrowedModel = makeTokenModel({
      pixel_sizes: ['auto', '1024x1024', '2048x1152', '3840x2160'],
      custom_size: {
        allow_auto: false,
        step: 16,
        min_width: 480,
        max_width: 2048,
        min_height: 480,
        max_height: 3840,
        min_pixels: 655360,
        max_pixels: 8294400,
        max_aspect_ratio: 3,
      },
    })
    expect(resolvePixelPresetChoices(narrowedModel)).toEqual(['1024x1024', '2048x1152'])
  })
})

// Auto uses edit pricing for source images and keeps the intermediate tier independent.
it('quotes resolution and quality separately and charges each source once', () => {
  const option = makeTokenModel({
    pricing: {
      pricing_mode: 'image',
      image_prices_by_quality: { low: { '1.5K': 0.05 }, medium: { '1.5K': 0.07 } },
      input_price_per_image: 0.01,
    },
  })
  const input = {
    option,
    operation: 'edit',
    quality: 'auto',
    referenceCount: 2,
    imageSize: '1.5K',
    prompt: '',
    thinkingLevel: '',
    customWidth: 0,
    customHeight: 0,
    outputFormat: 'png',
    frameCount: 1,
  }
  expect(classifyImageBillingTier('1.5k')).toBe('1.5K')
  expect(estimateCreativeCostUSD(input)).toBeCloseTo(0.09)
  expect(estimateCreativeCostUSD({ ...input, quality: 'low' })).toBeCloseTo(0.07)
  expect(
    estimateCreativeCostUSD({ ...input, operation: 'generate', referenceCount: 0 }),
  ).toBeCloseTo(0.05)
  expect(estimateCreativeCostUSD({ ...input, imageSize: '4K' })).toBeNull()
  expect(
    estimateCreativeCostUSD({ ...input, quality: 'low', outputFormat: 'gif', frameCount: 3 }),
  ).toBeCloseTo(0.17)
  const fallback = makeTokenModel({
    pricing: {
      pricing_mode: 'image',
      image_prices: { '1K': 0.05 },
      unit_price: 0.05,
      input_price_per_image: 0.01,
    },
  })
  for (const imageSize of ['512', '2K']) {
    expect(estimateCreativeCostUSD({ ...input, option: fallback, imageSize })).toBeCloseTo(0.07)
  }
})
