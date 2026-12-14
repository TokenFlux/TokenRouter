package modelrules

import (
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
)

// anthropic.go defines Claude reasoning and signature rules for direct, hosted
// and Messages-compatible routes. Effective model metadata selects budget or
// adaptive encoding, while Bedrock routes derive explicit cache TTL and tool
// search eligibility from retained catalog entries before falling back to
// standalone rules on unbacked views.

// applyAnthropicAccess selects thinking and signature encodings for the native Claude endpoint.
func (r *Resolution) applyAnthropicAccess(model string, entry modelcatalog.Entry, conditions modelcatalog.ParameterConditions) {
	t := r.Target
	if t.ProviderType == "bedrock" {
		r.Rules = r.bedrockRules(model, entry)
	}
	if strings.HasPrefix(canonicalClaudeModelName(model), "claude-") || t.ProviderType == "bedrock" || t.ProviderType == "service_account" {
		conditions["temperature"] = modelcatalog.ParameterCondition{Thinking: new(false)}
		r.Rules.SignatureMode = "anthropic"
		if mode := claudeThinkingMode(model, r.Attributes); mode != "" {
			r.Rules.ThinkingMode = mode
		}
	}
}

// bedrockRules derives Bedrock cache TTL, tool search, and thinking controls
// from a matched catalog entry when available. Pre-4.5 Claude entries only
// advertise 5m caching in models.dev and reject explicit wire ttl fields on
// Bedrock, so CacheTTL and ToolSearch activate only when 1h caching is present.
func (r *Resolution) bedrockRules(model string, entry modelcatalog.Entry) ExecutionRules {
	if entry.Model != "" {
		rules := ExecutionRules{
			ThinkingMode: claudeThinkingMode(model, r.Attributes),
		}
		if slices.Contains(entry.ExplicitCacheTTL, "1h") {
			rules.CacheTTL = []string{"5m", "1h"}
			canonical := canonicalClaudeModelName(model)
			switch {
			case strings.HasPrefix(canonical, "claude-haiku-"), strings.HasPrefix(canonical, "claude-fable-"):
				rules.ToolSearch = new(false)
			case strings.HasPrefix(canonical, "claude-sonnet-"), strings.HasPrefix(canonical, "claude-opus-"):
				rules.ToolSearch = new(true)
			}
		}
		return rules
	}
	// Standalone views without a retained catalog publication still support
	// registered Bedrock model IDs in unit fixtures; real catalog publications
	// leave uncatalogued future models empty.
	if r.Version == "" {
		return BedrockExecutionRules(model)
	}
	return ExecutionRules{}
}

// claudeThinkingMode selects a Claude thinking encoding from resolved reasoning
// controls and the full model name. Wholly unknown reasoning declarations or
// explicitly disabled reasoning return no encoding; budget controls take
// precedence over adaptive inference.
//
// A budget option with effort choices selects adaptive_or_budget (except Claude
// Opus 4.5, which pairs effort beta with budget thinking), while a budget
// option alone selects budget. Without budget controls, special variant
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
	identity := canonicalClaudeModelName(model)
	if attrs.HasReasoningOption("budget_tokens") {
		if strings.HasPrefix(identity, "claude-opus-4-5") {
			return "budget"
		}
		if attrs.HasReasoningOption("effort") {
			return "adaptive_or_budget"
		}
		return "budget"
	}
	if identity == "claude-sonnet-5-5" {
		return "adaptive_between_tools"
	}
	if attrs.HasReasoningOption("toggle") || attrs.HasReasoningOption("effort") {
		return "adaptive"
	}
	switch identity {
	case "claude-opus-4-7", "claude-opus-4-8", "claude-opus-5", "claude-opus-5-5",
		"claude-sonnet-5", "claude-haiku-5-5",
		"claude-fable-5", "claude-fable-5-1", "claude-fable-5-2":
		return "adaptive"
	default:
		return ""
	}
}

// canonicalClaudeModelName strips Vertex @date markers, Anthropic author
// qualification, and Bedrock service or regional routing prefixes after
// full-identity catalog lookup has completed.
func canonicalClaudeModelName(model string) string {
	identity, _, _ := strings.Cut(normalize(model), "@")
	identity = strings.TrimPrefix(identity, "anthropic/")
	return stripBedrockModelPrefixes(identity)
}
