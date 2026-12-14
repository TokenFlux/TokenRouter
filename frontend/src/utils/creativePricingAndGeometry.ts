import type {
  CreativeCustomSizeSpec,
  CreativeModelOption,
  CreativePricingMode,
  CreativeSizeMode,
  CreativeTokenEstimation,
} from '@/api/creative'

/**
 * creativePricingAndGeometry.ts resolves model-specific geometry modes, validates
 * and snaps custom pixel dimensions, and estimates unit or multimodal token costs.
 * Different image model families organize geometry differently: Gemini and Grok
 * combine resolution tiers with aspect ratios, legacy OpenAI models select from
 * discrete pixel presets, and GPT Image 2 models accept arbitrary 16-pixel
 * multiples up to a 4K pixel budget alongside an optional auto mode.
 *
 * The server resolves the model behind a public alias and publishes the same
 * rule used for its reservation. Changes to prompt text, references, quality,
 * animation frames, and geometry are priced locally. A client that cannot read
 * the current rule leaves the preview unavailable instead of guessing a price
 * from the selected model name.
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
  'IMAGE_RESPONSE_TOO_LARGE',
  'IMAGE_OUTPUT_TOO_LARGE',
  'INVALID_IMAGE_RESPONSE',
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
  'Upstream response too large',
  'Upstream image response exceeds the platform size limit.',
  'Generated image exceeds the file size limit',
  'Generated image exceeds the file size limit.',
  'Invalid upstream image response.',
  'Upstream image response contains invalid JSON',
  'Failed to download upstream image output',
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
 * These units convert the quoted rates and classify custom dimensions for
 * fixed-price media. Model-dependent token coefficients arrive with the quote.
 */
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
export function classifyImageBillingTier(size: string): '512' | '1K' | '1.5K' | '2K' | '4K' | '8K' {
  const trimmed = size.trim()
  const lower = trimmed.toLowerCase()
  if (lower === '512') return '512'
  if (lower === '1k') return '1K'
  if (lower === '1.5k') return '1.5K'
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
 * non-ASCII Unicode code points. The supplied floor also applies to an empty
 * draft so the displayed amount stays aligned with short submitted prompts.
 */
function estimatePromptTextTokens(prompt: string, minimum: number): number {
  const trimmed = prompt.trim()
  if (!trimmed) return minimum
  let asciiCount = 0
  let nonAsciiCount = 0
  for (const ch of Array.from(trimmed)) {
    const code = ch.codePointAt(0) ?? 0
    if (code <= 0x7f) asciiCount++
    else nonAsciiCount++
  }
  // Round each character class up independently to whole tokens.
  const approx = Math.floor((asciiCount + 3) / 4) + Math.floor((nonAsciiCount * 2 + 2) / 3)
  return Math.max(minimum, approx)
}

/**
 * estimateSingleImageOutputTokens applies the published algorithm for one
 * frame. Tier models use resolution labels. Grid and preset models resolve
 * automatic geometry from the quote so stale custom dimensions never affect
 * an automatic request. Missing tables and unknown algorithms suppress the
 * estimate instead of implying a zero price.
 *
 * A grid calculation rounds the short edge to even at exact half ties. Its
 * two ceilings must stay separate to reproduce billed low and medium counts.
 */
function estimateSingleImageOutputTokens(
  rule: CreativeTokenEstimation,
  input: CreativeCostEstimateInput,
): number | null {
  const size = input.imageSize.trim()
  if (rule.algorithm === 'tier') {
    // Unknown resolution labels use the advertised default tier, matching
    // the server's treatment of a missing or automatic size.
    return rule.tiers?.[size.toUpperCase()] ?? rule.tiers?.[rule.default_size] ?? null
  }

  const automatic = !size || size.toLowerCase() === 'auto'
  // A custom dimension draft may precede a formatted size. Only use the
  // draft when the request is explicit and has both positive dimensions.
  const dimensions = automatic
    ? parsePixelDimensions(rule.default_size)
    : (parsePixelDimensions(size) ??
      (input.customWidth > 0 && input.customHeight > 0
        ? { width: input.customWidth, height: input.customHeight }
        : null))
  if (!dimensions) return null
  const { width, height } = dimensions
  const selected = input.quality.trim().toLowerCase()
  if (rule.algorithm === 'preset') {
    const presets =
      width !== height && rule.rectangular_presets ? rule.rectangular_presets : rule.presets
    // Automatic quality has no preset of its own. The same default is
    // applied by the server without changing the selected option.
    return presets?.[selected] ?? presets?.[rule.default_quality] ?? null
  }
  if (rule.algorithm !== 'grid' || !rule.grid) return null
  // Use the default for both grid spacing and the final multiplier when
  // quality is automatic or absent from the supported levels.
  const quality = Object.prototype.hasOwnProperty.call(rule.grid, selected)
    ? selected
    : rule.default_quality
  const axis = rule.grid[quality]
  if (!axis) return null
  const ratio = Math.max(width, height) / Math.min(width, height)
  const short = axis / ratio
  const floor = Math.floor(short)
  // Math.round always raises a half tie. Go rounds toward the even
  // neighbor, which changes the billable grid of some wide images.
  const shortAxis = short - floor === 0.5 ? floor + (floor % 2) : Math.round(short)
  // Apply the pixel offset before the first ceiling.
  const base = Math.ceil((axis * shortAxis * (2_000_000 + width * height)) / 4_000_000)
  // A missing quality factor leaves the base count unchanged. Round
  // again after scaling so fractional tokens never disappear.
  return Math.ceil(base * Math.max(1, rule.multipliers?.[quality] ?? 1))
}

/**
 * estimateCreativeTokenBuckets returns the multimodal usage for the submitted
 * controls or null if the browser cannot apply this route's rules. An empty
 * editing canvas still requires a reference before submission. A selected
 * canvas item does not become a reference during generation.
 *
 * Input and output image counts are subsets of aggregate counts. Animation
 * repeats the image output contribution only, leaving the prompt, source
 * images and reasoning allowance counted once per request.
 */
export function estimateCreativeTokenBuckets(
  input: CreativeCostEstimateInput,
): CreativeTokenBucketEstimate | null {
  const rule = input.option?.pricing?.token_estimation
  if (rule?.version !== 1 || !rule.thinking_tokens || !rule.default_size || !rule.default_quality) {
    return null
  }
  const perFrame = estimateSingleImageOutputTokens(rule, input)
  if (!perFrame || !Number.isFinite(perFrame) || perFrame < 0) return null
  const textTokens = estimatePromptTextTokens(input.prompt, rule.min_prompt_tokens)
  // Editing requires at least one source before the server will accept
  // the request. Inpainting additionally transmits a separate mask image.
  let refCount = input.operation === 'generate' ? 0 : Math.max(1, input.referenceCount)
  if (input.operation === 'inpaint') refCount += 1
  const perRef =
    input.imageSize.trim() === '512'
      ? (rule.reference_tokens_512 ?? rule.reference_tokens)
      : rule.reference_tokens
  const imageInputTokens = refCount * perRef
  const imageOutputTokens =
    perFrame * (input.outputFormat === 'gif' ? Math.max(1, input.frameCount) : 1)
  const level = input.thinkingLevel.trim().toLowerCase()
  // New levels inherit the server's generic reasoning allowance. A model
  // without a thinking control contributes no extra output tokens.
  const reasoning =
    level && level !== 'none' ? (rule.thinking_tokens[level] ?? rule.thinking_tokens.default) : 0
  if (![textTokens, imageInputTokens, imageOutputTokens, reasoning].every(Number.isFinite)) {
    return null
  }
  return {
    inputTokens: textTokens + imageInputTokens,
    outputTokens: imageOutputTokens + reasoning,
    imageInputTokens,
    imageOutputTokens,
  }
}

/**
 * estimateCreativeCostUSD computes the user-effective USD estimate for image,
 * per_request, or token pricing modes. No selection or an unreadable token
 * rule yields null, distinct from an explicitly free price.
 *
 * The browser receives rates with multipliers already applied. It subtracts
 * image subsets before charging text and only inherits a text rate when
 * the corresponding image rate is absent. Fixed image pricing still follows
 * the exact size, billing tier and legacy price fields in order.
 */
export function estimateCreativeCostUSD(input: CreativeCostEstimateInput): number | null {
  const option = input.option
  if (!option) return null
  const mode = resolveEffectivePricingMode(option)
  const pricing = option.pricing

  if (mode === 'token' && pricing) {
    const buckets = estimateCreativeTokenBuckets(input)
    if (!buckets) return null
    const textInputTokens = Math.max(0, buckets.inputTokens - buckets.imageInputTokens)
    const textOutputTokens = Math.max(0, buckets.outputTokens - buckets.imageOutputTokens)

    const inPer1M = Math.max(0, pricing.input_price_per_1m ?? 0)
    const outPer1M = Math.max(0, pricing.output_price_per_1m ?? 0)
    // Explicit zero image rates stay free. Only missing rates inherit the
    // text rate of the corresponding modality direction.
    const imgInPer1M =
      pricing.image_input_price_per_1m !== undefined
        ? Math.max(0, pricing.image_input_price_per_1m)
        : inPer1M
    const imgOutPer1M =
      pricing.image_output_price_per_1m !== undefined
        ? Math.max(0, pricing.image_output_price_per_1m)
        : outPer1M

    // The catalog quotes charges per million tokens.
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
  const sourceCost = (pricing?.input_price_per_image ?? 0) * input.referenceCount
  if (pricing?.image_prices_by_quality) {
    const quality =
      input.quality && input.quality !== 'auto'
        ? input.quality
        : input.operation === 'edit'
          ? 'medium'
          : 'low'
    const price = pricing.image_prices_by_quality[quality]?.[sizeKey.toUpperCase()]
    return price === undefined ? null : price + sourceCost
  }
  if (pricing?.image_prices) {
    if (sizeKey && pricing.image_prices[sizeKey] !== undefined) {
      return pricing.image_prices[sizeKey] * frames + sourceCost
    }
    const tier = classifyImageBillingTier(sizeKey)
    if (pricing.image_prices[tier] !== undefined) {
      return pricing.image_prices[tier] * frames + sourceCost
    }
    // A missing 512 entry inherits the 1K tier before the flat price,
    // matching the server's fixed image card lookup.
    if (tier === '512' && pricing.image_prices['1K'] !== undefined) {
      return pricing.image_prices['1K'] * frames
    }
    if (pricing.unit_price !== undefined) {
      return pricing.unit_price * frames
    }
  }

  // Legacy responses may omit the structured price map. Keep the fixed-size
  // fields available to those older catalogs.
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
