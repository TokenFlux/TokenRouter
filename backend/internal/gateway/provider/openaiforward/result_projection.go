package openaiforward

import (
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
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

// FromCompatResult converts compatibility output and attaches the supplied
// billing model, returning nil for nil input. Headers and pointer values remain
// borrowed from the compatibility result, so subsequent mutation requires
// caller-managed copying.
func FromCompatResult(r *openai.CompatResponseResult, billing string) *gatewayexecution.Observation {
	if r == nil {
		return nil
	}
	return &gatewayexecution.Observation{
		RequestID:          r.RequestID,
		ResponseID:         r.ResponseID,
		UpstreamHeaders:    r.UpstreamHeaders,
		Usage:              r.Usage,
		ModelIdentity:      gatewayexecution.ModelIdentity{Model: r.Model, BillingModel: billing, UpstreamModel: r.UpstreamModel, UpstreamResponseModel: r.UpstreamResponseModel},
		ConversationResult: gatewayexecution.ConversationResult{UpstreamResponseServiceTier: r.ServiceTier, ServiceTier: r.ResolvedTier, ReasoningEffort: r.ReasoningEffort},
		Stream:             r.Stream,
		Duration:           r.Duration,
		ProtocolConversion: r.ProtocolConversion,
		ClientDisconnect:   r.ClientDisconnect,
		ToolResult:         gatewayexecution.ToolResult{SearchCount: r.SearchCount},
	}
}
