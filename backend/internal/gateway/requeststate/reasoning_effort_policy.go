package requeststate

import (
	"context"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// reasoning_effort_policy.go applies group policy to explicit wire controls.
// Provider selection and conversion consume the already admitted choice.

// requestedReasoningEffortContextKey identifies the client choice captured
// before policy rewriting.
type requestedReasoningEffortContextKey struct{}

// WithRequestedReasoningEffort stores a trimmed pre-policy choice in a derived
// context, using Background for nil. Blank input returns the parent without
// clearing previous evidence; this setter retains spelling rather than
// canonicalizing it.
func WithRequestedReasoningEffort(ctx context.Context, effort string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	effort = strings.TrimSpace(effort)
	if effort == "" {
		return ctx
	}
	return context.WithValue(ctx, requestedReasoningEffortContextKey{}, effort)
}

// RequestedReasoningEffortFromContext returns a separate pointer to the trimmed
// captured client choice. Missing, nil, wrong-type and blank evidence yields
// nil, and changing the returned string pointer leaves the context value
// intact.
func RequestedReasoningEffortFromContext(ctx context.Context) *string {
	if ctx == nil {
		return nil
	}
	effort, ok := ctx.Value(requestedReasoningEffortContextKey{}).(string)
	if !ok {
		return nil
	}
	effort = strings.TrimSpace(effort)
	if effort == "" {
		return nil
	}
	return &effort
}

// effortPaths lists the active ingress spellings in routing precedence order.
// A field in another protocol's payload cannot suppress a local policy check.
func effortPaths(source protocol.ProtocolID, body []byte) []string {
	switch source {
	case protocol.ProtocolAnthropicMessages:
		return []string{"output_config.effort", "reasoning.effort"}
	case protocol.ProtocolOpenAIChatCompletions:
		return []string{"reasoning_effort", "reasoning.effort"}
	case protocol.ProtocolOpenAIResponses, protocol.ProtocolResponsesWebSocket, protocol.ProtocolResponsesCompact:
		return []string{"reasoning.effort", "reasoning_effort"}
	case protocol.ProtocolGeminiGenerateContent:
		paths := []string{
			"generationConfig.thinkingConfig.thinkingLevel",
			"generation_config.thinking_config.thinking_level",
			"generationConfig.thinkingConfig.thinking_level",
			"generationConfig.thinking_config.thinkingLevel",
			"generationConfig.thinking_config.thinking_level",
			"generation_config.thinkingConfig.thinkingLevel",
			"generation_config.thinkingConfig.thinking_level",
			"generation_config.thinking_config.thinkingLevel",
		}
		// Native countTokens may wrap its generation request. Only the
		// nested payload is evaluated when the wrapper is present.
		for _, name := range []string{"generateContentRequest", "generate_content_request"} {
			if gjson.GetBytes(body, name).IsObject() {
				for i := range paths {
					paths[i] = name + "." + paths[i]
				}
				break
			}
		}
		return paths
	default:
		return []string{"reasoning.effort", "reasoning_effort", "output_config.effort", "generationConfig.thinkingConfig.thinkingLevel", "generation_config.thinking_config.thinking_level"}
	}
}

// ApplyReasoningEffortPolicy rewrites each explicit control at most once.
// A rejection returns the untouched input. A Codex configuration update
// owns its turn, leaving the cached root and earlier updates intact.
// @project-doc docs/domains/routing_and_billing.md#group_reasoning_effort
func ApplyReasoningEffortPolicy(ctx context.Context, body []byte, source protocol.ProtocolID, model string, policy routing.ReasoningEffortPolicy) ([]byte, bool, error) {
	if len(body) == 0 || policy.Max == "" && len(policy.Mappings) == 0 {
		return body, false, nil
	}
	paths := effortPaths(source, body)
	switch source {
	case protocol.ProtocolOpenAIResponses, protocol.ProtocolResponsesWebSocket, protocol.ProtocolResponsesCompact:
		features := ResponsesFeatures(ctx)
		if features.InheritedEffort {
			return body, false, nil
		}
		selected := openai.SelectedReasoning(body, features.Codex)
		if selected.Persistent() {
			return body, false, nil
		}
		if selected.UpdatePath != "" {
			paths = []string{selected.Path}
		}
	}
	result := body
	changed := false
	for _, path := range paths {
		field := gjson.GetBytes(result, path)
		if field.Type != gjson.String {
			continue
		}
		original := strings.TrimSpace(field.String())
		effective, err := policy.Resolve(model, original)
		if err != nil {
			return body, false, err
		}
		if source == protocol.ProtocolGeminiGenerateContent {
			// Gemini uses upper-case enums. Do not recode untouched levels.
			if effective == protocol.NormalizeReasoningEffort(original) {
				continue
			}
			if protocol.NormalizeReasoningEffort(effective) != "" {
				effective = strings.ToUpper(effective)
			}
		}
		if effective == original {
			continue
		}
		result, err = sjson.SetBytes(result, path, effective)
		if err != nil {
			return body, false, err
		}
		changed = true
	}
	return result, changed, nil
}
