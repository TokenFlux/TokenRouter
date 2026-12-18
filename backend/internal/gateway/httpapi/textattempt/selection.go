package textattempt

import (
	"context"
	"errors"
	"net/http"
	"time"

	"go.uber.org/zap"

	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	textflow "github.com/TokenFlux/TokenRouter/internal/gateway/text"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// selection.go selects against the current group and retires abandoned providers.

func (b *textSession) Select(excluded map[int64]struct{}, pin int64) (textflow.Selection, error) {
	b.reqLog.Debug("openai.provider_selecting", zap.Int("excluded_provider_count", len(excluded)))
	var scheduleDecision scheduler.PlatformDecision
	var err error
	selectStart := time.Now()
	ctx := b.selectionCtx
	if ctx == nil {
		ctx = b.Context()
	}
	selectionResult, scheduleDecision, err := b.bindings.Selection.SelectText(ctx, selection.TextRequest{
		RetryProviderID: pin, GroupID: b.apiKey.GroupID, RequestedModel: b.reqModel, RoutingModel: b.forwardModel,
		SessionHash: b.sessionHash, PreviousResponseID: b.previousResponseID, ForcedPlatform: b.requestPlatform,
		RequiredCapability: b.requiredCapability, RequireCompact: b.requireCompact, Excluded: excluded,
	})
	if b.c != nil && b.c.Request != nil {
		timing.ObserveSubstage(b.c.Request.Context(), "scheduler_select_ms", time.Since(selectStart))
	}
	if err != nil {
		return textflow.Selection{}, err
	}
	if selectionResult == nil || selectionResult.Provider == nil {
		return textflow.Selection{}, scheduler.ErrNoAvailableProviders
	}
	if pin != 0 && selectionResult.Provider.Record.ID != pin {
		if selectionResult.ReleaseFunc != nil {
			selectionResult.ReleaseFunc()
		}
		return textflow.Selection{}, scheduler.ErrNoAvailableProviders
	}
	b.selection = selectionResult
	if b.sessionAttempts != nil && b.bindings.Sessions.Track != nil {
		b.bindings.Sessions.Track(b.sessionAttempts, b.selection.Provider, b.sessionHash)
	}
	if b.previousResponseID != "" {
		b.reqLog.Debug("openai.provider_selected_with_previous_response_id", zap.Int64("provider_id", b.selection.Provider.Record.ID))
	}
	b.reqLog.Debug("openai.provider_schedule_decision",
		zap.String("layer", scheduleDecision.Layer),
		zap.Bool("sticky_previous_hit", scheduleDecision.StickyPreviousHit),
		zap.Bool("sticky_session_hit", scheduleDecision.StickySessionHit),
		zap.Int("candidate_count", scheduleDecision.CandidateCount),
		zap.Int("top_k", scheduleDecision.TopK),
		zap.Int64("latency_ms", scheduleDecision.LatencyMs),
		zap.Float64("load_skew", scheduleDecision.LoadSkew),
	)
	b.provider = b.selection.Provider
	if b.provider.Record.ID != b.reportedFailureProviderID {
		b.reportedFailureProviderID = 0
	}
	if b.source == protocol.ProtocolGeminiGenerateContent {
		b.observeGeminiTarget()
	}
	if b.previousResponseID != "" && !gatewaycapture.ExecutionProtocolTarget(b.provider).SupportsHTTPResponsesContinuation() {
		// Continuation references require an eligible native Responses route.
		// Release the rejected target so failed admission cannot retain provider capacity.
		if b.selection.ReleaseFunc != nil {
			b.selection.ReleaseFunc()
			b.selection.ReleaseFunc = nil
		}
		if b.sessionAttempts != nil {
			b.sessionAttempts.Abandon(b.provider.Record.ID)
		}
		skipped := &forwardcore.UpstreamFailoverError{
			StatusCode:       http.StatusBadRequest,
			Stage:            forwardcore.GatewayFailureStageInference,
			Scope:            forwardcore.GatewayFailureScopeRequest,
			Reason:           forwardcore.OpenAIHTTPContinuationUnsupportedReason,
			ClientStatusCode: http.StatusBadRequest,
			ClientMessage:    "previous_response_id requires a native Responses API-key provider with HTTP continuation enabled",
		}
		b.reqLog.Debug("openai.provider_skipped_http_continuation_unsupported",
			zap.Int64("provider_id", b.provider.Record.ID),
			zap.String("provider_type", b.provider.Record.Type),
		)
		picked := b.selectedView()
		picked.Skip = &textflow.AttemptFailure{Cause: skipped, Policy: skipped.RetryFailure()}
		return picked, nil
	}
	// The single-provider hint is consumed by Antigravity alone. Query
	// group capacity only when the selected platform needs its retry policy.
	if b.provider.Record.Platform == capability.PlatformAntigravity && b.bindings.Selection.SingleProviderGroup != nil {
		if _, known := requeststate.SingleProviderRetryFromContext(b.Context()); !known {
			single := b.bindings.Selection.SingleProviderGroup(b.Context(), b.apiKey.GroupID)
			b.c.Request = b.c.Request.WithContext(requeststate.WithSingleProviderRetry(b.Context(), single))
		}
	}
	b.sessionHash = attemptsupport.EnsureOpenAIPoolModeSessionHash(b.sessionHash, b.provider)
	b.reqLog.Debug("openai.provider_selected", zap.Int64("provider_id", b.provider.Record.ID), zap.String("provider_name", b.provider.Record.Name))
	gatewayhttp.SetOpsSelectedProvider(b.c, b.provider.Record.RoutingSnapshot())

	return b.selectedView(), nil
}

func (b *textSession) selectedView() textflow.Selection {
	selected := gatewaycapture.CaptureTextSelectionForResult(b.selection, b.provider)
	selected.Available = true
	return selected
}

// Switched retires affinity and logs only non-secret proxy metadata.
func (b *textSession) Switched(failure *textflow.AttemptFailure, count, limit int) {
	b.switchCount = count
	fields := []zap.Field{zap.Int64("provider_id", b.provider.Record.ID), zap.Int("upstream_status", failure.Policy.StatusCode), zap.Int("switch_count", count), zap.Int("max_switches", limit)}
	b.reqLog.Warn("openai.upstream_failover_switching", attemptsupport.AppendOpenAIProviderProxyLogFields(fields, b.provider)...)

	if b.sessionAttempts != nil && b.provider != nil {
		b.sessionAttempts.Abandon(b.provider.Record.ID)
	}
	if b.bindings.Selection.RecordOpenAIProviderSwitchForSelection != nil {
		b.bindings.Selection.RecordOpenAIProviderSwitchForSelection(b.selection)
	}
}

// TempUnscheduleRetryableError applies provider cooldowns after the pool
// retry window. The health service excludes transient and pool failures.
func (b *textSession) TempUnscheduleRetryableError(ctx context.Context, id int64, failure *textflow.AttemptFailure) {
	if b.bindings.Selection.TempUnschedule == nil {
		return
	}
	if original, ok := errors.AsType[*forwardcore.UpstreamFailoverError](failure.Cause); ok {
		b.bindings.Selection.TempUnschedule(ctx, id, original)
	}
}
