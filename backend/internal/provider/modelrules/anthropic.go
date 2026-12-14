package modelrules

import (
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
)

// anthropic.go defines Claude reasoning and signature rules for direct, hosted
// and Messages-compatible routes. Effective model metadata selects budget or
// adaptive encoding, while the chosen authentication method supplies
// Bedrock-specific controls.

// applyAnthropicAccess selects thinking and signature encodings for the native Claude endpoint.
func (r *Resolution) applyAnthropicAccess(model string, conditions modelcatalog.ParameterConditions) {
	t := r.Target
	if t.ProviderType == "bedrock" {
		r.Rules = BedrockExecutionRules(model)
	}
	if strings.HasPrefix(canonicalClaudeModelName(model), "claude-") || t.ProviderType == "bedrock" || t.ProviderType == "service_account" {
		conditions["temperature"] = modelcatalog.ParameterCondition{Thinking: new(false)}
		r.Rules.SignatureMode = "anthropic"
		if mode := claudeThinkingMode(model, r.Attributes); mode != "" {
			r.Rules.ThinkingMode = mode
		}
	}
}

// claudeThinkingMode selects a Claude thinking encoding from resolved reasoning
// controls and the full model name. Wholly unknown reasoning declarations or
// explicitly disabled reasoning return no encoding; budget controls take
// precedence over adaptive inference.
//
// A budget option with effort choices selects adaptive_or_budget, while a
// budget option alone selects budget. Without budget controls, special variant
// encodings such as claude-sonnet-5-5 take precedence, models declaring toggle
// or effort controls infer adaptive automatically, and known adaptive identities
// remain covered when only a boolean reasoning flag was supplied.
func claudeThinkingMode(model string, attrs modelcatalog.Attributes) string {
	if attrs.Reasoning == nil && attrs.ReasoningOptions == nil {
		return ""
	}
	if attrs.Reasoning != nil && !*attrs.Reasoning {
		return ""
	}
	if attrs.HasReasoningOption("budget_tokens") {
		if attrs.HasReasoningOption("effort") {
			return "adaptive_or_budget"
		}
		return "budget"
	}
	identity := canonicalClaudeModelName(model)
	if identity == "claude-sonnet-5-5" {
		return "adaptive_between_tools"
	}
	if attrs.HasReasoningOption("toggle") || attrs.HasReasoningOption("effort") {
		return "adaptive"
	}
	switch identity {
	case "claude-opus-4-7", "claude-opus-4-8", "claude-opus-5", "claude-opus-5-5", "claude-sonnet-5", "claude-haiku-5-5", "claude-fable-5", "claude-fable-5-1":
		return "adaptive"
	default:
		return ""
	}
}

// canonicalClaudeModelName strips Vertex @date markers and Bedrock service or
// regional routing prefixes after full-identity catalog lookup has completed.
func canonicalClaudeModelName(model string) string {
	identity, _, _ := strings.Cut(normalize(model), "@")
	identity = strings.TrimPrefix(identity, "amazon-bedrock/")
	for _, prefix := range []string{"us.", "eu.", "apac.", "jp.", "au.", "us-gov.", "global."} {
		if stripped, found := strings.CutPrefix(identity, prefix); found {
			identity = stripped
			break
		}
	}
	return strings.TrimPrefix(identity, "anthropic.")
}
