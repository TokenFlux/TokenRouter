package modelrules

import "strings"

// bedrock.go selects fallback execution rules and normalizes routing prefixes
// for registered Bedrock Claude identities. Catalog-backed resolutions derive
// cache TTL and thinking mode from amazon-bedrock catalog entries, while
// standalone callers without a catalog view consult BedrockExecutionRules for
// complete registered identities so unregistered versions retain empty rules.

// bedrockRoutingPrefixes lists AWS Bedrock regional and global inference-profile
// prefixes stripped before matching underlying Anthropic model identities.
var bedrockRoutingPrefixes = []string{"us.", "eu.", "apac.", "in.", "jp.", "au.", "us-gov.", "global."}

// stripBedrockModelPrefixes removes the catalog provider qualifier, at most one
// recognized regional or global inference prefix, and the anthropic vendor
// namespace while leaving custom slashes and version suffixes intact.
func stripBedrockModelPrefixes(model string) string {
	model = strings.TrimPrefix(model, "amazon-bedrock/")
	for _, prefix := range bedrockRoutingPrefixes {
		if name, found := strings.CutPrefix(model, prefix); found {
			model = name
			break
		}
	}
	return strings.TrimPrefix(model, "anthropic.")
}

// BedrockExecutionRules returns registered cache, tool search, and thinking
// encodings for a Bedrock model when no catalog resolution was supplied.
// Unknown identities return empty rules.
func BedrockExecutionRules(model string) ExecutionRules {
	model = stripBedrockModelPrefixes(normalize(model))
	result := ExecutionRules{}
	switch model {
	case "claude-opus-4-5", "claude-opus-4-5-20251101-v1:0", "claude-sonnet-4-5", "claude-sonnet-4-5-20250929-v1:0":
		result.ThinkingMode = "budget"
		result.ToolSearch = new(true)
	case "claude-opus-4-6", "claude-opus-4-6-v1", "claude-sonnet-4-6":
		result.ThinkingMode = "adaptive_or_budget"
		result.ToolSearch = new(true)
	case "claude-opus-4-7", "claude-opus-4-7-v1", "claude-opus-4-8", "claude-opus-5", "claude-opus-5-5", "claude-sonnet-5":
		result.ThinkingMode = "adaptive"
		result.ToolSearch = new(true)
	case "claude-sonnet-5-5":
		result.ThinkingMode = "adaptive_between_tools"
		result.ToolSearch = new(true)
	case "claude-haiku-4-5", "claude-haiku-4-5-20251001-v1:0":
		result.ThinkingMode = "budget"
		result.ToolSearch = new(false)
	case "claude-haiku-5-5":
		result.ThinkingMode = "adaptive"
		result.ToolSearch = new(false)
	case "claude-fable-5", "claude-fable-5-1", "claude-fable-5-2":
		result.ThinkingMode = "adaptive"
		result.ToolSearch = new(false)
	default:
		return result
	}
	result.CacheTTL = []string{"5m", "1h"}
	return result
}
