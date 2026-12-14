package modelrules

import (
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
)

// antigravity.go normalizes Antigravity Claude and Gemini resource identifiers
// and defines output limits, thinking budgets, and parameter restrictions for
// converted Antigravity requests. Claude identities and Chat requests cap
// output at 64,000 tokens while other converted routes cap at 65,000 tokens,
// every converted request reserves 1,000 budget-padding tokens, and registered
// Opus and Gemini identities supply adaptive budgets and field omissions shared
// by preview resolution and ConversionDialect.

// NormalizeAntigravityModel reduces recognized Google and Anthropic resource
// paths, leading models/ prefixes, and single-segment Google or Anthropic
// author qualifiers to a lowercase Antigravity model name. Unrecognized vendor
// qualifiers, stacked prefixes, empty path segments, and nested custom relay
// paths return the trimmed lowercase input unchanged so unknown families do
// not match claude-* or gemini-* rules.
func NormalizeAntigravityModel(model string) string {
	normalized := normalize(model)
	// Match complete path shapes in a single pass so custom relay paths,
	// foreign publishers, and stacked qualifiers cannot collapse to a bare family name.
	parts := strings.Split(normalized, "/")
	switch len(parts) {
	case 2:
		if parts[1] != "" {
			switch parts[0] {
			case "models",
				"anthropic",
				"google",
				"gemini",
				"google-vertex",
				"google-vertex-anthropic",
				"antigravity":
				return parts[1]
			}
		}
	case 4:
		if parts[0] == "publishers" &&
			(parts[1] == "google" || parts[1] == "anthropic") &&
			parts[2] == "models" &&
			parts[3] != "" {
			return parts[3]
		}
	case 8:
		if parts[0] == "projects" &&
			parts[1] != "" &&
			parts[2] == "locations" &&
			parts[3] != "" &&
			parts[4] == "publishers" &&
			(parts[5] == "google" || parts[5] == "anthropic") &&
			parts[6] == "models" &&
			parts[7] != "" {
			return parts[7]
		}
	}
	return normalized
}

// IsAntigravityAdaptiveClaudeModel reports whether model names one of the
// registered Antigravity Claude Opus variants that encode adaptive thinking
// with AntigravityAdaptiveBudget (24,576 tokens). Recognized resource prefixes
// and trailing @version suffixes are normalized before matching.
func IsAntigravityAdaptiveClaudeModel(model string) bool {
	base, _, _ := strings.Cut(NormalizeAntigravityModel(model), "@")
	switch base {
	case "claude-opus-4-6",
		"claude-opus-4-6-thinking",
		"claude-opus-4-7",
		"claude-opus-4-7-thinking",
		"claude-opus-4-8",
		"claude-opus-4-8-thinking":
		return true
	default:
		return false
	}
}

// IsAntigravityGeminiThinkingModel reports whether model names one of the
// registered Antigravity Gemini reasoning variants that suppress sampling
// controls and stop sequences on converted requests. Recognized resource
// prefixes and trailing @version suffixes are normalized before matching.
func IsAntigravityGeminiThinkingModel(model string) bool {
	base, _, _ := strings.Cut(NormalizeAntigravityModel(model), "@")
	switch base {
	case "gemini-2.5-flash-thinking",
		"gemini-3-pro-high",
		"gemini-3.1-pro-high",
		"gemini-3.6-flash-high",
		"gemini-3.6-flash-low",
		"gemini-3.6-flash-medium",
		"gemini-3.6-flash-tiered":
		return true
	default:
		return false
	}
}

// antigravityPatch supplies limits and thinking encodings for converted
// Antigravity requests. The Gemini native client protocol leaves these
// conversion limits unset and continues with its catalog capabilities.
//
// Claude identities and Chat requests use the registered 64,000-token limit;
// other converted routes use 65,000 tokens, retaining any smaller known
// catalog limit. Budget padding reserves output room above thinking. Registered
// adaptive Claude models use their fixed thinking budget, and selected Gemini
// thinking identities also restrict sampling, tool configuration, and stop
// sequences for converted Gemini payloads.
func (r *Resolution) antigravityPatch(patch *modelcatalog.Attributes) {
	model := NormalizeAntigravityModel(r.Target.Model)
	if r.Target.ClientProtocol == "gemini_generate_content" {
		return
	}
	limit := AntigravityNonClaudeOutputLimit
	if strings.HasPrefix(model, "claude-") || r.Target.ClientProtocol == "openai_chat_completions" {
		limit = AntigravityDefaultOutputLimit
	}
	patch.OutputLimit = modelcatalog.MinimumLimit(r.Attributes.OutputLimit, &limit)
	// Reserve 1,000 output tokens above positive thinking budgets so
	// ConversionDialect and codec encoders leave room for visible reply tokens
	// beneath the converted output cap.
	r.Rules.BudgetPadding = 1000
	if IsAntigravityAdaptiveClaudeModel(model) {
		r.Rules.AdaptiveThinkingBudget = AntigravityAdaptiveBudget
	}
	if IsAntigravityGeminiThinkingModel(model) {
		// Restrict sampling, empty toolConfig, and stop sequences on these Gemini
		// thinking identities so ConversionDialect omits controls rejected by
		// Antigravity v1internal endpoints.
		patch.Temperature, patch.TopP = new(false), new(false)
		r.Rules.DropFields = append(r.Rules.DropFields, "top_k")
		r.Rules.OmitEmptyToolConfig = true
		r.Rules.OmitStopSequences = true
	}
}
