import type {
  CreativeCustomSizeSpec,
  CreativeModelOption,
  CreativePricingMode,
  CreativeSizeMode,
} from '@/api/creative'

/**
 * creativePricingAndGeometry.ts resolves model-specific geometry modes, validates
 * and snaps custom pixel dimensions, and estimates unit or multimodal token costs.
 * Different image model families organize geometry differently: Gemini and Grok
 * combine resolution tiers with aspect ratios, legacy OpenAI models select from
 * discrete pixel presets, and GPT Image 2 models accept arbitrary 16-pixel
 * multiples up to a 4K pixel budget alongside an optional auto mode.
 *
 * Cost estimation mirrors the backend token_pricing.go rules across image,
 * per_request, and token billing modes. Token-priced models have no fixed unit
 * charge before generation, so the estimator computes deterministic six-bucket
 * multimodal token counts from prompt runes, reference count, dimensions, quality,
 * animation frames, and reasoning effort to show live UI cost previews and the
 * upper-bound temporary reservation hold.
 */

/**
 * KNOWN_CREATIVE_DIAGNOSTIC_CODES enumerates stable failure error_code values
 * that have dedicated localized titles and actionable hints in creative.ts.
 */
export const KNOWN_CREATIVE_DIAGNOSTIC_CODES: ReadonlySet<string> = new Set([
  'CONTENT_POLICY_BLOCKED',
  'COPYRIGHT_OR_RECITATION_BLOCKED',
  'MODEL_NO_IMAGE_RETURNED',
  'UNSUPPORTED_IMAGE_INPUT',
  'INVALID_REQUEST_PARAMS',
  'RATE_LIMITED',
  'UPSTREAM_UNAVAILABLE',
  'IMAGE_DOWNLOAD_FAILED',
  'INVALID_IMAGE_OUTPUT',
  'RESULT_EXPIRED',
])

/**
 * SERVER_FALLBACK_DIAGNOSTIC_MESSAGES lists neutral server fallback strings
 * persisted when upstream errors carry no distinct user-facing detail, allowing
 * the UI to show its localized category title and hint without duplicate English prose.
 */
const SERVER_FALLBACK_DIAGNOSTIC_MESSAGES: ReadonlySet<string> = new Set([
  'Request was blocked by the model safety policy. Adjust sensitive descriptions or reference images and try again.',
  'Request triggered copyright, brand, or likeness protection rules. Use general visual descriptions instead.',
  'The model returned no image for this prompt. Add concrete visual subject, style, and composition details.',
  'One or more uploaded images or masks use an unsupported format or dimension. Replace them with standard PNG or JPEG files.',
  'The selected model rejected this parameter combination. Check dimensions, format, or generation options.',
  'The image model channel is temporarily rate limited. Held quota has been released; try again shortly.',
  'The generated image could not be retrieved from upstream storage. Held quota has been released.',
  'The upstream service returned an incomplete or unreadable image payload. Held quota has been released.',
  'The upstream image service is temporarily unavailable. Held quota has been released.',
  'transient output expired before client acknowledgment',
  'transient result expired or worker lost before client acknowledgment',
])

/**
 * resolveEffectiveDiagnosticCode normalizes run or output diagnostic codes,
 * repairing legacy copyright misclassifications caused by generic safety
 * templates and mapping result_lost runs to RESULT_EXPIRED.
 */
export function resolveEffectiveDiagnosticCode(
  rawCode: string | undefined,
  rawMessage: string | undefined,
  status: string,
): string {
  const code = rawCode?.trim() ?? ''
  const lowerMsg = rawMessage?.trim().toLowerCase() ?? ''
  if (
    code === 'COPYRIGHT_OR_RECITATION_BLOCKED' &&
    (lowerMsg.includes('safety policy') ||
      lowerMsg.includes('content policy') ||
      lowerMsg.includes('内容审核未通过') ||
      lowerMsg.includes('内容政策') ||
      lowerMsg.includes('安全策略'))
  ) {
    return 'CONTENT_POLICY_BLOCKED'
  }
  if (
    status === 'result_lost' ||
    code === 'DELIVERY_LOST' ||
    code === 'RESULT_LOST' ||
    code === 'DELIVERY_PENDING'
  ) {
    return 'RESULT_EXPIRED'
  }
  if (code) return code
  return ''
}

/**
 * formatCreativeDiagnosticDetail suppresses redundant server fallback strings
 * and channel-branded moderation templates when a known diagnostic code already
 * supplies localized guidance, preserving specific upstream error explanations.
 */
export function formatCreativeDiagnosticDetail(
  effectiveCode: string | undefined,
  rawMessage: string | undefined,
): string {
  const trimmed = rawMessage?.trim() ?? ''
  if (!trimmed) return ''
  const code = effectiveCode?.trim() ?? ''
  if (!code || !KNOWN_CREATIVE_DIAGNOSTIC_CODES.has(code)) {
    return trimmed
  }
  if (SERVER_FALLBACK_DIAGNOSTIC_MESSAGES.has(trimmed)) {
    return ''
  }
  if (code === 'CONTENT_POLICY_BLOCKED' || code === 'COPYRIGHT_OR_RECITATION_BLOCKED') {
    const lower = trimmed.toLowerCase()
    if (
      lower.includes('adobe') ||
      lower.includes('firefly') ||
      lower.includes('azure') ||
      lower.includes('内容审核未通过')
    ) {
      return ''
    }
  }
  return trimmed
}

/**
 * DEFAULT_CUSTOM_SIZE_SPEC supplies GPT Image 2 family bounds (minimum 480 px
 * edge and 655,360 total pixels, equivalent to an 816x816 square) when
 * custom_size omits individual numeric thresholds.
 */
export const DEFAULT_CUSTOM_SIZE_SPEC: Required<CreativeCustomSizeSpec> = {
  allow_auto: true,
  step: 16,
  min_width: 480,
  max_width: 3840,
  min_height: 480,
  max_height: 3840,
  min_pixels: 655360,
  max_pixels: 8294400,
  max_aspect_ratio: 3,
}

/**
 * DEFAULT_CUSTOM_QUICK_PRESETS lists common 16-pixel-aligned dimensions offered
 * as quick picks when a custom_dimensions entry omits pixel_sizes.
 */
const DEFAULT_CUSTOM_QUICK_PRESETS = [
  '1024x1024',
  '1536x1024',
  '1024x1536',
  '2048x2048',
  '2048x1152',
  '1152x2048',
  '3840x2160',
  '2160x3840',
]

/**
 * Token benchmark constants match backend/internal/creative/token_pricing.go so
 * client estimates and server reservation holds track the same tile budgets.
 */
const MIN_ESTIMATED_PROMPT_TOKENS = 32
const OPENAI_REFERENCE_IMAGE_TOKENS = 1100
const GEMINI_REFERENCE_IMAGE_TOKENS = 1120
const GEMINI_512_REFERENCE_TOKENS = 560
const MIN_SCALED_GPT_IMAGE2_TOKENS = 64
const TOKENS_PER_MILLION = 1_000_000
const MAX_4K_IMAGE_BILLING_PIXELS = 5120 * 4096

/**
 * CustomDimensionValidationReason classifies why a custom width and height pair
 * fails model capability bounds.
 */
export type CustomDimensionValidationReason =
  | 'invalid_number'
  | 'step_mismatch'
  | 'width_out_of_range'
  | 'height_out_of_range'
  | 'min_pixels'
  | 'max_pixels'
  | 'aspect_ratio'

/**
 * CustomDimensionValidationResult reports whether custom dimensions satisfy
 * model bounds and carries the first violated constraint when invalid.
 */
export interface CustomDimensionValidationResult {
  valid: boolean // True when width and height pass every bound.
  reason?: CustomDimensionValidationReason // First failed validation rule.
  spec: Required<CreativeCustomSizeSpec> // Normalized bounds used for validation.
}

/**
 * CreativeCostEstimateInput collects current form inputs needed to compute a
 * live unit or multimodal token cost preview.
 */
export interface CreativeCostEstimateInput {
  option: CreativeModelOption | null // Selected catalog model entry.
  prompt: string // Current prompt text.
  operation: string // Selected generate, edit, or inpaint operation.
  imageSize: string // Selected tier, preset, WIDTHxHEIGHT, or auto.
  customWidth: number // Explicit pixel width in custom_dimensions mode.
  customHeight: number // Explicit pixel height in custom_dimensions mode.
  quality: string // Selected quality tier or empty string.
  thinkingLevel: string // Selected reasoning effort or empty string.
  outputFormat: string // Selected output format name.
  frameCount: number // Selected GIF frame count.
  referenceCount: number // Active reference image count excluding mask.
}

/**
 * CreativeTokenBucketEstimate mirrors the six multimodal token counters priced
 * by the gateway and creative settlement engine.
 */
export interface CreativeTokenBucketEstimate {
  inputTokens: number // Aggregate uncached prompt tokens (text + image).
  outputTokens: number // Aggregate output tokens (image + thinking).
  imageInputTokens: number // Image-modality input token subset.
  imageOutputTokens: number // Image-modality output token subset.
}

/**
 * resolveEffectiveSizeMode determines the active geometry mode for a model entry,
 * falling back to resolution_and_aspect for legacy server payloads.
 */
export function resolveEffectiveSizeMode(
  option: CreativeModelOption | null | undefined,
): CreativeSizeMode {
  if (!option) return 'resolution_and_aspect'
  if (
    option.size_mode === 'custom_dimensions' ||
    option.size_mode === 'pixel_presets' ||
    option.size_mode === 'resolution_and_aspect'
  ) {
    return option.size_mode
  }
  if (option.custom_size) return 'custom_dimensions'
  if (option.pixel_sizes && option.pixel_sizes.length > 0 && option.image_sizes.length === 0) {
    return 'pixel_presets'
  }
  return 'resolution_and_aspect'
}

/**
 * resolveEffectivePricingMode determines whether the selected model bills per
 * image, per request, or per multimodal token.
 */
export function resolveEffectivePricingMode(
  option: CreativeModelOption | null | undefined,
): CreativePricingMode {
  const mode = option?.pricing?.pricing_mode
  if (mode === 'token' || mode === 'per_request' || mode === 'image') {
    return mode
  }
  return 'image'
}

/**
 * normalizeCustomSizeSpec fills omitted custom-dimension fields with GPT Image 2
 * family defaults so callers can read positive bounds unconditionally.
 */
export function normalizeCustomSizeSpec(
  spec?: CreativeCustomSizeSpec | null,
): Required<CreativeCustomSizeSpec> {
  return {
    allow_auto: spec?.allow_auto ?? DEFAULT_CUSTOM_SIZE_SPEC.allow_auto,
    step: spec?.step && spec.step > 0 ? spec.step : DEFAULT_CUSTOM_SIZE_SPEC.step,
    min_width:
      spec?.min_width && spec.min_width > 0 ? spec.min_width : DEFAULT_CUSTOM_SIZE_SPEC.min_width,
    max_width:
      spec?.max_width && spec.max_width > 0 ? spec.max_width : DEFAULT_CUSTOM_SIZE_SPEC.max_width,
    min_height:
      spec?.min_height && spec.min_height > 0
        ? spec.min_height
        : DEFAULT_CUSTOM_SIZE_SPEC.min_height,
    max_height:
      spec?.max_height && spec.max_height > 0
        ? spec.max_height
        : DEFAULT_CUSTOM_SIZE_SPEC.max_height,
    min_pixels:
      spec?.min_pixels && spec.min_pixels > 0
        ? spec.min_pixels
        : DEFAULT_CUSTOM_SIZE_SPEC.min_pixels,
    max_pixels:
      spec?.max_pixels && spec.max_pixels > 0
        ? spec.max_pixels
        : DEFAULT_CUSTOM_SIZE_SPEC.max_pixels,
    max_aspect_ratio:
      spec?.max_aspect_ratio && spec.max_aspect_ratio > 0
        ? spec.max_aspect_ratio
        : DEFAULT_CUSTOM_SIZE_SPEC.max_aspect_ratio,
  }
}

/**
 * resolvePixelPresetChoices returns the discrete presets or quick-pick buttons
 * advertised for pixel_presets and custom_dimensions models.
 */
export function resolvePixelPresetChoices(
  option: CreativeModelOption | null | undefined,
): string[] {
  if (!option) return []
  const mode = resolveEffectiveSizeMode(option)
  if (mode === 'pixel_presets') {
    if (option.pixel_sizes && option.pixel_sizes.length > 0) return option.pixel_sizes
    return option.image_sizes ?? []
  }
  if (mode === 'custom_dimensions') {
    const spec = normalizeCustomSizeSpec(option.custom_size)
    const rawPresets =
      option.pixel_sizes && option.pixel_sizes.length > 0
        ? option.pixel_sizes
        : spec.allow_auto
          ? ['auto', ...DEFAULT_CUSTOM_QUICK_PRESETS]
          : [...DEFAULT_CUSTOM_QUICK_PRESETS]
    return rawPresets.filter((choice) => {
      if (choice.toLowerCase() === 'auto') {
        return spec.allow_auto
      }
      const parsed = parsePixelDimensions(choice)
      if (!parsed) return false
      return validateCustomDimensions(parsed.width, parsed.height, spec).valid
    })
  }
  return []
}

/**
 * parsePixelDimensions extracts positive integer width and height from a
 * WIDTHxHEIGHT or WIDTH×HEIGHT string, returning null for auto, named tiers,
 * or malformed tokens.
 */
export function parsePixelDimensions(raw: string | undefined | null): {
  width: number // Parsed horizontal pixel count.
  height: number // Parsed vertical pixel count.
} | null {
  if (!raw) return null
  const match = /^\s*(\d+)\s*[xX×]\s*(\d+)\s*$/.exec(raw)
  if (!match) return null
  const width = Number(match[1])
  const height = Number(match[2])
  if (!Number.isInteger(width) || !Number.isInteger(height) || width <= 0 || height <= 0) {
    return null
  }
  return { width, height }
}

/**
 * snapDimensionToStep rounds a numeric pixel input to the nearest allowed
 * step multiple and clamps it within [min, max].
 */
export function snapDimensionToStep(value: number, min: number, max: number, step: number): number {
  const safeStep = step > 0 ? step : 16
  const safeMin = Math.ceil(min / safeStep) * safeStep
  const safeMax = Math.floor(max / safeStep) * safeStep
  if (!Number.isFinite(value)) return safeMin
  const snapped = Math.round(value / safeStep) * safeStep
  return Math.min(safeMax, Math.max(safeMin, snapped))
}

/**
 * validateCustomDimensions checks integer width and height against step, edge,
 * pixel-area, and aspect-ratio bounds from the model's CustomImageSizeSpec.
 */
export function validateCustomDimensions(
  width: number,
  height: number,
  rawSpec?: CreativeCustomSizeSpec | null,
): CustomDimensionValidationResult {
  const spec = normalizeCustomSizeSpec(rawSpec)
  if (!Number.isInteger(width) || !Number.isInteger(height) || width <= 0 || height <= 0) {
    return { valid: false, reason: 'invalid_number', spec }
  }
  if (width < spec.min_width || width > spec.max_width) {
    return { valid: false, reason: 'width_out_of_range', spec }
  }
  if (height < spec.min_height || height > spec.max_height) {
    return { valid: false, reason: 'height_out_of_range', spec }
  }
  if (spec.step > 1 && (width % spec.step !== 0 || height % spec.step !== 0)) {
    return { valid: false, reason: 'step_mismatch', spec }
  }
  const pixels = width * height
  if (pixels < spec.min_pixels) {
    return { valid: false, reason: 'min_pixels', spec }
  }
  if (pixels > spec.max_pixels) {
    return { valid: false, reason: 'max_pixels', spec }
  }
  const longer = Math.max(width, height)
  const shorter = Math.min(width, height)
  if (longer / shorter > spec.max_aspect_ratio + 1e-9) {
    return { valid: false, reason: 'aspect_ratio', spec }
  }
  return { valid: true, spec }
}

/**
 * gcd computes the greatest common divisor of two positive integers for aspect
 * ratio display reduction.
 */
function gcd(a: number, b: number): number {
  let x = Math.abs(Math.trunc(a))
  let y = Math.abs(Math.trunc(b))
  while (y !== 0) {
    const rem = x % y
    x = y
    y = rem
  }
  return x || 1
}

/**
 * formatDimensionRatioBadge returns a compact human-readable aspect ratio such
 * as "1:1", "3:2", or "16:9" for positive pixel dimensions.
 */
export function formatDimensionRatioBadge(width: number, height: number): string {
  if (!Number.isInteger(width) || !Number.isInteger(height) || width <= 0 || height <= 0) {
    return ''
  }
  const divisor = gcd(width, height)
  const rw = width / divisor
  const rh = height / divisor
  if (rw <= 32 && rh <= 32) {
    return `${rw}:${rh}`
  }
  const approx =
    width >= height ? `${(width / height).toFixed(2)}:1` : `1:${(height / width).toFixed(2)}`
  return approx.replace(/\.00(?=:|)/g, '')
}

/**
 * formatPixelPresetLabel formats a discrete WxH string with multiplication sign
 * and reduced aspect ratio (for example "1536 × 1024 (3:2)"), leaving non-pixel
 * tokens unchanged.
 */
export function formatPixelPresetLabel(preset: string, includeRatio = true): string {
  const parsed = parsePixelDimensions(preset)
  if (!parsed) return preset
  const base = `${parsed.width} × ${parsed.height}`
  if (!includeRatio) return base
  const ratio = formatDimensionRatioBadge(parsed.width, parsed.height)
  return ratio ? `${base} (${ratio})` : base
}

/**
 * classifyImageBillingTier maps named tiers and WxH pixel dimensions to 512,
 * 1K, 2K, 4K, or 8K using the longest edge and 4K pixel-area ceiling, matching
 * backend image_billing_size.go.
 */
export function classifyImageBillingTier(size: string): '512' | '1K' | '2K' | '4K' | '8K' {
  const trimmed = size.trim()
  const lower = trimmed.toLowerCase()
  if (lower === '512') return '512'
  if (lower === '1k') return '1K'
  if (lower === '2k') return '2K'
  if (lower === '4k') return '4K'
  if (lower === '8k') return '8K'
  const parsed = parsePixelDimensions(trimmed)
  if (!parsed) {
    return '2K'
  }
  const maxEdge = Math.max(parsed.width, parsed.height)
  if (maxEdge <= 1024) return '1K'
  if (maxEdge <= 2048) return '2K'
  if (maxEdge > 4096 && parsed.width * parsed.height > MAX_4K_IMAGE_BILLING_PIXELS) {
    return '8K'
  }
  return '4K'
}

/**
 * estimatePromptTextTokens approximates BPE prompt tokens from ASCII and
 * non-ASCII Unicode code points with a 32-token minimum floor.
 */
function estimatePromptTextTokens(prompt: string): number {
  const trimmed = prompt.trim()
  if (!trimmed) return MIN_ESTIMATED_PROMPT_TOKENS
  let asciiCount = 0
  let nonAsciiCount = 0
  for (const ch of Array.from(trimmed)) {
    const code = ch.codePointAt(0) ?? 0
    if (code <= 0x7f) asciiCount++
    else nonAsciiCount++
  }
  const approx = Math.floor((asciiCount + 3) / 4) + Math.floor((nonAsciiCount * 2 + 2) / 3)
  return Math.max(MIN_ESTIMATED_PROMPT_TOKENS, approx)
}

/**
 * normalizeModelFamily strips vendor prefixes and folds case for benchmark
 * token table dispatch.
 */
function normalizeModelFamily(model: string): string {
  let trimmed = model.trim().toLowerCase()
  if (trimmed.startsWith('models/')) trimmed = trimmed.slice('models/'.length)
  const slashIdx = trimmed.lastIndexOf('/')
  if (slashIdx >= 0 && slashIdx + 1 < trimmed.length) {
    trimmed = trimmed.slice(slashIdx + 1)
  }
  return trimmed
}

/**
 * isGeminiFamily reports whether normalized model belongs to Gemini or Nano
 * Banana image generation families.
 */
function isGeminiFamily(model: string): boolean {
  return model.startsWith('gemini-') || model.includes('nano-banana')
}

/**
 * estimateSingleImageOutputTokens returns benchmark image output tokens for one
 * generated output across GPT Image 2, GPT Image 1, and Gemini image families.
 */
function estimateSingleImageOutputTokens(
  model: string,
  input: CreativeCostEstimateInput,
  reserveUpperBound: boolean,
): number {
  let quality = input.quality.trim().toLowerCase()
  if (!quality || quality === 'auto') {
    quality = reserveUpperBound ? 'high' : 'medium'
  }
  const size = input.imageSize.trim()
  const frameMultiplier =
    input.outputFormat === 'gif' && input.frameCount > 1 ? input.frameCount : 1

  if (model.startsWith('gpt-image-2')) {
    let base = 1756
    if (quality === 'low') base = 196
    else if (quality === 'high' || quality === 'xhigh' || quality === 'max') base = 7024

    let area = 1536 * 1024
    const parsed = parsePixelDimensions(size)
    if (parsed) {
      area = parsed.width * parsed.height
    } else if (size.toLowerCase() !== 'auto' && input.customWidth > 0 && input.customHeight > 0) {
      area = input.customWidth * input.customHeight
    }
    const scaled = Math.ceil((base * area) / (1024 * 1024))
    return Math.max(MIN_SCALED_GPT_IMAGE2_TOKENS, scaled) * frameMultiplier
  }

  if (model.startsWith('gpt-image-1') || model.startsWith('chatgpt-image')) {
    const parsed = parsePixelDimensions(size)
    const rectangular =
      size.toLowerCase() === '1536x1024' ||
      size.toLowerCase() === '1024x1536' ||
      (reserveUpperBound && (!size || size.toLowerCase() === 'auto')) ||
      Boolean(parsed && parsed.width !== parsed.height)
    if (quality === 'low') return rectangular ? 408 : 272
    if (quality === 'high' || quality === 'xhigh' || quality === 'max') {
      return rectangular ? 6240 : 4160
    }
    return rectangular ? 1584 : 1056
  }

  if (model.startsWith('gemini-2.5-flash-image')) {
    return 1290
  }

  if (model.startsWith('gemini-3-pro-image') || model.includes('nano-banana-pro')) {
    return size.toUpperCase() === '4K' ? 2000 : 1120
  }

  if (model.includes('nano-banana-3')) {
    switch (size.toUpperCase()) {
      case '2K':
        return 1680
      case '4K':
        return 3780
      case '8K':
        return 11340
      default:
        return 1120
    }
  }

  if (model.includes('nano-banana-2.1')) {
    switch (size.toUpperCase()) {
      case '2K':
        return 1680
      case '4K':
        return 3780
      default:
        return 1120
    }
  }

  if (isGeminiFamily(model)) {
    switch (size.toUpperCase()) {
      case '512':
        return 747
      case '2K':
        return 1680
      case '4K':
        return 2520
      case '8K':
        return 11340
      default:
        return 1120
    }
  }

  if (quality === 'low') return 408
  if (quality === 'high' || quality === 'xhigh' || quality === 'max') return 4160
  return 1584
}

/**
 * estimateThinkingOutputTokens returns the reasoning-token allowance added when
 * a model enables thinking levels during image generation.
 */
function estimateThinkingOutputTokens(thinkingLevel: string): number {
  switch (thinkingLevel.trim().toLowerCase()) {
    case '':
    case 'none':
      return 0
    case 'minimal':
    case 'low':
      return 256
    case 'medium':
      return 1024
    case 'high':
    case 'xhigh':
    case 'max':
      return 2048
    default:
      return 512
  }
}

/**
 * estimateCreativeTokenBuckets computes benchmark multimodal token counts for
 * display (reserveUpperBound = false) or upper-bound hold preview (true).
 */
export function estimateCreativeTokenBuckets(
  input: CreativeCostEstimateInput,
  reserveUpperBound = false,
): CreativeTokenBucketEstimate {
  const modelName = normalizeModelFamily(input.option?.model ?? '')
  const textTokens = estimatePromptTextTokens(input.prompt)
  let refCount = input.operation === 'generate' ? 0 : Math.max(0, input.referenceCount)
  if ((input.operation === 'edit' || input.operation === 'inpaint') && refCount === 0) {
    refCount = 1
  }
  if (input.operation === 'inpaint') {
    refCount += 1
  }
  let perRefTokens = OPENAI_REFERENCE_IMAGE_TOKENS
  if (isGeminiFamily(modelName)) {
    perRefTokens =
      input.imageSize.trim() === '512' ? GEMINI_512_REFERENCE_TOKENS : GEMINI_REFERENCE_IMAGE_TOKENS
  }
  const imageInputTokens = refCount * perRefTokens
  const imageOutputTokens = estimateSingleImageOutputTokens(modelName, input, reserveUpperBound)
  const thinkingTokens = estimateThinkingOutputTokens(input.thinkingLevel)

  return {
    inputTokens: textTokens + imageInputTokens,
    outputTokens: imageOutputTokens + thinkingTokens,
    imageInputTokens,
    imageOutputTokens,
  }
}

/**
 * estimateCreativeCostUSD computes the user-effective USD estimate for image,
 * per_request, or token pricing modes, returning null when no model is selected.
 */
export function estimateCreativeCostUSD(
  input: CreativeCostEstimateInput,
  reserveUpperBound = false,
): number | null {
  const option = input.option
  if (!option) return null
  const mode = resolveEffectivePricingMode(option)
  const pricing = option.pricing

  if (mode === 'token' && pricing) {
    const buckets = estimateCreativeTokenBuckets(input, reserveUpperBound)
    const textInputTokens = Math.max(0, buckets.inputTokens - buckets.imageInputTokens)
    const textOutputTokens = Math.max(0, buckets.outputTokens - buckets.imageOutputTokens)

    const inPer1M = Math.max(0, pricing.input_price_per_1m ?? 0)
    const outPer1M = Math.max(0, pricing.output_price_per_1m ?? 0)
    const imgInPer1M =
      pricing.image_input_price_per_1m !== undefined
        ? Math.max(0, pricing.image_input_price_per_1m)
        : inPer1M
    const imgOutPer1M =
      pricing.image_output_price_per_1m !== undefined
        ? Math.max(0, pricing.image_output_price_per_1m)
        : outPer1M

    return (
      (textInputTokens * inPer1M +
        buckets.imageInputTokens * imgInPer1M +
        textOutputTokens * outPer1M +
        buckets.imageOutputTokens * imgOutPer1M) /
      TOKENS_PER_MILLION
    )
  }

  if (mode === 'per_request') {
    return pricing?.unit_price ?? option.price_1k
  }

  const frames = input.outputFormat === 'gif' ? Math.max(1, input.frameCount) : 1
  const sizeKey = input.imageSize.trim()
  if (pricing?.image_prices) {
    if (sizeKey && pricing.image_prices[sizeKey] !== undefined) {
      return pricing.image_prices[sizeKey] * frames
    }
    const tier = classifyImageBillingTier(sizeKey)
    if (pricing.image_prices[tier] !== undefined) {
      return pricing.image_prices[tier] * frames
    }
    if (tier === '512' && pricing.image_prices['1K'] !== undefined) {
      return pricing.image_prices['1K'] * frames
    }
    if (pricing.unit_price !== undefined) {
      return pricing.unit_price * frames
    }
  }

  const classified = classifyImageBillingTier(sizeKey)
  let unitPrice: number
  switch (classified) {
    case '512':
      unitPrice = option.price_512 ?? option.price_1k
      break
    case '8K':
      unitPrice =
        option.price_8k && option.price_8k > 0
          ? option.price_8k
          : option.price_4k > 0
            ? option.price_4k
            : option.price_1k
      break
    case '4K':
      unitPrice = option.price_4k > 0 ? option.price_4k : option.price_1k
      break
    case '2K':
      unitPrice = option.price_2k > 0 ? option.price_2k : option.price_1k
      break
    default:
      unitPrice = option.price_1k
  }
  return unitPrice * frames
}
