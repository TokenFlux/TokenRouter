package modelcatalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
)

// capabilities.go encodes optional capabilities and intersects reasoning
// controls, media geometry descriptions, and request conditions.
// Capability lists can be unknown or explicitly empty, and JSON must retain
// that difference when administrator rules are stored and returned. Media list
// encoding restores empty arrays omitted by ordinary omitempty serialization;
// interleaved reasoning accepts either a boolean declaration or a named field
// representation used by adapters.
//
// Shared route capabilities depend on both control choices and their request
// conditions. Effort choices are intersected, budget ranges use the largest
// minimum and smallest maximum, custom image bounds narrow to their shared
// envelope, and incompatible ranges disappear. Conditions combine thinking
// state and effort restrictions; contradictory states mark the affected
// parameter unavailable so Common can disable its capability.

// Image geometry mode labels distinguish tier-plus-aspect selection from fixed
// pixel presets and bounded custom dimensions across model families.
const (
	ImageSizeModeResolutionAndAspect = "resolution_and_aspect" // tier label with separate aspect ratio
	ImageSizeModePixelPresets        = "pixel_presets"         // discrete pixel or auto size presets
	ImageSizeModeCustomDimensions    = "custom_dimensions"     // bounded WIDTHxHEIGHT multiples and optional auto
)

// ReasoningOption describes a configurable toggle, effort choice, or token budget.
type ReasoningOption struct {
	Type string `json:"type"` // toggle, effort, or budget_tokens
	// Values enumerates effort levels; a nil element represents the provider's
	// default choice. Validate rejects Values for toggles and token budgets.
	Values []*string `json:"values,omitempty"`
	// Min and Max bound budget_tokens options and are absent for other control
	// types. Validate accepts Min down to -1, rejects negative Max, and checks
	// the ordering when both endpoints are supplied.
	Min *int `json:"min,omitempty"` // tokens
	Max *int `json:"max,omitempty"` // tokens
}

// Interleaved represents a boolean declaration or named reasoning output field.
type Interleaved struct {
	// Field names reasoning_content or reasoning_details in object encodings.
	// An empty field marshals as true to retain the catalog's boolean representation.
	Field string `json:"field,omitempty"`
}

// ParameterCondition limits a parameter to request states satisfying all
// supplied conditions.
type ParameterCondition struct {
	// Efforts and Thinking restrict the same request state and are combined
	// conjunctively by ForRequest. An empty Efforts list leaves effort
	// unrestricted; a nil Thinking value leaves the thinking state unrestricted.
	Efforts  []string `json:"efforts,omitempty"`  // allowed request effort values
	Thinking *bool    `json:"thinking,omitempty"` // required request thinking state
}

// ParameterConditions maps configurable sampling and tool parameters to
// request restrictions.
type ParameterConditions map[string]ParameterCondition

// CustomImageSizeCapabilities bounds arbitrary WIDTHxHEIGHT pixel dimensions
// accepted by image models with flexible geometry.
type CustomImageSizeCapabilities struct {
	AllowAuto      *bool   `json:"allow_auto,omitempty"`       // accepts the "auto" size keyword
	Step           int     `json:"step,omitempty"`             // required pixel multiple per axis
	MinWidth       int     `json:"min_width,omitempty"`        // minimum width in pixels
	MaxWidth       int     `json:"max_width,omitempty"`        // maximum width in pixels
	MinHeight      int     `json:"min_height,omitempty"`       // minimum height in pixels
	MaxHeight      int     `json:"max_height,omitempty"`       // maximum height in pixels
	MinPixels      int     `json:"min_pixels,omitempty"`       // minimum width*height pixel area
	MaxPixels      int     `json:"max_pixels,omitempty"`       // maximum width*height pixel area
	MaxAspectRatio float64 `json:"max_aspect_ratio,omitempty"` // maximum major-to-minor edge ratio
}

// ResponsesCapabilities declares optional native OpenAI Responses runtime
// features supported by a model route.
type ResponsesCapabilities struct {
	// PersistentReasoning, HostedClock, and VideoRead inherit when nil, while
	// explicit true and false values override lower-priority layers during Merge.
	PersistentReasoning *bool `json:"persistent_reasoning,omitempty"` // Responses persistent reasoning support
	HostedClock         *bool `json:"hosted_clock,omitempty"`         // hosted Responses clock tool support
	VideoRead           *bool `json:"video_read,omitempty"`           // client Responses video_read tool support
}

// MediaCapabilities contains media operations and parameters implemented by
// the adapters.
type MediaCapabilities struct {
	// VideoOperations, VideoParameters, ImageOperations, ImageSizes, AspectRatios,
	// Qualities, Complexities, Styles, BackgroundOptions, OutputFormats, and
	// InputFidelities inherit when nil. Populated empty lists clear the
	// corresponding choices during Merge, and MarshalJSON retains those clears as
	// empty arrays for administrator rule round trips.
	VideoOperations    []string                     `json:"video_operations,omitempty"`     // supported video operation names
	VideoParameters    []string                     `json:"video_parameters,omitempty"`     // supported video parameter names
	ImageOperations    []string                     `json:"image_operations,omitempty"`     // supported image operation names
	ImageSizeMode      *string                      `json:"image_size_mode,omitempty"`      // image geometry selection mode
	ImageSizes         []string                     `json:"image_sizes,omitempty"`          // supported size tiers or pixel presets
	CustomSize         *CustomImageSizeCapabilities `json:"custom_size,omitempty"`          // custom pixel dimension bounds
	AspectRatios       []string                     `json:"aspect_ratios,omitempty"`        // supported image aspect ratios
	Qualities          []string                     `json:"qualities,omitempty"`            // supported image quality names
	Complexities       []string                     `json:"complexities,omitempty"`         // supported image complexity names
	Styles             []string                     `json:"styles,omitempty"`               // supported image style names
	BackgroundOptions  []string                     `json:"background_options,omitempty"`   // supported image background choices
	OutputFormats      []string                     `json:"output_formats,omitempty"`       // supported selectable output formats
	OutputCompression  *bool                        `json:"output_compression,omitempty"`   // lossy output compression percentage support
	MaxReferenceImages *int                         `json:"max_reference_images,omitempty"` // maximum input image count
	MaxOutputCount     *int                         `json:"max_output_count,omitempty"`     // maximum output item count
	// InputFidelity declares whether the image parameter is supported. A false
	// value makes PrepareModelAttributeParameters remove input_fidelity from
	// OpenAI image tools.
	InputFidelity   *bool    `json:"input_fidelity,omitempty"`   // input_fidelity parameter support flag
	InputFidelities []string `json:"input_fidelities,omitempty"` // selectable input_fidelity level names
}

// AllowsAuto reports whether the spec explicitly enables the literal "auto"
// size keyword.
func (c *CustomImageSizeCapabilities) AllowsAuto() bool {
	return c != nil && c.AllowAuto != nil && *c.AllowAuto
}

// MarshalJSON encodes media capabilities while retaining populated empty
// lists as JSON arrays. Nil lists remain absent so persisted rules can inherit
// from their catalog or platform source on their next merge.
//
// Ordinary omitempty encoding removes both kinds of empty list. The encoder
// first produces the scalar representation, then restores arrays for each
// supplied empty list, including video controls. This lets administrator clears
// survive serialization and subsequent attribute resolution.
func (m MediaCapabilities) MarshalJSON() ([]byte, error) {
	// plain is the media representation used before restoring explicit empty lists.
	// Its distinct type prevents recursive marshaling while retaining the same
	// fields for the initial omitempty encoding.
	type plain MediaCapabilities
	body, err := json.Marshal(plain(m))
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	// Restore lists deliberately cleared by the administrator after omitempty
	// encoding, so their next merge replaces inherited choices with an empty set.
	for name, values := range map[string][]string{
		"image_operations": m.ImageOperations, "image_sizes": m.ImageSizes, "aspect_ratios": m.AspectRatios,
		"qualities": m.Qualities, "complexities": m.Complexities, "styles": m.Styles, "background_options": m.BackgroundOptions,
		"output_formats": m.OutputFormats, "input_fidelities": m.InputFidelities,
		"video_operations": m.VideoOperations, "video_parameters": m.VideoParameters,
	} {
		if values != nil && len(values) == 0 {
			fields[name] = json.RawMessage(`[]`)
		}
	}
	return json.Marshal(fields)
}

// MarshalJSON encodes interleaving as true when no output field is named.
// A named field produces an object representation so adapters can select the
// corresponding reasoning output format after decoding.
func (v Interleaved) MarshalJSON() ([]byte, error) {
	if v.Field == "" {
		return []byte("true"), nil
	}
	return json.Marshal(struct {
		Field string `json:"field"` // named reasoning output field
	}{v.Field})
}

// UnmarshalJSON reads the catalog's boolean true or a supported reasoning
// field object. False, null, and unknown field names are rejected; the receiver
// is updated after a recognized representation is decoded.
func (v *Interleaved) UnmarshalJSON(body []byte) error {
	if bytes.Equal(bytes.TrimSpace(body), []byte("true")) {
		v.Field = ""
		return nil
	}
	var value struct {
		Field string `json:"field"` // decoded reasoning output field
	}
	if err := json.Unmarshal(body, &value); err != nil {
		return err
	}
	if value.Field != "reasoning_content" && value.Field != "reasoning_details" {
		return fmt.Errorf("invalid interleaved reasoning field")
	}
	v.Field = value.Field
	return nil
}

// JSONSchemaDefinition describes the boolean-or-field wire format accepted by
// Interleaved.UnmarshalJSON for management API schema generation.
func (Interleaved) JSONSchemaDefinition() map[string]any {
	return map[string]any{
		"description": "Either boolean true or an object naming the interleaved reasoning field (reasoning_content or reasoning_details).",
		"anyOf": []map[string]any{
			{"const": true},
			{
				"type":                 "object",
				"required":             []string{"field"},
				"additionalProperties": false,
				"properties": map[string]any{
					"field": map[string]any{
						"type": "string",
						"enum": []string{"reasoning_content", "reasoning_details"},
					},
				},
			},
		},
	}
}

// OutputSupport reports declared support for one output modality. Nil means
// the catalog and overrides supplied no output declaration; an explicit empty
// list rejects every modality and remains distinct from missing information.
func (a Attributes) OutputSupport(modality string) *bool {
	if a.OutputModalities == nil {
		return nil
	}
	return valuePointer(slices.Contains(*a.OutputModalities, modality))
}

// OutputOnly reports whether the complete declared output set contains only
// the supplied modality. Unknown and empty declarations return false, keeping
// mixed text and image models eligible for ordinary text protocol handling.
func (a Attributes) OutputOnly(modality string) bool {
	return a.OutputModalities != nil && len(*a.OutputModalities) == 1 && (*a.OutputModalities)[0] == modality
}

// EffortSupport reports declared support for an effort level using the
// reasoning flag and available control options together. An explicit false
// reasoning flag rejects every effort, including choices still present in the
// option list.
//
// Nil ReasoningOptions returns unknown support, while an explicit empty list
// rejects the effort. A populated list accepts an exact nonnil effort value
// from an effort option; nil values denote provider defaults and therefore do
// not match an effort string.
func (a Attributes) EffortSupport(effort string) *bool {
	if a.Reasoning != nil && !*a.Reasoning {
		return valuePointer(false)
	}
	if a.ReasoningOptions == nil {
		return nil
	}
	for _, option := range *a.ReasoningOptions {
		if option.Type != "effort" {
			continue
		}
		for _, value := range option.Values {
			if value != nil && *value == effort {
				return valuePointer(true)
			}
		}
	}
	return valuePointer(false)
}

// Efforts returns configured nonnil effort strings in their declared order.
// Explicitly disabled reasoning returns nil, and provider default choices
// represented by nil pointers are omitted from the returned list.
func (a Attributes) Efforts() []string {
	if a.Reasoning != nil && !*a.Reasoning {
		return nil
	}
	var result []string
	if a.ReasoningOptions != nil {
		for _, option := range *a.ReasoningOptions {
			if option.Type == "effort" {
				for _, value := range option.Values {
					if value != nil {
						result = append(result, *value)
					}
				}
			}
		}
	}
	return result
}

// ReasoningBudget returns the first budget_tokens option's endpoints, or nil
// endpoints when no such option exists. The pointers belong to the attributes;
// callers treat them as read-only or clone before mutation.
func (a Attributes) ReasoningBudget() (minimum, maximum *int) {
	if a.ReasoningOptions != nil {
		for _, option := range *a.ReasoningOptions {
			if option.Type == "budget_tokens" {
				return option.Min, option.Max
			}
		}
	}
	return nil, nil
}

// DefaultEffort returns the declared default reasoning effort when reasoning
// remains enabled and the default is compatible with configured effort options.
// Disabled reasoning or an effort excluded by a narrowed ReasoningOptions list
// returns an empty string so callers fall back to available choices.
func (a Attributes) DefaultEffort() string {
	if a.Reasoning != nil && !*a.Reasoning {
		return ""
	}
	if a.DefaultReasoningEffort == nil || *a.DefaultReasoningEffort == "" {
		return ""
	}
	effort := *a.DefaultReasoningEffort
	if a.ReasoningOptions != nil {
		supported := a.Efforts()
		if len(supported) > 0 && !slices.Contains(supported, effort) {
			return ""
		}
	}
	return effort
}

// HasReasoningOption reports whether the configured controls include the
// requested kind.
func (a Attributes) HasReasoningOption(kind string) bool {
	return a.ReasoningOptions != nil && slices.ContainsFunc(*a.ReasoningOptions, func(option ReasoningOption) bool { return option.Type == kind })
}

// validateCapabilities rejects duplicate controls, unsupported effort names,
// inconsistent budgets, unknown conditional parameters, and negative media
// counts. Optional fields can remain unset, while explicit empty control lists
// and zero media counts are valid.
func validateCapabilities(a Attributes) error {
	if a.ReasoningOptions != nil {
		seen := map[string]bool{}
		for _, option := range *a.ReasoningOptions {
			if seen[option.Type] {
				return fmt.Errorf("duplicate reasoning option %q", option.Type)
			}
			seen[option.Type] = true
			switch option.Type {
			case "toggle":
				if option.Values != nil || option.Min != nil || option.Max != nil {
					return fmt.Errorf("toggle cannot declare effort values or budgets")
				}
			case "effort":
				if option.Min != nil || option.Max != nil {
					return fmt.Errorf("effort cannot declare a token budget")
				}
				values := map[string]bool{}
				for _, value := range option.Values {
					key := "null"
					if value != nil {
						key = *value
					}
					if !slices.Contains([]string{"null", "default", "none", "minimal", "low", "medium", "high", "xhigh", "max"}, key) || values[key] {
						return fmt.Errorf("invalid or duplicate reasoning effort %q", key)
					}
					values[key] = true
				}
			case "budget_tokens":
				if option.Values != nil || option.Min != nil && *option.Min < -1 || option.Max != nil && *option.Max < 0 || option.Min != nil && option.Max != nil && *option.Min > *option.Max {
					return fmt.Errorf("invalid reasoning token budget")
				}
			default:
				return fmt.Errorf("unknown reasoning option %q", option.Type)
			}
		}
	}
	if a.DefaultReasoningEffort != nil && *a.DefaultReasoningEffort != "" {
		if !slices.Contains([]string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}, *a.DefaultReasoningEffort) {
			return fmt.Errorf("invalid default reasoning effort %q", *a.DefaultReasoningEffort)
		}
	}
	if a.Conditions != nil {
		for key, condition := range *a.Conditions {
			if !slices.Contains([]string{"temperature", "top_p", "tool_call"}, key) {
				return fmt.Errorf("unsupported conditional capability %q", key)
			}
			for _, effort := range condition.Efforts {
				if !slices.Contains([]string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "default"}, effort) {
					return fmt.Errorf("invalid conditional reasoning effort %q", effort)
				}
			}
		}
	}
	if a.Media != nil {
		for _, limit := range []*int{a.Media.MaxReferenceImages, a.Media.MaxOutputCount} {
			if limit != nil && *limit < 0 {
				return fmt.Errorf("media limits must be nonnegative")
			}
		}
		if a.Media.ImageSizeMode != nil && *a.Media.ImageSizeMode != "" &&
			!slices.Contains([]string{ImageSizeModeResolutionAndAspect, ImageSizeModePixelPresets, ImageSizeModeCustomDimensions}, *a.Media.ImageSizeMode) {
			return fmt.Errorf("invalid image size mode %q", *a.Media.ImageSizeMode)
		}
		if a.Media.ImageOperations != nil {
			seen := map[string]bool{}
			for _, op := range a.Media.ImageOperations {
				if !slices.Contains([]string{"generate", "edit", "inpaint"}, op) || seen[op] {
					return fmt.Errorf("invalid or duplicate image operation %q", op)
				}
				seen[op] = true
			}
		}
		if err := validateCustomImageSize(a.Media.CustomSize); err != nil {
			return err
		}
	}
	return nil
}

// validateCustomImageSize checks custom dimension bounds for negative values,
// nonfinite or sub-unit aspect ratios, and inverted or mutually impossible
// width, height, and pixel-area intervals. Nil specs and zero bounds remain
// unset and valid.
func validateCustomImageSize(spec *CustomImageSizeCapabilities) error {
	if spec == nil {
		return nil
	}
	if math.IsNaN(spec.MaxAspectRatio) || math.IsInf(spec.MaxAspectRatio, 0) {
		return fmt.Errorf("custom image max_aspect_ratio must be finite")
	}
	if spec.Step < 0 || spec.MinWidth < 0 || spec.MaxWidth < 0 || spec.MinHeight < 0 || spec.MaxHeight < 0 || spec.MinPixels < 0 || spec.MaxPixels < 0 || spec.MaxAspectRatio < 0 {
		return fmt.Errorf("custom image size bounds must be nonnegative")
	}
	if spec.MaxAspectRatio > 0 && spec.MaxAspectRatio < 1 {
		return fmt.Errorf("custom image max_aspect_ratio must be at least 1")
	}
	if spec.MinWidth > 0 && spec.MaxWidth > 0 && spec.MinWidth > spec.MaxWidth {
		return fmt.Errorf("custom image min_width exceeds max_width")
	}
	if spec.MinHeight > 0 && spec.MaxHeight > 0 && spec.MinHeight > spec.MaxHeight {
		return fmt.Errorf("custom image min_height exceeds max_height")
	}
	if spec.MinPixels > 0 && spec.MaxPixels > 0 && spec.MinPixels > spec.MaxPixels {
		return fmt.Errorf("custom image min_pixels exceeds max_pixels")
	}
	if spec.MinWidth > 0 && spec.MinHeight > 0 && spec.MaxPixels > 0 && spec.MinWidth*spec.MinHeight > spec.MaxPixels {
		return fmt.Errorf("custom image minimum dimensions exceed max_pixels")
	}
	if spec.MaxWidth > 0 && spec.MaxHeight > 0 && spec.MinPixels > 0 && spec.MaxWidth*spec.MaxHeight < spec.MinPixels {
		return fmt.Errorf("custom image maximum dimensions fall below min_pixels")
	}
	if spec.MaxAspectRatio > 0 {
		if spec.MinWidth > 0 && spec.MaxHeight > 0 && float64(spec.MinWidth)/float64(spec.MaxHeight) > spec.MaxAspectRatio+1e-9 {
			return fmt.Errorf("custom image min_width and max_height conflict with max_aspect_ratio")
		}
		if spec.MinHeight > 0 && spec.MaxWidth > 0 && float64(spec.MinHeight)/float64(spec.MaxWidth) > spec.MaxAspectRatio+1e-9 {
			return fmt.Errorf("custom image min_height and max_width conflict with max_aspect_ratio")
		}
	}
	return nil
}

// commonReasoningOptions intersects controls declared by both routes and
// returns nil when either control list is unknown. An explicit empty list
// remains known and produces an empty intersection.
//
// Effort values retain the left route's order, including shared nil defaults.
// Budget endpoints are narrowed to the largest known minimum and smallest
// known maximum, and an empty budget range removes that control. Returned
// endpoint pointers and effort values can borrow their inputs; Common clones
// the final attributes before exposing mutable aggregate data.
func commonReasoningOptions(a, b *[]ReasoningOption) *[]ReasoningOption {
	if a == nil || b == nil {
		return nil
	}
	result := []ReasoningOption{}
	for _, left := range *a {
		for _, right := range *b {
			if left.Type != right.Type {
				continue
			}
			option := ReasoningOption{Type: left.Type}
			switch left.Type {
			case "effort":
				option.Values = []*string{}
				for _, value := range left.Values {
					if slices.ContainsFunc(right.Values, func(candidate *string) bool { return reflect.DeepEqual(value, candidate) }) {
						option.Values = append(option.Values, value)
					}
				}
			case "budget_tokens":
				option.Min = maximum(left.Min, right.Min)
				option.Max = MinimumLimit(left.Max, right.Max)
				if option.Min != nil && option.Max != nil && *option.Min > *option.Max {
					// Disjoint budget ranges offer no value executable on both
					// routes. Omit this control so the common attributes cannot
					// advertise an impossible budget.
					continue
				}
			}
			result = append(result, option)
		}
	}
	return &result
}

// commonConditions combines parameter restrictions and returns the names
// whose restrictions cannot coexist. With two unknown inputs it returns nil
// conditions; a restriction supplied by either known route is retained.
//
// Shared thinking requirements must agree, and populated effort requirements
// use their intersection. An empty effort requirement is unrestricted, so it
// adopts the other route's restriction. Contradictions remove the parameter's
// condition and report its name separately, allowing Common to disable that
// capability rather than interpreting a missing condition as unrestricted.
func commonConditions(a, b *ParameterConditions) (*ParameterConditions, []string) {
	result := ParameterConditions{}
	if a != nil {
		maps.Copy(result, *a)
	}
	var unavailable []string
	if b != nil {
		for key, condition := range *b {
			prior, exists := result[key]
			if !exists {
				result[key] = condition
				continue
			}
			if prior.Thinking != nil && condition.Thinking != nil && *prior.Thinking != *condition.Thinking {
				// Opposite thinking requirements cannot be satisfied by one
				// request. Report the parameter as unavailable so Common also
				// disables its capability flag.
				unavailable = append(unavailable, key)
				delete(result, key)
				continue
			}
			if prior.Thinking != nil {
				condition.Thinking = prior.Thinking
			}
			if len(prior.Efforts) > 0 {
				if len(condition.Efforts) == 0 {
					condition.Efforts = slices.Clone(prior.Efforts)
				} else {
					condition.Efforts = commonStrings(prior.Efforts, condition.Efforts)
					if len(condition.Efforts) == 0 {
						// Both routes constrain effort but have no accepted value
						// in common. Report the parameter for disabling instead of
						// leaving an unrestricted empty condition.
						unavailable = append(unavailable, key)
						delete(result, key)
						continue
					}
				}
			}
			result[key] = condition
		}
	}
	if a == nil && b == nil {
		return nil, nil
	}
	return &result, unavailable
}

// commonResponses combines native Responses capability flags across routes,
// treating absent declarations as unknown fields so explicit false rejections
// survive while wholly unknown intersections return nil.
func commonResponses(a, b *ResponsesCapabilities) *ResponsesCapabilities {
	if a == nil && b == nil {
		return nil
	}
	if a == nil {
		a = &ResponsesCapabilities{}
	}
	if b == nil {
		b = &ResponsesCapabilities{}
	}
	result := ResponsesCapabilities{
		PersistentReasoning: commonBool(a.PersistentReasoning, b.PersistentReasoning),
		HostedClock:         commonBool(a.HostedClock, b.HostedClock),
		VideoRead:           commonBool(a.VideoRead, b.VideoRead),
	}
	if result == (ResponsesCapabilities{}) {
		return nil
	}
	return &result
}

// commonMedia combines known media choices and limits through the same
// helpers used by Common. Either unknown media input returns nil; the result
// can borrow count pointers until the final attribute clone.
func commonMedia(a, b *MediaCapabilities) *MediaCapabilities {
	if a == nil || b == nil {
		return nil
	}
	var sizeMode *string
	if a.ImageSizeMode != nil && b.ImageSizeMode != nil && *a.ImageSizeMode == *b.ImageSizeMode {
		sizeMode = a.ImageSizeMode
	}
	return &MediaCapabilities{
		VideoOperations: commonStrings(a.VideoOperations, b.VideoOperations), VideoParameters: commonStrings(a.VideoParameters, b.VideoParameters),
		ImageOperations: commonStrings(a.ImageOperations, b.ImageOperations), ImageSizeMode: sizeMode,
		ImageSizes: commonStrings(a.ImageSizes, b.ImageSizes), CustomSize: commonCustomImageSize(a.CustomSize, b.CustomSize),
		AspectRatios: commonStrings(a.AspectRatios, b.AspectRatios), Qualities: commonStrings(a.Qualities, b.Qualities),
		Complexities: commonStrings(a.Complexities, b.Complexities), Styles: commonStrings(a.Styles, b.Styles),
		BackgroundOptions: commonStrings(a.BackgroundOptions, b.BackgroundOptions),
		OutputFormats:     commonStrings(a.OutputFormats, b.OutputFormats), OutputCompression: commonBool(a.OutputCompression, b.OutputCompression),
		MaxReferenceImages: MinimumLimit(a.MaxReferenceImages, b.MaxReferenceImages), MaxOutputCount: MinimumLimit(a.MaxOutputCount, b.MaxOutputCount),
		InputFidelity: commonBool(a.InputFidelity, b.InputFidelity), InputFidelities: commonStrings(a.InputFidelities, b.InputFidelities),
	}
}

// commonCustomImageSize narrows two custom dimension envelopes to the shared
// bounds valid across both routes. Missing specs or mutually disjoint width,
// height, or pixel-area intervals return nil so Common omits custom_size.
func commonCustomImageSize(a, b *CustomImageSizeCapabilities) *CustomImageSizeCapabilities {
	if a == nil || b == nil {
		return nil
	}
	result := CustomImageSizeCapabilities{
		AllowAuto:      commonBool(a.AllowAuto, b.AllowAuto),
		Step:           max(a.Step, b.Step),
		MinWidth:       max(a.MinWidth, b.MinWidth),
		MaxWidth:       minPositiveInt(a.MaxWidth, b.MaxWidth),
		MinHeight:      max(a.MinHeight, b.MinHeight),
		MaxHeight:      minPositiveInt(a.MaxHeight, b.MaxHeight),
		MinPixels:      max(a.MinPixels, b.MinPixels),
		MaxPixels:      minPositiveInt(a.MaxPixels, b.MaxPixels),
		MaxAspectRatio: minPositiveFloat(a.MaxAspectRatio, b.MaxAspectRatio),
	}
	if err := validateCustomImageSize(&result); err != nil {
		// Disjoint width, height, or area bounds leave no custom size executable on
		// both routes, so omit custom_size from the shared intersection.
		return nil
	}
	return &result
}

// minPositiveInt returns the smaller positive bound, treating zero as unset.
func minPositiveInt(a, b int) int {
	if a <= 0 {
		return b
	}
	if b <= 0 || a < b {
		return a
	}
	return b
}

// minPositiveFloat returns the smaller positive ratio, treating zero as unset.
func minPositiveFloat(a, b float64) float64 {
	if a <= 0 {
		return b
	}
	if b <= 0 || a < b {
		return a
	}
	return b
}

// commonStrings intersects known lists in the left input's order using new
// slice storage. Either nil input makes the result unknown; populated lists
// with no common value retain an empty result.
func commonStrings(a, b []string) []string {
	if a == nil || b == nil {
		return nil
	}
	return *IntersectStrings(&a, &b)
}

// maximum selects the larger known endpoint, borrowing its input pointer.
// A nil endpoint is unknown, so the other endpoint wins; callers copy the
// selected pointer before exposing mutable attributes.
func maximum(a, b *int) *int {
	if a == nil || b != nil && *b > *a {
		return b
	}
	return a
}

// valuePointer returns a pointer to a copied value for optional attributes.
func valuePointer[T any](value T) *T { return &value }
