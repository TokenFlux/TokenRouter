package modelcatalog

import (
	"maps"
	"slices"
)

// attributes_clone.go copies nested model attributes and applies populated
// Responses and media patch fields.
// Request attributes contain nested slices and pointers that consumers may
// change after resolving a route. Copying each populated value keeps those
// changes separate from the catalog and from other requests, including empty
// lists that record an administrator's cleared capability.
//
// Responses and media patches distinguish leaving a field unset from replacing
// it with an explicit boolean or empty list. Their intermediate results can
// borrow values from either input, and Merge detaches those values before
// exposing its result. Source tracking uses populated field names so an
// explicit clear receives the patch's source label just as a positive choice does.

// Clone returns independently mutable attributes, including nested conditions,
// Responses flags, media options, reasoning choices, and string translations.
// Nil values and populated empty slices retain their distinct meanings for
// inheritance and explicit administrator overrides.
func (a Attributes) Clone() Attributes {
	a.DisplayName = clonePointer(a.DisplayName)
	a.Context = clonePointer(a.Context)
	a.InputLimit = clonePointer(a.InputLimit)
	a.OutputLimit = clonePointer(a.OutputLimit)
	a.Reasoning = clonePointer(a.Reasoning)
	a.ToolCall = clonePointer(a.ToolCall)
	a.StructuredOutput = clonePointer(a.StructuredOutput)
	a.Temperature = clonePointer(a.Temperature)
	a.Attachment = clonePointer(a.Attachment)
	if a.ServiceTiers != nil {
		a.ServiceTiers = valuePointer(slices.Clone(*a.ServiceTiers))
	}
	a.TopP = clonePointer(a.TopP)
	a.DefaultReasoningEffort = clonePointer(a.DefaultReasoningEffort)
	a.Interleaved = clonePointer(a.Interleaved)
	if a.InputModalities != nil {
		a.InputModalities = valuePointer(slices.Clone(*a.InputModalities))
	}
	if a.OutputModalities != nil {
		a.OutputModalities = valuePointer(slices.Clone(*a.OutputModalities))
	}
	if a.DisplayNameLocalization != nil {
		copy := *a.DisplayNameLocalization
		copy.SourceLocale = clonePointer(copy.SourceLocale)
		copy.Translations = maps.Clone(copy.Translations)
		copy.ReviewedLocales = slices.Clone(copy.ReviewedLocales)
		copy.DeletedLocales = slices.Clone(copy.DeletedLocales)
		a.DisplayNameLocalization = &copy
	}
	if a.ReasoningOptions != nil {
		options := slices.Clone(*a.ReasoningOptions)
		for i := range options {
			options[i].Values = slices.Clone(options[i].Values)
			for j, value := range options[i].Values {
				options[i].Values[j] = clonePointer(value)
			}
			options[i].Min = clonePointer(options[i].Min)
			options[i].Max = clonePointer(options[i].Max)
		}
		a.ReasoningOptions = &options
	}
	if a.Conditions != nil {
		conditions := maps.Clone(*a.Conditions)
		for key, condition := range conditions {
			condition.Efforts = slices.Clone(condition.Efforts)
			condition.Thinking = clonePointer(condition.Thinking)
			conditions[key] = condition
		}
		a.Conditions = &conditions
	}
	if a.Responses != nil {
		responses := *a.Responses
		responses.PersistentReasoning = clonePointer(responses.PersistentReasoning)
		responses.HostedClock = clonePointer(responses.HostedClock)
		responses.VideoRead = clonePointer(responses.VideoRead)
		a.Responses = &responses
	}
	if a.Media != nil {
		media := *a.Media
		media.VideoOperations = slices.Clone(media.VideoOperations)
		media.VideoParameters = slices.Clone(media.VideoParameters)
		media.ImageOperations = slices.Clone(media.ImageOperations)
		media.ImageSizeMode = clonePointer(media.ImageSizeMode)
		media.ImageSizes = slices.Clone(media.ImageSizes)
		if media.CustomSize != nil {
			copiedCustom := *media.CustomSize
			copiedCustom.AllowAuto = clonePointer(copiedCustom.AllowAuto)
			media.CustomSize = &copiedCustom
		}
		media.AspectRatios = slices.Clone(media.AspectRatios)
		media.Qualities = slices.Clone(media.Qualities)
		media.Complexities = slices.Clone(media.Complexities)
		media.Styles = slices.Clone(media.Styles)
		media.BackgroundOptions = slices.Clone(media.BackgroundOptions)
		media.OutputFormats = slices.Clone(media.OutputFormats)
		media.OutputCompression = clonePointer(media.OutputCompression)
		media.MaxReferenceImages = clonePointer(media.MaxReferenceImages)
		media.MaxOutputCount = clonePointer(media.MaxOutputCount)
		media.InputFidelity = clonePointer(media.InputFidelity)
		media.InputFidelities = slices.Clone(media.InputFidelities)
		a.Media = &media
	}
	return a
}

// clonePointer copies a populated pointed value and preserves nil inputs.
// The copy is shallow for T values containing references; callers copy their
// nested collections separately when independent mutation is needed.
func clonePointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	return valuePointer(*value)
}

// mergeResponses overlays populated native Responses capability flags from
// patch onto base while keeping nil patch fields inherited from base.
// Nil inputs return the other pointer directly until Merge clones the result.
func mergeResponses(base, patch *ResponsesCapabilities) *ResponsesCapabilities {
	if patch == nil {
		return base
	}
	if base == nil {
		return patch
	}
	result := *base
	if patch.PersistentReasoning != nil {
		result.PersistentReasoning = patch.PersistentReasoning
	}
	if patch.HostedClock != nil {
		result.HostedClock = patch.HostedClock
	}
	if patch.VideoRead != nil {
		result.VideoRead = patch.VideoRead
	}
	return &result
}

// FillMissingResponses copies only unset Responses capability flags from
// fallback into base and returns detached capabilities together with the JSON
// names of fields newly populated from fallback. Explicit false booleans on
// base remain authoritative and block fallback values.
func FillMissingResponses(base, fallback *ResponsesCapabilities) (*ResponsesCapabilities, []string) {
	if fallback == nil {
		if base == nil {
			return nil, nil
		}
		cloned := (Attributes{Responses: base}).Clone()
		return cloned.Responses, nil
	}
	known := map[string]struct{}{}
	if base != nil {
		for _, field := range base.FieldNames() {
			known[field] = struct{}{}
		}
	}
	var filled []string
	for _, field := range fallback.FieldNames() {
		if _, exists := known[field]; !exists {
			filled = append(filled, field)
		}
	}
	merged := Merge(Attributes{Responses: fallback}, Attributes{Responses: base})
	return merged.Responses, filled
}

// mergeMedia applies populated media fields, keeping inherited fields from
// base when the patch omits them. A supplied empty slice replaces the prior
// choices, so clearing supported sizes remains distinct from leaving sizes
// unchanged.
//
// A nil input can return the other input directly, and populated inputs
// contribute their slice and pointer values to a shallow result. Merge calls
// Clone afterward to detach those references before returning attributes to
// consumers that modify their request or display data.
func mergeMedia(base, patch *MediaCapabilities) *MediaCapabilities {
	if patch == nil {
		return base
	}
	if base == nil {
		return patch
	}
	result := *base
	if patch.VideoOperations != nil {
		result.VideoOperations = patch.VideoOperations
	}
	if patch.VideoParameters != nil {
		result.VideoParameters = patch.VideoParameters
	}
	if patch.ImageOperations != nil {
		result.ImageOperations = patch.ImageOperations
	}
	if patch.ImageSizeMode != nil {
		result.ImageSizeMode = patch.ImageSizeMode
	}
	if patch.ImageSizes != nil {
		result.ImageSizes = patch.ImageSizes
	}
	if patch.CustomSize != nil {
		result.CustomSize = mergeCustomImageSize(base.CustomSize, patch.CustomSize)
	}
	if patch.AspectRatios != nil {
		result.AspectRatios = patch.AspectRatios
	}
	if patch.Qualities != nil {
		result.Qualities = patch.Qualities
	}
	if patch.Complexities != nil {
		result.Complexities = patch.Complexities
	}
	if patch.Styles != nil {
		result.Styles = patch.Styles
	}
	if patch.BackgroundOptions != nil {
		result.BackgroundOptions = patch.BackgroundOptions
	}
	if patch.OutputFormats != nil {
		result.OutputFormats = patch.OutputFormats
	}
	if patch.OutputCompression != nil {
		result.OutputCompression = patch.OutputCompression
	}
	if patch.MaxReferenceImages != nil {
		result.MaxReferenceImages = patch.MaxReferenceImages
	}
	if patch.MaxOutputCount != nil {
		result.MaxOutputCount = patch.MaxOutputCount
	}
	if patch.InputFidelity != nil {
		result.InputFidelity = patch.InputFidelity
	}
	if patch.InputFidelities != nil {
		result.InputFidelities = patch.InputFidelities
	}
	return &result
}

// mergeCustomImageSize overlays populated custom-dimension bounds from patch
// onto base for partial administrator overrides. Nil inputs return the other
// spec directly, while omitted numeric fields and nil AllowAuto retain
// inherited values from base.
func mergeCustomImageSize(base, patch *CustomImageSizeCapabilities) *CustomImageSizeCapabilities {
	if patch == nil {
		return base
	}
	if base == nil {
		return patch
	}
	result := *base
	if patch.AllowAuto != nil {
		result.AllowAuto = patch.AllowAuto
	}
	if patch.Step > 0 {
		result.Step = patch.Step
	}
	if patch.MinWidth > 0 {
		result.MinWidth = patch.MinWidth
	}
	if patch.MaxWidth > 0 {
		result.MaxWidth = patch.MaxWidth
	}
	if patch.MinHeight > 0 {
		result.MinHeight = patch.MinHeight
	}
	if patch.MaxHeight > 0 {
		result.MaxHeight = patch.MaxHeight
	}
	if patch.MinPixels > 0 {
		result.MinPixels = patch.MinPixels
	}
	if patch.MaxPixels > 0 {
		result.MaxPixels = patch.MaxPixels
	}
	if patch.MaxAspectRatio > 0 {
		result.MaxAspectRatio = patch.MaxAspectRatio
	}
	return &result
}

// FillMissingMedia copies only unset fields from fallback into base and returns
// detached media capabilities together with the JSON names of fields newly
// populated from fallback. Explicit empty slices and false booleans on base
// remain authoritative and block fallback values.
func FillMissingMedia(base, fallback *MediaCapabilities) (*MediaCapabilities, []string) {
	if fallback == nil {
		if base == nil {
			return nil, nil
		}
		cloned := (Attributes{Media: base}).Clone()
		return cloned.Media, nil
	}
	known := map[string]struct{}{}
	if base != nil {
		for _, field := range base.FieldNames() {
			known[field] = struct{}{}
		}
	}
	var filled []string
	for _, field := range fallback.FieldNames() {
		if _, exists := known[field]; !exists {
			filled = append(filled, field)
		}
	}
	merged := Merge(Attributes{Media: fallback}, Attributes{Media: base})
	return merged.Media, filled
}

// FieldNames returns populated attribute JSON names for supplement precedence
// and resolution source tracking. Every non-nil field pointer contributes a
// name, including pointers to nil collections, while nil fields inherit their
// existing values and sources.
func (a Attributes) FieldNames() []string {
	var names []string
	if a.DisplayNameLocalization != nil {
		names = append(names, "display_name_localization")
	}
	if a.DisplayName != nil {
		names = append(names, "display_name")
	}
	if a.Context != nil {
		names = append(names, "context")
	}
	if a.InputLimit != nil {
		names = append(names, "input_limit")
	}
	if a.OutputLimit != nil {
		names = append(names, "output_limit")
	}
	if a.InputModalities != nil {
		names = append(names, "input_modalities")
	}
	if a.OutputModalities != nil {
		names = append(names, "output_modalities")
	}
	if a.Reasoning != nil {
		names = append(names, "reasoning")
	}
	if a.ToolCall != nil {
		names = append(names, "tool_call")
	}
	if a.StructuredOutput != nil {
		names = append(names, "structured_output")
	}
	if a.Temperature != nil {
		names = append(names, "temperature")
	}
	if a.Attachment != nil {
		names = append(names, "attachment")
	}
	if a.ServiceTiers != nil {
		names = append(names, "service_tier")
	}
	if a.TopP != nil {
		names = append(names, "top_p")
	}
	if a.DefaultReasoningEffort != nil {
		names = append(names, "default_reasoning_effort")
	}
	if a.ReasoningOptions != nil {
		names = append(names, "reasoning_options")
	}
	if a.Interleaved != nil {
		names = append(names, "interleaved")
	}
	if a.Conditions != nil {
		names = append(names, "conditions")
	}
	if a.Responses != nil {
		names = append(names, "responses")
	}
	if a.Media != nil {
		names = append(names, "media")
	}
	return names
}

// FieldNames returns populated native Responses capability JSON names for
// per-field source tracking while leaving nil pointers inherited.
func (r ResponsesCapabilities) FieldNames() []string {
	var names []string
	if r.PersistentReasoning != nil {
		names = append(names, "persistent_reasoning")
	}
	if r.HostedClock != nil {
		names = append(names, "hosted_clock")
	}
	if r.VideoRead != nil {
		names = append(names, "video_read")
	}
	return names
}

// FieldNames returns populated media JSON names for per-field source tracking.
// Empty slices contribute their names because they clear capabilities, while
// nil slices and pointers leave the inherited media fields unchanged.
func (m MediaCapabilities) FieldNames() []string {
	var names []string
	if m.VideoOperations != nil {
		names = append(names, "video_operations")
	}
	if m.VideoParameters != nil {
		names = append(names, "video_parameters")
	}
	if m.ImageOperations != nil {
		names = append(names, "image_operations")
	}
	if m.ImageSizeMode != nil {
		names = append(names, "image_size_mode")
	}
	if m.ImageSizes != nil {
		names = append(names, "image_sizes")
	}
	if m.CustomSize != nil {
		names = append(names, "custom_size")
	}
	if m.AspectRatios != nil {
		names = append(names, "aspect_ratios")
	}
	if m.Qualities != nil {
		names = append(names, "qualities")
	}
	if m.Complexities != nil {
		names = append(names, "complexities")
	}
	if m.Styles != nil {
		names = append(names, "styles")
	}
	if m.BackgroundOptions != nil {
		names = append(names, "background_options")
	}
	if m.OutputFormats != nil {
		names = append(names, "output_formats")
	}
	if m.OutputCompression != nil {
		names = append(names, "output_compression")
	}
	if m.MaxReferenceImages != nil {
		names = append(names, "max_reference_images")
	}
	if m.MaxOutputCount != nil {
		names = append(names, "max_output_count")
	}
	if m.InputFidelity != nil {
		names = append(names, "input_fidelity")
	}
	if m.InputFidelities != nil {
		names = append(names, "input_fidelities")
	}
	return names
}
