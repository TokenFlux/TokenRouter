package textattempt

import (
	"context"
	"errors"
	"net/http"
	"slices"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// observation.go copies independent token, timing and output evidence from each result.

func observedAttempt(result *gatewayexecution.Observation, err error) upstream.AttemptResult {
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
		Cancelled:        errors.Is(err, context.Canceled),
	}
	evidence := result.TokenEvidence()
	out.Usage = evidence.Tokens
	out.UsageState = evidence.State
	out.UpstreamResponseModel = result.UpstreamResponseModel
	out.ImageInputTokens = evidence.Tokens.ImageInputTokens
	out.ImageCacheReadTokens = evidence.Tokens.ImageCacheReadTokens
	measured := out.Usage.HasObservedTokens() || result.ImageCount > 0 || result.SearchCount > 0 || result.WebSearchCalls > 0 || result.AudioUsage != nil
	out.HasUsage = evidence.State == protocol.UsageValid || measured
	// Usage-bearing partial results can remain billable after a forwarding
	// error. Keep that served observation separate from error-free
	// completion and client HTTP commitment.
	out.Served = err == nil || measured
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
