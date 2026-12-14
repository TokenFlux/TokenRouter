package modelidentity

import (
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
)

// thinking.go resolves model signature policy and gates Anthropic thinking
// repair filters from resolved model attributes or fallback model identifiers.
// Historical thinking blocks require the rules of the model receiving the
// Anthropic body. Catalogue signature modes and profile reference_model targets
// distinguish strict Anthropic validation from upstreams that need unchanged
// passback, and unknown modes leave the gateway's repair guards disabled.

// Thinking protocol values tell request filters which signature handling the
// resolved model family permits before forwarding historical blocks or retrying
// rejected requests.
const (
	// ThinkingProtocolUnknown leaves thinking blocks intact when the protocol family is unknown.
	ThinkingProtocolUnknown ThinkingProtocol = iota

	// ThinkingProtocolAnthropicStrict removes thinking blocks with missing or invalid signatures.
	ThinkingProtocolAnthropicStrict

	// ThinkingProtocolPassbackRequired replays thinking blocks unchanged for compatible upstreams.
	ThinkingProtocolPassbackRequired
)

// ThinkingProtocol describes how the upstream handles historical thinking blocks.
// Anthropic requires valid signatures; compatible providers with passback rules
// require the historical blocks to be replayed unchanged.
type ThinkingProtocol int

// EffectiveThinkingModel extracts the normalized model family identity from an
// optional resolved route, preferring ReferenceModel over canonical
// AttributeModel, Target.Model, and fallbackModels. Recognized single-segment
// author qualifiers are stripped so cross-vendor references and OpenCode
// canonical identities match bare family rules.
func EffectiveThinkingModel(res *modelrules.Resolution, fallbackModels ...string) string {
	var candidates []string
	if res != nil {
		candidates = append(candidates, res.ReferenceModel, res.Target.AttributeModel, res.Target.Model)
	}
	candidates = append(candidates, fallbackModels...)
	for _, raw := range candidates {
		trimmed := strings.ToLower(strings.TrimSpace(raw))
		if trimmed == "" {
			continue
		}
		if author, name, ok := strings.Cut(trimmed, "/"); ok && name != "" && !strings.Contains(name, "/") {
			switch author {
			case "anthropic", "google-vertex-anthropic", "deepseek", "zhipuai", "zai", "minimax", "moonshotai", "alibaba", "qwen":
				return name
			}
		}
		return trimmed
	}
	return ""
}

// ThinkingProtocolForResolution derives historical thinking signature handling
// from an already resolved route before falling back to EffectiveThinkingModel.
// Populated SignatureMode rules on res take precedence so profile references
// and canonical author bindings govern relay aliases consistently.
func ThinkingProtocolForResolution(res *modelrules.Resolution, fallbackModels ...string) ThinkingProtocol {
	if res != nil {
		switch res.Rules.SignatureMode {
		case "passback":
			return ThinkingProtocolPassbackRequired
		case "anthropic":
			return ThinkingProtocolAnthropicStrict
		}
	}
	return ResolveThinkingProtocol(EffectiveThinkingModel(res, fallbackModels...))
}

// ResolveThinkingProtocol converts the catalogue's Anthropic-message signature
// mode into a thinking policy. Anthropic forwarding supplies the mapped
// upstream model, while Gemini Messages retry callers use the model parsed
// from the Anthropic body they filter. Unrecognized signature modes return
// ThinkingProtocolUnknown.
func ResolveThinkingProtocol(modelID string) ThinkingProtocol {
	rules := (modelrules.View{}).Resolve(modelrules.Target{Model: modelID, UpstreamProtocol: "anthropic_messages"}, modelcatalog.Attributes{}).Rules
	switch rules.SignatureMode {
	case "passback":
		return ThinkingProtocolPassbackRequired
	case "anthropic":
		return ThinkingProtocolAnthropicStrict
	default:
		// Unrecognized signature modes retain historical blocks because the gateway
		// has no catalogue rule authorizing strict Anthropic filtering for this model.
		return ThinkingProtocolUnknown
	}
}

// ShouldPreFilterThinkingBlocks reports whether the resolved family uses strict
// Anthropic signature validation.
func ShouldPreFilterThinkingBlocks(modelID string) bool {
	return ResolveThinkingProtocol(modelID) == ThinkingProtocolAnthropicStrict
}

// ShouldPreFilterThinkingBlocksForResolution reports whether res or fallbackModels
// select strict Anthropic signature validation before forwarding.
func ShouldPreFilterThinkingBlocksForResolution(res *modelrules.Resolution, fallbackModels ...string) bool {
	return ThinkingProtocolForResolution(res, fallbackModels...) == ThinkingProtocolAnthropicStrict
}

// ShouldRectifyThinkingSignatureError reports whether strict Anthropic rules
// permit signature-error repair on retry.
func ShouldRectifyThinkingSignatureError(modelID string) bool {
	return ResolveThinkingProtocol(modelID) == ThinkingProtocolAnthropicStrict
}

// ShouldRectifyThinkingSignatureErrorForResolution reports whether res or
// fallbackModels permit Anthropic signature-error rectification on retry.
func ShouldRectifyThinkingSignatureErrorForResolution(res *modelrules.Resolution, fallbackModels ...string) bool {
	return ThinkingProtocolForResolution(res, fallbackModels...) == ThinkingProtocolAnthropicStrict
}

// ShouldApplyRetryFilters reports whether strict Anthropic rules permit
// rewriting retry-sensitive thinking and tool blocks.
func ShouldApplyRetryFilters(modelID string) bool {
	return ResolveThinkingProtocol(modelID) == ThinkingProtocolAnthropicStrict
}

// ShouldApplyRetryFiltersForResolution reports whether res or fallbackModels
// permit rewriting retry-sensitive thinking and tool blocks.
func ShouldApplyRetryFiltersForResolution(res *modelrules.Resolution, fallbackModels ...string) bool {
	return ThinkingProtocolForResolution(res, fallbackModels...) == ThinkingProtocolAnthropicStrict
}
