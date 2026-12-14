import type { LocalizedUpdate } from '@/i18n/content'

// modelAttributes.types.ts defines catalog capabilities and the values used by attribute
// editors. Omitted attributes represent unknown or inherited information, while explicit
// false values and empty arrays remain meaningful when consumers display capabilities
// across eligible model routes.

// ReasoningOption describes an available reasoning control and its selectable values or
// bounds.
export interface ReasoningOption {
  type: 'toggle' | 'effort' | 'budget_tokens' // Reasoning control format.
  // A null effort choice leaves the request without an explicit effort so the upstream
  // provider chooses its behavior.
  values?: (string | null)[] // Selectable reasoning control values.
  min?: number // Minimum permitted value.
  max?: number // Maximum permitted value.
}

// ParameterCondition restricts a capability to particular reasoning efforts or thinking
// modes.
export interface ParameterCondition {
  efforts?: string[] // Permitted reasoning effort values.
  thinking?: boolean // Required thinking mode.
}

// CustomImageSizeCapabilities bounds arbitrary pixel dimensions accepted by models whose size
// parameter takes WIDTHxHEIGHT strings.
export interface CustomImageSizeCapabilities {
  allow_auto?: boolean // Accepts the "auto" size keyword.
  step?: number // Required pixel divisor per axis.
  min_width?: number // Minimum width in pixels.
  max_width?: number // Maximum width in pixels.
  min_height?: number // Minimum height in pixels.
  max_height?: number // Maximum height in pixels.
  min_pixels?: number // Minimum width*height pixel area.
  max_pixels?: number // Maximum width*height pixel area.
  max_aspect_ratio?: number // Maximum major-to-minor edge ratio.
}

// ResponsesCapabilities describes optional native OpenAI Responses runtime capabilities
// configurable per model route.
export interface ResponsesCapabilities {
  persistent_reasoning?: boolean // Responses persistent reasoning support.
  hosted_clock?: boolean // Hosted Responses clock tool support.
  video_read?: boolean // Client Responses video_read tool support.
}

// MediaCapabilities describes supported media operations, output formats, and generation
// limits.
export interface MediaCapabilities {
  video_operations?: string[] // Supported video operations.
  video_parameters?: string[] // Supported video parameters.
  image_operations?: string[] // Supported image operations.
  image_size_mode?: 'resolution_and_aspect' | 'pixel_presets' | 'custom_dimensions' // Image geometry mode.
  image_sizes?: string[] // Supported image resolutions or pixel presets.
  custom_size?: CustomImageSizeCapabilities // Custom pixel dimension bounds.
  aspect_ratios?: string[] // Supported aspect ratios.
  qualities?: string[] // Supported quality levels.
  complexities?: string[] // Supported complexity levels.
  styles?: string[] // Supported style choices.
  background_options?: string[] // Supported background modes.
  output_formats?: string[] // Supported output formats.
  output_compression?: boolean // Lossy output compression percentage support.
  max_reference_images?: number // Maximum reference images.
  max_output_count?: number // Maximum output count.
  input_fidelity?: boolean // Input fidelity support.
  input_fidelities?: string[] // Selectable input fidelity levels.
}

// ModelAttributes describes known model capabilities, context limits, and conditional
// parameter support.
export interface ModelAttributes {
  search_terms?: string[] // Additional searchable text.
  display_name_localization?: LocalizedUpdate<string> // Display name localization.
  display_name?: string // Human-readable display name.
  context?: number // Context token capacity.
  input_limit?: number // Input token ceiling.
  output_limit?: number // Output token ceiling.
  input_modalities?: string[] // Accepted input media.
  output_modalities?: string[] // Produced output media.
  reasoning?: boolean // Reasoning capability support.
  tool_call?: boolean // Tool-calling capability support.
  structured_output?: boolean // Structured output support.
  temperature?: boolean // Temperature parameter support.
  top_p?: boolean // Top-p parameter support.
  default_reasoning_effort?: string // Declared default reasoning effort.
  reasoning_options?: ReasoningOption[] // Available reasoning controls.
  interleaved?:
    | true
    | {
        field: 'reasoning_content' | 'reasoning_details' // Upstream reasoning field.
      } // Interleaved reasoning representation.
  conditions?: Partial<Record<ConditionalCapability, ParameterCondition>> // Conditional capability requirements.
  responses?: ResponsesCapabilities // Native OpenAI Responses capabilities.
  media?: MediaCapabilities // Media generation capabilities.
  attachment?: boolean // Attachment input support.
  route_differences?: boolean // Differing route capabilities.
}

// attributeCapabilities lists the boolean model features rendered by capability editors
// and marketplace summaries.
export const attributeCapabilities = [
  'reasoning',
  'tool_call',
  'structured_output',
  'temperature',
  'top_p',
  'attachment',
] as const

// attributeLimits lists token capacity fields edited as numeric bounds in model attribute
// forms.
export const attributeLimits = ['context', 'input_limit', 'output_limit'] as const

// attributeModalities lists accepted media labels for model input and output capability
// selectors.
export const attributeModalities = ['text', 'image', 'audio', 'video', 'pdf'] as const

// reasoningEfforts lists effort labels accepted by backend validation and offered by the
// reasoning editor.
export const reasoningEfforts = [
  'default',
  'none',
  'minimal',
  'low',
  'medium',
  'high',
  'xhigh',
  'max',
] as const

// conditionalCapabilities identifies model parameters whose support can depend on
// selected reasoning settings.
export const conditionalCapabilities = ['temperature', 'top_p', 'tool_call'] as const

// ConditionalCapability names a capability whose availability depends on reasoning
// configuration.
export type ConditionalCapability = (typeof conditionalCapabilities)[number]

// defaultReasoningEfforts lists effort labels accepted as a model's declared default reasoning
// effort by backend capability validation.
export const defaultReasoningEfforts = [
  'none',
  'minimal',
  'low',
  'medium',
  'high',
  'xhigh',
  'max',
] as const

// imageOperations lists the canonical image generation operations accepted by backend validation.
export const imageOperations = ['generate', 'edit', 'inpaint'] as const

// imageSizeModes lists the geometry selection modes supported by image generation models.
export const imageSizeModes = [
  'resolution_and_aspect',
  'pixel_presets',
  'custom_dimensions',
] as const

// customImageSizeLimitFields lists the numeric dimension bounds edited inside media.custom_size.
export const customImageSizeLimitFields = [
  'step',
  'min_width',
  'max_width',
  'min_height',
  'max_height',
  'min_pixels',
  'max_pixels',
  'max_aspect_ratio',
] as const

// mediaListFields groups the media attributes edited as selectable lists in model
// capability forms.
export const mediaListFields = [
  'image_sizes',
  'aspect_ratios',
  'qualities',
  'complexities',
  'styles',
  'background_options',
  'output_formats',
  'input_fidelities',
  'video_operations',
  'video_parameters',
] as const

// responsesCapabilityFields lists the boolean native OpenAI Responses capabilities edited in
// model attribute forms and rendered in attribute summaries.
export const responsesCapabilityFields = [
  'persistent_reasoning',
  'hosted_clock',
  'video_read',
] as const

// ResponsesCapabilityField names a boolean capability inside ModelAttributes.responses.
export type ResponsesCapabilityField = (typeof responsesCapabilityFields)[number]

// mediaLimitFields identifies numeric media generation limits displayed and edited by
// model capability forms.
export const mediaLimitFields = ['max_reference_images', 'max_output_count'] as const

// ModelAttributePresentation summarizes route attributes and distinct capability variants
// for public display.
export interface ModelAttributePresentation extends ModelAttributes {
  // Variants retain distinct attribute combinations, including unknown route fields, so
  // display consumers can explain alternatives without inferring universal support.
  variants?: ModelAttributes[] // Distinct route capability combinations.
}
