package textattempt

import (
	"context"
	"errors"
	"net/http"
	"slices"

	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// observation.go copies independent token, timing and output evidence from each result.

func observedAttempt(result *forwardcore.OpenAIResult, err error) upstream.AttemptResult {
	if result == nil {
		return upstream.AttemptResult{Cancelled: errors.Is(err, context.Canceled)}
	}
	out := upstream.AttemptResult{
		RequestAttempt:   result.RequestAttempt,
		RequestID:        result.RequestID,
		ResponseID:       result.ResponseID,
		Model:            result.Model,
		UpstreamModel:    result.UpstreamModel,
		Stream:           result.Stream,
		Duration:         result.Duration,
		ClientDisconnect: result.ClientDisconnect,
		UpstreamHeaders:  http.Header(result.UpstreamHeaders).Clone(),
		ObservedImages:   result.ImageCount,
		ImageOutputSizes: slices.Clone(result.ImageOutputSizes),
		SearchCount:      result.SearchCount,
		Cancelled: errors.Is(err,
			context.Canceled),
	}
	out.Usage = upstream.TokenUsage{InputTokens: result.Usage.InputTokens, OutputTokens: result.Usage.OutputTokens, CacheCreationInputTokens: result.Usage.CacheCreationInputTokens, CacheReadInputTokens: result.Usage.CacheReadInputTokens, ImageOutputTokens: result.Usage.ImageOutputTokens}
	// Native protocol usage supplies its own cache buckets and speed.
	// Prefer that complete value over generic OpenAI buckets before
	// deriving the loop's usage-presence observation.
	if result.NativeUsage != nil {
		out.Usage = *result.NativeUsage
	}
	out.ImageInputTokens = result.Usage.ImageInputTokens
	out.HasUsage = out.Usage.HasObservedTokens() || result.ImageCount > 0 || result.SearchCount > 0 || result.WebSearchCalls > 0 || result.AudioUsage != nil || result.Usage.ImageInputTokens > 0
	// Usage-bearing partial results can remain billable after a forwarding
	// error. Keep that served observation separate from error-free
	// completion and client HTTP commitment.
	out.Served = err == nil || out.HasUsage
	out.Timings = result.Timings.Clone()
	if result.ServiceTier != nil {
		out.ServiceTier = *result.ServiceTier
	}
	if result.ReasoningEffort != nil {
		out.ReasoningEffort = *result.ReasoningEffort
	}
	if result.AudioUsage != nil {
		v := *result.AudioUsage
		out.AudioUsage = &v
	}
	return out
}

func messageObservedAttempt(result *forwardcore.MessagesResult, err error) upstream.AttemptResult {
	if result == nil {
		return upstream.AttemptResult{Cancelled: errors.Is(err, context.Canceled)}
	}
	// Clone collections before the loop consumes this projection; token latency
	// and audio pointers are copied separately below so source metadata mutations stay outside it.
	out := upstream.AttemptResult{
		RequestID: result.RequestID, Model: result.Model, UpstreamModel: result.UpstreamModel, Usage: result.Usage,
		Stream: result.Stream, Duration: result.Duration, ClientDisconnect: result.ClientDisconnect,
		UpstreamHeaders: http.Header(result.UpstreamHeaders).Clone(), ImageOutputSizes: slices.Clone(result.ImageOutputSizes),
		ObservedImages: result.ImageCount, SearchCount: result.SearchCount, Cancelled: errors.Is(err, context.Canceled),
	}
	// Keep measurable partial service eligible for completion despite an error;
	// the text loop separately interprets this usage evidence and cancellation state.
	out.HasUsage = result.Usage.HasObservedTokens() || result.ImageCount > 0 || result.AudioUsage != nil || result.SearchCount > 0
	out.Served = err == nil || out.HasUsage
	out.Timings = result.Timings.Clone()
	if result.ServiceTier != nil {
		out.ServiceTier = *result.ServiceTier
	}
	if result.ReasoningEffort != nil {
		out.ReasoningEffort = *result.ReasoningEffort
	}
	if result.AudioUsage != nil {
		v := *result.AudioUsage
		out.AudioUsage = &v
	}
	return out
}
