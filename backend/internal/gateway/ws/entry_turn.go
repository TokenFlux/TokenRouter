package ws

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/gateway/modeltrace"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// entry_turn.go scopes callbacks to a selected provider. Each run retains
// the cancellation context chosen by preemption for that attempt only.

// entryAttempt owns one provider's callback state. A replacement receives
// fresh policy and request-record bindings under the same entry session.
type entryAttempt struct {
	session       *entrySession
	ctx           context.Context
	records       *entryAttemptRecords
	selection     *EntrySelection
	providerLimit int
	mapping       routing.GroupMappingResult
	fallback      []byte
	fast          atomic.Value
}

func (a *entryAttempt) providerContext() context.Context {
	provider := a.selection.Provider
	return telemetry.WithRequestProvider(a.ctx, provider.ID, provider.RequestIDHeader)
}

func (a *entryAttempt) contextForTurn(turn int) context.Context {
	return a.records.context(a.providerContext(), turn)
}

func (a *entryAttempt) hooks() *OpenAIIngressHooks {
	s := a.session
	a.fast.Store(s.input.Key.FastModePolicy)
	return &OpenAIIngressHooks{
		Chain:                  s.chain,
		ContextForTurn:         a.contextForTurn,
		ClientLifecycleContext: s.input.ClientLifecycleContext,
		InitialRequestModel:    s.clientModel,
		InitialTurnStartedAt:   s.input.FirstTurnStartedAt,
		EffortPolicy:           s.effortPolicy,
		EffortModel:            a.effortModel,
		ResolveFastModePolicy:  a.resolveFastModePolicy,
		ResolveRoutingModel:    a.resolveRoutingModel,
		BeforeRequest:          a.beforeRequest,
		BeforeTurn:             a.beforeTurn,
		OnUpstreamError:        a.onUpstreamError,
		AfterTurn:              a.afterTurn,
	}
}

func (a *entryAttempt) effortModel(model string) string {
	if model == "" || model == a.session.clientModel {
		return a.mapping.MappedModel
	}
	turnCtx, redirected, err := a.session.ports.Redirect(a.ctx, model)
	if err != nil {
		return ""
	}
	_, mapping := a.session.ports.Plan(turnCtx, redirected)
	return mapping.MappedModel
}

func (a *entryAttempt) resolveFastModePolicy(_ int) string {
	fallback, _ := a.fast.Load().(string)
	if !a.session.input.Key.RefreshFastPolicy {
		return fallback
	}
	policy, ok := a.session.ports.RefreshFast(a.ctx)
	// An unsuccessful refresh supplies no usable policy, so keep this attempt's
	// last accepted value for its per-frame Fast decision.
	if !ok {
		return fallback
	}

	a.fast.Store(policy)
	return policy
}

func (a *entryAttempt) resolveRoutingModel(turn int, requestedModel string, payload []byte) (string, error) {
	requestedModel = strings.TrimSpace(requestedModel)
	if requestedModel == "" {
		requestedModel = a.session.clientModel
	}
	turnFeatures, err := a.session.chain.Inspect(payload)
	if err != nil {
		return "", NewClientCloseError(1008, err.Error(), err)
	}
	a.records.setFeatures(turn, turnFeatures)
	turnCtx, redirectedModel, err := a.session.ports.Redirect(a.records.context(a.ctx, turn), requestedModel)
	if err != nil {
		return "", NewClientCloseError(1008, err.Error(), err)
	}
	turnCtx = requeststate.WithRoutingReasoningEffort(turnCtx, a.session.chain.RoutingEffort(payload, a.session.input.Codex))
	// Build this turn's route plan after Key redirection, so image intent and
	// selected-provider eligibility use the current group model while the
	// client identifier remains separate.
	turnCtx, turnMapping := a.session.ports.Plan(turnCtx, redirectedModel)
	mappedPayload, turnImageIntent := a.session.ports.ImageIntent(redirectedModel, payload, turnMapping)

	turnCtx = gatewayimage.WithResponsesImageSelection(turnCtx, mappedPayload, a.session.input.Codex)

	if turnImageIntent && a.session.input.Key.Group != nil && !a.session.input.Key.Group.ImagesAllowed {
		a.session.ports.FeatureDenied()
		return "", NewClientCloseError(
			1008,
			gatewayimage.ImageGenerationPermissionMessage,
			nil,
		)
	}
	if turnImageIntent {
		// Attach this turn's explicit image scope before rechecking the already
		// selected provider, so model-level image admission follows its current
		// payload intent.
		turnCtx = requeststate.WithOpenAIImageGenerationIntent(turnCtx)
	}
	turnCapability := turnImageIntent && a.session.input.Platform == "openai"
	routingModel, resolveErr := a.selection.Target.ResolveRouting(turnCtx, redirectedModel, turnCapability, mappedPayload)
	if resolveErr != nil {
		return "", NewClientCloseError(1008, EntryLocalRoutingErrorReason(redirectedModel, resolveErr), EntryLocalRoutingCause(resolveErr))
	}
	return routingModel, nil
}

func (a *entryAttempt) beforeRequest(turn int, payload []byte, originalModel, _ string) ([]byte, error) {
	turnContext := a.contextForTurn(turn)
	telemetry.UpdateRequest(turnContext, func(record *telemetry.RequestRecord) { record.Model = originalModel })
	if turn == 1 {
		return payload, nil
	}
	if err := wirejson.ValidateRequestObject(payload); err != nil {
		return payload, NewClientCloseError(1008, "invalid websocket request payload", err)
	}
	turnFeatures, err := a.session.chain.Inspect(payload)
	if err != nil {
		return payload, NewClientCloseError(1008, err.Error(), err)
	}
	if turnFeatures.Persistent && !a.session.input.Key.Group.AllowsOpenAIPersistent() {
		a.session.ports.PolicyDenied()
		return payload, NewClientCloseError(1008, PersistentReasoningDisabledReason, ErrPersistentReasoningDisabled)
	}
	a.records.setFeatures(turn, turnFeatures)
	rewrittenPayload, rewriteErr := modeltrace.RewriteAPIKeyAdditionalModels(payload, a.session.input.Key.ModelMapping)
	if rewriteErr != nil {
		return payload, NewClientCloseError(1008, "invalid websocket tool model", rewriteErr)
	}
	payload = rewrittenPayload
	payloadPreviousResponseID := strings.TrimSpace(gjson.GetBytes(payload, "previous_response_id").String())
	model := strings.TrimSpace(originalModel)
	if model == "" {
		model = strings.TrimSpace(gjson.GetBytes(payload, "model").String())
	}
	if model == "" {
		model = a.session.clientModel
	}
	_, model, err = a.session.ports.Redirect(a.ctx, model)
	if err != nil {
		return payload, NewClientCloseError(1008, err.Error(), err)
	}
	snapshot := a.session.ports.CaptureCyber(payload)
	a.session.storeCyber(turn, snapshot)
	if rejection := a.session.ports.Moderate(a.ctx, model, payload); rejection != nil {
		return payload, rejection
	}
	if payloadPreviousResponseID != "" {
		if wire.ClassifyOpenAIPreviousResponseIDKind(payloadPreviousResponseID) == "message_id" {
			return payload, NewClientCloseError(1008, "previous_response_id must be a response.id (resp_*), not a message id", nil)
		}
		if denied := a.session.checkContinuation(a.ctx, payloadPreviousResponseID); denied != nil {
			return payload, denied
		}
	}
	if explicitHash := a.session.ports.ExplicitHash(payload); explicitHash != "" {
		if err := a.session.ports.Isolate(a.ctx, "openai", explicitHash); err != nil {
			return payload, err
		}
	}
	return payload, nil
}

func (a *entryAttempt) onUpstreamError(turn int, originalModel string, statusCode int, responseBody []byte, warningText string) {
	model := strings.TrimSpace(originalModel)
	if model == "" {
		model = a.session.clientModel
	}
	a.selection.Target.Warning(a.ctx, model, statusCode, responseBody, warningText, a.session.loadCyber(turn))
}

// canComplete separates a billable receipt from the turn's delivery outcome.
// A warmup or a replayable attempt cannot own settlement. In a failed turn,
// diagnostic metadata alone is insufficient, but an explicit zero is valid.
func (c TurnCapture) canComplete(retry bool) bool {
	r := c.Result
	if retry || r == nil || r.LocalWarmup {
		return false
	}
	if c.Err == nil && r.UpstreamTerminalEvent != "response.failed" {
		return true
	}
	return r.ImageCount > 0 || r.SearchCount > 0 || r.WebSearchCalls > 0 || r.TokenEvidence().State == protocol.UsageValid
}

// afterTurn closes the turn record before releasing its Key reservation.
// Retryable attempts keep the logical turn and allowance for the next provider.
func (a *entryAttempt) afterTurn(capture TurnCapture) {
	turn := capture.Turn
	result := capture.Result
	turnErr := capture.Err
	if turnErr == nil && result != nil && entrySucceeded(result) {
		// Local continuation uses the accepted request, never the pending
		// frame. Failed attempts must not change the next turn's selection.
		a.session.chain.Record(result.RequestID, capture.RequestBody, result.RequestedReasoningEffort)
	}
	// Record retry classification before releasing the Key reservation: a
	// failed attempt that can select another provider retains the same logical
	// turn identity and allowance.
	turnFailover, _ := errors.AsType[*failover.UpstreamFailoverError](turnErr)
	requestRetry := turnFailover.ShouldRetryNextProvider()
	requestCtx := a.records.finish(a.providerContext(), capture, a.selection.Provider.ID, a.selection.Provider.Platform, requestRetry)
	if !requestRetry {
		a.session.leases.releaseKey()
		// Release this turn's cost hold on any non-retry exit that does not
		// hand ownership over to asynchronous completion submission below.
		defer func() {
			if handle, ok := requeststate.CostHoldHandleFromContext(requestCtx); ok {
				handle.Release(requestCtx)
			}
		}()
	}
	turnClientModel := strings.TrimSpace(capture.OriginalModel)
	if turnClientModel == "" {
		turnClientModel = a.session.clientModel
	}
	// This immutable Key already admitted the turn before dispatch.
	turnCtx, turnModel, _ := a.session.ports.Redirect(requestCtx, turnClientModel)
	turnCtx = requeststate.WithRoutingReasoningEffort(turnCtx, a.session.chain.RoutingEffort(capture.RequestBody, a.session.input.Codex))
	// Resolve completion from this turn's client model and request context, so
	// its group billing source and redirect trace do not borrow another turn's
	// mapped identity.
	turnCtx, turnGroupMapping := a.session.ports.Plan(turnCtx, turnModel)
	a.session.leases.releaseTurn()
	defer a.session.ports.ClearCyber()
	turnRequestBody := capture.RequestBody
	// A capture without request bytes uses the retained first-request body for
	// risk recording, preserving an available payload hash and policy input on
	// that path.
	if len(turnRequestBody) == 0 {
		turnRequestBody = a.fallback
	}
	cyberPolicyHandled := a.selection.Target.RecordMarked(turnCtx, turnModel, turnErr != nil, turnRequestBody, turnGroupMapping.ToUsageFields(turnModel, ""), billing.HashUsageRequestPayload(turnRequestBody))

	if cyberPolicyHandled {
		a.session.blocked.Store(true)
	}
	defer a.session.clearCyber(turn)
	if !capture.canComplete(requestRetry) || (turnErr != nil && cyberPolicyHandled) {
		return
	}
	if turnErr != nil && result.ImageCount > 0 {
		a.session.log.Warn("openai.websocket_partial_error_with_image_result",
			zap.Int64("provider_id", a.selection.Provider.ID), zap.Int("image_count", result.ImageCount), zap.Error(turnErr))
	}
	// Select this turn's billing identity before completion capture, allowing
	// the group's requested or mapped source to override the result's initial
	// billing candidate.
	result.BillingModel = EntryBillingModel(result, turnGroupMapping, turnModel, result.UpstreamModel)
	if a.selection.Provider.Type == "oauth" {
		a.selection.Target.UpdateUsage(a.ctx, result.ResponseHeaders)
	}
	// A transport error is attributed by the outer session when the relay
	// exits. Recording partial usage must not publish a second scheduler outcome.
	if turnErr == nil {
		scheduleModel := strings.TrimSpace(result.UpstreamModel)
		// Use provider mapping when the result omits its upstream model, keeping
		// health feedback attached to the selected turn's scheduling identity.
		if scheduleModel == "" {
			scheduleModel = a.selection.Target.MappedModel(turnCtx, turnGroupMapping.MappedModel)
		}
		a.selection.Target.Report(scheduleModel, entrySucceeded(result), result.Timings.TTFTMs())
	}
	// Capture under the turn identity before crossing the asynchronous boundary.
	completionInput := a.selection.Target.PrepareCompletion(turnCtx, result, capture, turnModel, turnGroupMapping, turnRequestBody, cyberPolicyHandled)
	a.session.ports.SubmitCompletion(timing.WithPerformance(turnCtx, result.Timings), completionInput, result.ImageCount)
}
