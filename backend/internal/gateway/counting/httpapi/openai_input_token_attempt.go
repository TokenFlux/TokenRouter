package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// openai_input_token_attempt.go adapts input-token provider selection and
// forwarding to the dedicated retry loop.
// Responses preflight passes selected targets into a count-specific retry loop.
// Each forward releases any selection resource before returning, and failures
// carry platform retry classification back to that loop; terminal client output
// uses OpenAI error rules and the last classified upstream failure.

// inputTokensAttempt retains the current Responses count target and
// request routing.
type inputTokensAttempt struct {
	ports OpenAITokenPorts // shared token operation bindings
	c     *gin.Context     // current counting HTTP context
	call  InputTokensCall  // authenticated preflight request inputs

	// selection owns the current target and its optional release callback.
	// Forward retires that callback before the text loop waits or selects
	// again.
	selection InputTokensSelection
}

// Context returns the HTTP request context used for counting and retry
// cancellation.
func (p *inputTokensAttempt) Context() context.Context { return p.c.Request.Context() }

// Select captures a usable target and exposes its provider and same-provider
// retry limit. It records routing latency even on errors. Failed or absent
// targets return unavailable; a successful target replaces the adapter's
// current selection.
func (p *inputTokensAttempt) Select(excluded map[int64]struct{}, pin int64) (failover.Selection, bool, error) {
	start := time.Now()
	selected, err := p.ports.Execution.SelectInputTokens(scheduler.WithRetryProvider(p.Context(), pin), p.call.Key.GroupID, p.call.PreviousResponseID, p.call.SessionHash, p.call.Model, p.call.RoutingModel, excluded, p.call.Platform)
	gatewayhttp.SetOpsLatencyMs(p.c, gatewayhttp.OpsRoutingLatencyMsKey, time.Since(start).Milliseconds())
	if err != nil {
		return failover.Selection{}, false, err
	}
	if selected.Target == nil {
		return failover.Selection{}, false, nil
	}
	provider := selected.Target.Snapshot()
	if pin != 0 && provider.ID != pin {
		if selected.Release != nil {
			selected.Release()
		}
		return failover.Selection{}, false, scheduler.ErrNoAvailableProviders
	}
	p.selection = selected
	gatewayhttp.SetOpsSelectedProvider(p.c, provider)
	return failover.Selection{Provider: provider, RetryLimit: selected.Target.RetryLimit()}, true, nil
}

// SelectionFailed writes a final preflight error after target selection fails.
// Local capability and continuation errors take precedence before a previous
// classified attempt is formatted through Exhausted. Initial empty selection
// writes unavailable output; selection business errors and model diagnostics
// format the remaining cases.
func (p *inputTokensAttempt) SelectionFailed(err error, last *failover.AttemptFailure, _ bool) {
	if err != nil {
		p.call.Log.Warn("openai_responses_input_tokens.provider_select_failed", zap.Error(err))
	}
	if gatewayhttp.WriteOpenAIModelAttributeError(p.c, err, false) {
		return
	}
	// Retain the last classified upstream error when subsequent selection
	// fails, giving the client the exhausted attempt's response policy
	// instead of fresh capacity output.
	if last != nil {
		p.Exhausted(last)
		return
	}
	if err == nil {
		gatewayhttp.MarkOpsRoutingCapacityLimited(p.c)
		writeOpenAITokenError(p.c, http.StatusServiceUnavailable, "api_error", "No available providers")
		return
	}
	if gatewayhttp.WriteGroupSelectionBusinessError(p.c, err, false, keyhttp.GetAPIKeyFromContext, gatewayprovider.ModelDisplayCatalogue{}, func(status int, kind, message string, _ bool) { writeOpenAITokenError(p.c, status, kind, message) }) {
		return
	}
	cls := tokenSelectionError(p.c, p.ports.ResolvedDiagnoser, p.call.Key, p.call.RoutingModel, p.call.Model)
	if !cls.ModelNotFound {
		gatewayhttp.MarkOpsRoutingCapacityLimitedIfNoAvailable(p.c, err)
	}
	writeOpenAITokenError(p.c, cls.Status, cls.ErrType, cls.Message)
}

// Forward counts the current captured target and retires its returned resource.
// Callers invoke it after Select; the selection argument is observation data,
// while the target comes from p.selection. Nil failure means counting
// completed, and classified upstream errors expose retry policy to the loop.
func (p *inputTokensAttempt) Forward(_ failover.Selection) *failover.AttemptFailure {
	start := time.Now()
	// Release the captured provider resource on every forwarding return,
	// including errors, so a retry wait cannot retain capacity from the
	// completed count.
	err := func() error {
		defer p.Release()
		return p.selection.Target.ForwardInputTokens(p.Context(), p.c, p.call.Body)
	}()
	gatewayhttp.SetOpsLatencyMs(p.c, gatewayhttp.OpsResponseLatencyMsKey, time.Since(start).Milliseconds())
	if err == nil {
		return nil
	}
	// Preserve upstream retry classification when returning to the counting
	// loop; ordinary errors remain policy-free and stop that loop through
	// its terminal observer.
	if original, ok := errors.AsType[*failover.UpstreamFailoverError](err); ok {
		return &failover.AttemptFailure{Cause: err, Policy: original.RetryFailure()}
	}
	return &failover.AttemptFailure{Cause: err}
}

// ForwardFailed logs an unclassified input-token count failure with its
// selected provider ID. When the client disconnected mid-request, it marks
// unwritten responses with 499 via FailoverClientGone and downgrades logging to
// info instead of emitting an error-level forward failure.
func (p *inputTokensAttempt) ForwardFailed(selected failover.Selection, err error) {
	// Mark canceled unwritten input-token requests with 499 and avoid error-level
	// logs when the client disconnected mid-request.
	if gatewayhttp.FailoverClientGone(p.c) {
		p.call.Log.Info("openai_responses_input_tokens.client_disconnected", zap.Int64("provider_id", selected.Provider.ID), zap.Error(err))
		return
	}
	p.call.Log.Error("openai_responses_input_tokens.forward_failed", zap.Int64("provider_id", selected.Provider.ID), zap.Error(err))
}

// Exhausted writes terminal OpenAI output using the classified attempt's
// upstream failure. Callers supply a nonnil failure. Error-rule matching and
// Ops hooks operate on that projection after forwarding has already released
// selected resources.
func (p *inputTokensAttempt) Exhausted(failure *failover.AttemptFailure) {
	var original *failover.UpstreamFailoverError
	errors.As(failure.Cause, &original)
	gatewayhttp.WriteOpenAIFailoverExhausted(
		p.c,
		gatewayhttp.ProjectOpenAIFailoverError(original),
		false,
		p.ports.Rules,
		gatewayhttp.FailoverErrorHooks{
			Upstream: func(c *gin.Context, status int, message string) {
				gatewayhttp.SetOpsUpstreamError(c, status, message, "")
			},
			ApplyRuleObservation: gatewayhttp.ApplyOpsErrorRuleObservation,
		},
		func(c *gin.Context, status int, kind, message string, _ bool) {
			writeOpenAITokenError(c, status, kind, message)
		},
	)
}

// Release also retires select-only resources when a pinned window expires.
func (p *inputTokensAttempt) Release() {
	if release := p.selection.Release; release != nil {
		p.selection.Release = nil
		release()
	}
}

// TempUnscheduleRetryableError forwards typed upstream failover errors to the
// configured temporary-unscheduler callback or an execution implementation that
// satisfies failover.TempUnscheduler[*failover.UpstreamFailoverError].
func (p *inputTokensAttempt) TempUnscheduleRetryableError(ctx context.Context, id int64, failure *failover.AttemptFailure) {
	if failure == nil {
		return
	}
	original, ok := errors.AsType[*failover.UpstreamFailoverError](failure.Cause)
	if !ok {
		return
	}
	if p.ports.TempUnschedule != nil {
		p.ports.TempUnschedule(ctx, id, original)
		return
	}
	if unscheduler, ok := p.ports.Execution.(failover.TempUnscheduler[*failover.UpstreamFailoverError]); ok {
		unscheduler.TempUnscheduleRetryableError(ctx, id, original)
	}
}
