package textattempt

import (
	"context"
	"errors"
	"net/http"

	"go.uber.org/zap"

	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
)

// feedback.go reports scheduling observations for the selected provider.

// Success reports the observed scheduling outcome, updates eligible OAuth quota
// headers, and rebinds health-escaped session affinity when upstream forwarding
// succeeded. The result's SucceededForScheduling decision
// and optional TTFT latency drive feedback independently of completion
// recording.
func (b *textSession) Success() {
	var ttft *int
	if b.result != nil {
		ttft = b.result.Timings.TTFTMs()
		if b.provider.View().IsOpenAI() && b.provider.Record.Type == capability.ProviderTypeOAuth && b.bindings.Selection.UpdateCodexUsageSnapshotFromHeaders != nil {
			b.bindings.Selection.UpdateCodexUsageSnapshotFromHeaders(b.Context(), b.provider.Record.ID, b.result.ResponseHeaders)
		}
	} else if b.nativeResult != nil {
		ttft = b.nativeResult.Timings.TTFTMs()
	}
	succeeded := b.result.SucceededForScheduling()
	b.reportAttemptScheduleResult(attemptsupport.OpenAIProviderScheduleModel(b.c, b.provider, b.forwardModel, b.requireCompact, b.result), succeeded, ttft, 0)
	if succeeded {
		b.rebindEscapedStickySession()
	}
}

func (b *textSession) reportAttemptScheduleResult(
	model string,
	success bool,
	ttftMs *int,
	statusCode int,
	observedErr ...error,
) {
	var err error
	if len(observedErr) > 0 {
		err = observedErr[0]
	}
	if !success {
		// Suppress negative scheduler samples when the rejection comes from the
		// caller's payload, cancellation, or shared configuration rather than the
		// selected upstream provider.
		if shouldSkipScheduleFailure(err, statusCode) {
			return
		}
		if b.provider != nil && b.reportedFailureProviderID == b.provider.Record.ID {
			if err != nil && b.bindings.Selection.ObserveOpenAIProviderHealthFailure != nil && b.c != nil && b.c.Request != nil {
				// Keep API-key health counting updated while suppressing
				// duplicate EWMA penalties across same-provider pool retries.
				b.bindings.Selection.ObserveOpenAIProviderHealthFailure(b.c.Request.Context(), b.provider, err)
			}
			return
		}
		if b.provider != nil {
			b.reportedFailureProviderID = b.provider.Record.ID
		}
	} else {
		b.reportedFailureProviderID = 0
	}

	if b.bindings.Selection.ReportSelection != nil && b.provider != nil {
		if !success && err != nil && b.bindings.Selection.ObserveOpenAIProviderHealthFailure != nil && b.c != nil && b.c.Request != nil {
			b.bindings.Selection.ObserveOpenAIProviderHealthFailure(b.c.Request.Context(), b.provider, err)
		}
		b.bindings.Selection.ReportSelection(b.selection, b.provider.Record.ID, model, success, ttftMs)
	}
}

// rebindEscapedStickySession overwrites the stored session affinity with the
// serving healthy provider after a health-escaped request succeeds upstream.
// Unflagged selections, anonymous requests, and missing sticky bindings return
// without cache writes, and store errors are logged without failing the client
// response.
func (b *textSession) rebindEscapedStickySession() {
	sticky := b.support().Sticky
	if b.selection == nil || !b.selection.StickyRebindOnSuccess || b.sessionHash == "" || b.provider == nil || sticky == nil {
		return
	}
	if b.c == nil || b.c.Request == nil || b.apiKey == nil {
		return
	}
	if err := sticky.BindStickySession(b.c.Request.Context(), b.apiKey.GroupID, b.sessionHash, b.provider.Record.ID); err != nil && b.reqLog != nil {
		// Log cache write failures best-effort after the replacement provider
		// has already served the client response.
		b.reqLog.Warn("gateway.rebind_escaped_sticky_session_failed", zap.Int64("provider_id", b.provider.Record.ID), zap.Error(err))
	}
}

// shouldSkipScheduleFailure reports whether a failed attempt stems
// from client validation, cancellation, or shared configuration rather than
// upstream provider health. Callers skip negative EWMA feedback when this check
// returns true so malformed payloads or caller disconnects do not degrade
// healthy providers.
func shouldSkipScheduleFailure(err error, statusCode int) bool {
	if _, ok := errors.AsType[*antigravity.PromptTooLongError](err); ok {
		return true
	}
	if routing.IsModelAttributeError(err) || gatewayhttp.IsAnthropicBetaBlockedError(err) || errors.Is(err, context.Canceled) {
		return true
	}
	if _, ok := errors.AsType[*routing.ReasoningEffortOverLimitError](err); ok {
		return true
	}
	if failoverErr, ok := errors.AsType[*forwardcore.UpstreamFailoverError](err); ok {
		return !failoverErr.ShouldReportProviderScheduleFailure() ||
			failoverErr.Scope == forwardcore.GatewayFailureScopeRequest ||
			failoverErr.Scope == forwardcore.GatewayFailureScopeShared
	}
	return statusCode == http.StatusBadRequest ||
		statusCode == http.StatusRequestEntityTooLarge ||
		statusCode == http.StatusUnprocessableEntity
}

func (b *textSession) Completed(switchCount int) {
	b.reqLog.Debug("gateway.request_completed",
		zap.Int64("provider_id", b.provider.Record.ID),
		zap.Int("switch_count", switchCount),
	)
}
