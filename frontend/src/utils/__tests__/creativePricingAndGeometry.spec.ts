import { describe, expect, it } from 'vitest'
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
   * Token-priced GPT Image 2.5 tasks scale output tokens with pixel area, quality,
   * and reference image count, while submission holds assume high quality for auto.
   * Computed USD estimates must reflect both display medium defaults and upper-bound holds.
   */
  it('estimates multimodal token buckets and live USD costs across auto and custom dimensions', () => {
    const model = makeTokenModel()
    const baseInput = {
      option: model,
      prompt: 'minimalist ceramic mug',
      operation: 'generate',
      imageSize: '1024x1024',
      customWidth: 1024,
      customHeight: 1024,
      quality: 'auto',
      thinkingLevel: '',
      outputFormat: 'png',
      frameCount: 1,
      referenceCount: 0,
    }

    const displayBuckets = estimateCreativeTokenBuckets(baseInput, false)
    const holdBuckets = estimateCreativeTokenBuckets(baseInput, true)
    expect(displayBuckets.imageOutputTokens).toBe(1756)
    expect(holdBuckets.imageOutputTokens).toBe(7024)

    const displayCost = estimateCreativeCostUSD(baseInput, false)!
    const holdCost = estimateCreativeCostUSD(baseInput, true)!
    expect(displayCost).toBeCloseTo((32 * 5 + 1756 * 30) / 1_000_000, 8)
    expect(holdCost).toBeCloseTo((32 * 5 + 7024 * 30) / 1_000_000, 8)
    expect(holdCost).toBeGreaterThan(displayCost)

    const edit2KCost = estimateCreativeCostUSD(
      {
        ...baseInput,
        operation: 'edit',
        imageSize: '2048x2048',
        customWidth: 2048,
        customHeight: 2048,
        referenceCount: 2,
      },
      false,
    )!
    expect(edit2KCost).toBeGreaterThan(displayCost * 3)

    const banana3Model = makeTokenModel({
      model: 'gemini-nano-banana-3',
      display_name: 'Nano Banana 3',
      size_mode: 'resolution_and_aspect',
      custom_size: null,
      pixel_sizes: [],
      image_sizes: ['1K', '2K', '4K', '8K'],
      pricing: {
        pricing_mode: 'token',
        input_price_per_1m: 1.5,
        output_price_per_1m: 7.5,
        image_output_price_per_1m: 30,
      },
    })
    const banana3Buckets = estimateCreativeTokenBuckets(
      {
        ...baseInput,
        option: banana3Model,
        imageSize: '4K',
        thinkingLevel: 'medium',
      },
      false,
    )
    expect(banana3Buckets.imageOutputTokens).toBe(3780)

    const banana38KBuckets = estimateCreativeTokenBuckets(
      {
        ...baseInput,
        option: banana3Model,
        imageSize: '8K',
        thinkingLevel: 'medium',
      },
      false,
    )
    expect(banana38KBuckets.imageOutputTokens).toBe(11340)
    expect(classifyImageBillingTier('8K')).toBe('8K')
    expect(classifyImageBillingTier('8192x8192')).toBe('8K')
    expect(classifyImageBillingTier('8192x2048')).toBe('4K')

    // generate mode ignores canvas referenceCount, and custom_size bounds filter quick presets.
    const generateWithSelectedCanvas = estimateCreativeTokenBuckets(
      { ...baseInput, operation: 'generate', referenceCount: 4 },
      false,
    )
    expect(generateWithSelectedCanvas.imageInputTokens).toBe(0)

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
