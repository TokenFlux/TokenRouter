package httpapi

import (
	"context"
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// models_codex.go projects the confirmed capabilities of Responses routes
// into Codex's picker. Remote entries replace bundled model metadata, so
// tool selections and instructions are deliberately limited to known values.

// codexModel is an explicit allowlist. In particular, neither provider
// metadata nor model-defined permission and approval rules pass through.
type codexModel struct {
	Slug           string                `json:"slug"`                              // public request identity
	DisplayName    string                `json:"display_name"`                      // picker label
	Visibility     string                `json:"visibility"`                        // list in the picker
	SupportedInAPI bool                  `json:"supported_in_api"`                  // visible to API Key clients
	Priority       int                   `json:"priority"`                          // zero-based public order
	Levels         []codexReasoningLevel `json:"supported_reasoning_levels"`        // selectable efforts
	Shell          string                `json:"shell_type"`                        // client execution interface
	Verbosity      bool                  `json:"support_verbosity"`                 // required, conservatively false
	Truncation     codexTruncation       `json:"truncation_policy"`                 // tool output budget
	Tools          []string              `json:"experimental_supported_tools"`      // no experimental opt-ins
	ModelMessages  codexModelMessages    `json:"model_messages"`                    // trusted instructions
	Context        int                   `json:"context_window"`                    // common input window
	Modalities     []string              `json:"input_modalities"`                  // Codex input vocabulary
	DefaultEffort  string                `json:"default_reasoning_level,omitempty"` // unanimous supported default
	Patch          string                `json:"apply_patch_tool_type"`             // custom tool or gateway adaptation
}

// codexReasoningLevel pairs a selectable wire effort with its picker description.
type codexReasoningLevel struct {
	Effort      string `json:"effort"`      // Responses reasoning effort
	Description string `json:"description"` // short client-facing description
}

// codexTruncation bounds tool output separately from the model context.
type codexTruncation struct {
	Mode  string `json:"mode"`  // unit of the limit
	Limit int    `json:"limit"` // maximum retained units
}

// codexModelMessages contains the sole instruction source for a model.
type codexModelMessages struct {
	Instructions string `json:"instructions_template"` // literal base instructions
}

// codexRoute associates a pinned resolution with its provider's effort rules.
type codexRoute struct {
	resolution modelrules.Resolution         // effective attributes and encoding rules
	scope      *routing.CatalogueEffortScope // nil for ordinary providers
}

// codexModelForRequest resolves only the routes that handle Responses turns.
// Keep aliases, group prefixes, and profile references separate from the
// actual target used to select the instruction template.
func codexModelForRequest(ctx context.Context, group *routing.Group, public string, model routing.RequestableModel) (codexModel, bool, error) {
	session := routing.ModelAttributesFromContext(ctx)
	var routes []codexRoute
	for _, route := range model.Routes {
		if route.Target.ClientProtocol != string(protocol.ProtocolOpenAIResponses) {
			continue
		}
		resolved, err := session.ResolveDisplayRoute(ctx, group.ID, route.Target)
		if err != nil {
			return codexModel{}, false, err
		}
		routes = append(routes, codexRoute{resolution: resolved, scope: route.Efforts})
	}
	if !codexRoutesAllow(routes, "") {
		return codexModel{}, false, nil
	}
	// Only selectable branches contribute to the window, modalities or template.
	// In particular, an unavailable override must not constrain ordinary turns.
	levels := codexEfforts(group.EffortPolicy(), model.ID, routes)
	var values []modelcatalog.Attributes
	var instructions string
	for _, route := range routes {
		if !route.reachable(levels) {
			continue
		}
		resolved := route.resolution
		attrs := resolved.Attributes
		if !resolved.SupportsResponsesAudio() && containsModality(attrs.InputModalities, "audio") {
			inputs := slices.DeleteFunc(slices.Clone(*attrs.InputModalities), func(v string) bool { return v == "audio" })
			attrs.InputModalities = &inputs
		}
		prompt := codexInstructions(resolved)
		if len(values) == 0 {
			instructions = prompt
		} else if instructions != prompt {
			instructions = openai.NeutralCodingInstructions
		}
		values = append(values, attrs)
	}
	common, _ := modelcatalog.Common(values)
	window := modelcatalog.MinimumLimit(common.Context, common.InputLimit)
	if window == nil || *window <= 0 {
		return codexModel{}, false, nil
	}
	entry := codexModel{
		Slug:           public,
		DisplayName:    public,
		Visibility:     "list",
		SupportedInAPI: true,
		Levels:         levels,
		Shell:          "shell_command",
		Truncation:     codexTruncation{Mode: "tokens", Limit: 10000},
		Tools:          []string{},
		ModelMessages:  codexModelMessages{Instructions: instructions},
		Context:        *window,
		Patch:          "freeform",
	}
	if public == model.ID && common.DisplayName != nil && strings.TrimSpace(*common.DisplayName) != "" {
		entry.DisplayName = *common.DisplayName
	}
	for _, input := range []string{"text", "image", "audio"} {
		if containsModality(common.InputModalities, input) {
			entry.Modalities = append(entry.Modalities, input)
		}
	}
	if effort := common.DefaultEffort(); slices.ContainsFunc(levels, func(level codexReasoningLevel) bool { return level.Effort == effort }) {
		entry.DefaultEffort = effort
	}
	return entry, true, nil
}

// containsModality requires explicit positive evidence from the target.
func containsModality(values *[]string, value string) bool {
	return values != nil && slices.Contains(*values, value)
}

// codexInstructions trusts the target's model name only on an OpenAI route.
func codexInstructions(r modelrules.Resolution) string {
	if r.Target.ServiceID() != "openai" || (r.CanonicalAuthor != "" && r.CanonicalAuthor != "openai") {
		return openai.NeutralCodingInstructions
	}
	return openai.CodexBaseInstructionsForModel(r.Target.Model)
}

// reachable includes ordinary turns and overrides selected by an advertised level.
func (r codexRoute) reachable(levels []codexReasoningLevel) bool {
	if _, ok := r.scope.Select(""); ok {
		return true
	}
	for _, level := range levels {
		if _, ok := r.scope.Select(level.Effort); ok {
			return true
		}
	}
	return false
}

// codexEfforts omits controls that would be rewritten, refused or downgraded.
func codexEfforts(policy routing.ReasoningEffortPolicy, model string, routes []codexRoute) []codexReasoningLevel {
	levels := []codexReasoningLevel{}
	for _, effort := range protocol.OpenAIReasoningMappingValues() {
		effective, err := policy.Resolve(model, effort)
		if err == nil && effective == effort && codexRoutesAllow(routes, effort) {
			levels = append(levels, codexReasoningLevel{Effort: effort, Description: effort + " reasoning effort"})
		}
	}
	return levels
}

// codexRoutesAllow checks every reachable branch. Omitted effort needs an
// ordinary route. Explicit controls require declared support even when a
// provider consumes the selection during model mapping.
func codexRoutesAllow(routes []codexRoute, effort string) bool {
	matched := false
	for _, route := range routes {
		wire, ok := route.scope.Select(effort)
		if !ok {
			continue
		}
		matched = true
		attrs := route.resolution.Attributes
		if attrs.Context == nil || *attrs.Context <= 0 || attrs.ToolCall == nil || !*attrs.ToolCall ||
			!containsModality(attrs.InputModalities, "text") || !containsModality(attrs.OutputModalities, "text") {
			return false
		}
		if effort != "" {
			if supported := attrs.EffortSupport(effort); supported == nil || !*supported {
				return false
			}
		}
		if attrs.Conditions != nil {
			state := modelrules.RequestState{}
			if wire != "" {
				state.Effort = &wire
			}
			if tools := route.resolution.ForRequest(state).Attributes.ToolCall; tools == nil || !*tools {
				return false
			}
		}
	}
	return matched
}
