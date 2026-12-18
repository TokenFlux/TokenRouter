package messages

import (
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// result_projection.go converts compatible wire observations for completion.
// Native counters stay disjoint. Only the client usage view includes cache
// reads and writes in total input.

// AnthropicUsageToOpenAI builds inclusive OpenAI input usage from normalized
// Anthropic token buckets. Callers supply uncached InputTokens plus separate
// cache-creation and cache-read quantities, such as those produced by
// MergeAnthropicUsage; nil input returns empty usage.
//
// The input total includes all three buckets, while the two cache quantities
// also remain available separately for pricing. For example, 250 uncached
// tokens and 173056 cache-read tokens produce 173306 input tokens with 173056
// still reported in CacheReadInputTokens. Output tokens are copied from the
// same observation.
func AnthropicUsageToOpenAI(u *upstream.TokenUsage) protocolopenai.ForwardUsage {
	if u == nil {
		return protocolopenai.ForwardUsage{}
	}
	return protocolopenai.ForwardUsage{
		InputTokens:              u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens,
		OutputTokens:             u.OutputTokens,
		CacheCreationInputTokens: u.CacheCreationInputTokens,
		CacheReadInputTokens:     u.CacheReadInputTokens,
		ServerToolUse:            u.ServerToolUse,
	}
}
