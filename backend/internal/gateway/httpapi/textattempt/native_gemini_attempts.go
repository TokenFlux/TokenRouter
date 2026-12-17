package textattempt

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	textflow "github.com/TokenFlux/TokenRouter/internal/gateway/text"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolgemini "github.com/TokenFlux/TokenRouter/internal/protocol/gemini"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// native_gemini_attempts.go executes Gemini /v1beta/models/* attempts across
// native Gemini or Antigravity providers and single-step converted text
// protocols while preserving raw client request bytes across failovers.
// Selection records signature-ownership transitions without mutating b.body so
// mixed-provider failover and multi-turn trc1 continuity envelopes never lose
// carrier payloads or 64-bit integer precision before a target protocol is
// resolved.
//
// Native Gemini attempts unpack or strip token-path trc1 envelopes per attempt,
// apply bare thoughtSignature dummy cleanup only on that attempt's local copy,
// and record completions through CaptureMessages. Non-Gemini protocol attempts
// dispatch countTokens through ForwardConvertedGeminiCountTokens without
// billing or execute generation through UnifiedTextExecutor.GenerateContent and
// record completions through CaptureOpenAI so total-input and NativeUsage
// billing semantics stay aligned.

// nativeGeminiAttemptBridge adapts Gemini-native requests with Google error
// output and Gemini wait handling.
type nativeGeminiAttemptBridge struct {
	messageAttemptBridge // embedded admitted native request state
	// modelName is the mapped native model; action is the requested Google
	// method name.
	modelName, action string
	stream            bool // native client streaming intent
	// native HTTP capacity helper
	geminiConcurrency *gatewayhttp.ConcurrencyHelper
	acquireImage      func() bool // optional admission for inferred image-only models
	useDigestFallback bool        // digest affinity persistence enabled
	// geminiDigestChain stores the current digest chain; geminiPrefixHash
	// stores its transcript prefix hash; geminiSessionUUID is the session
	// identifier; matchedDigestChain names the previously matched chain.
	// Complete saves these together when useDigestFallback is true and the
	// current chain and prefix hash are nonempty.
	geminiDigestChain, geminiPrefixHash, geminiSessionUUID, matchedDigestChain string
	// admitted group pricing mapping
	groupMapping routing.GroupMappingResult
	// serial thought-signature ownership tracker
	signatureState requeststate.GeminiSignatureState
	// cleanNativeSignatures latches true once signatureState requests bare
	// native thoughtSignature replacement on this request, keeping b.body immutable.
	cleanNativeSignatures bool
	// convertedResult retains the last converted non-Gemini generation result
	// for CaptureOpenAI completion recording.
	convertedResult *forwardcore.OpenAIResult
	// lastAttemptConverted tracks whether the latest Forward call ran through
	// the converted non-Gemini branch so OtherFailure can synthesize a fallback
	// Google 502 if preparation failed before writing to b.c.
	lastAttemptConverted bool
}

// Select retains a Gemini /v1beta candidate provider and records whether native
// bare thoughtSignature history requires cleanup without mutating b.body.
// Keeping b.body immutable preserves trc1 continuity carriers and integer
// precision across mixed-provider failovers and converted retries.
func (b *nativeGeminiAttemptBridge) Select(excluded map[int64]struct{}) (textflow.Selection, error) {
	// Selection receives the client model because shared scheduling resolves
	// group mapping before validating the selected provider's supported model.
	var err error
	b.selection, err = b.binding().selectProvider(b.c.Request.Context(), b.apiKey.GroupID, b.sessionKey, b.reqModel, excluded)
	if err != nil {
		return textflow.Selection{}, err
	}
	b.provider = b.selection.Provider
	b.reportedFailureProviderID = 0
	gatewayhttp.SetOpsSelectedProvider(b.c, b.provider.Record.RoutingSnapshot())
	if b.sessionKey != "" && b.binding().trackSession != nil {
		b.binding().trackSession(b.sessionAttempts, b.provider, b.sessionKey)
	}
	var bareSigBody []byte
	if protocolgemini.HasBareThoughtSignature(b.body, ir.CarrierPrefix) {
		bareSigBody = b.body
	}
	change := b.signatureState.Select(b.provider.Record.ID, b.sessionKey != "", bareSigBody)
	// Latch bare-signature cleanup across retries once signatureState invalidates
	// bare native signatures so b.body and trc1 envelopes stay immutable.
	if change.Clean && len(bareSigBody) > 0 {
		b.cleanNativeSignatures = true
		if change.Missing {
			b.reqLog.Info("gemini.sticky_session_binding_missing", zap.Bool("clean_thought_signature", true))
		} else {
			b.reqLog.Info("gemini.sticky_session_provider_switched", zap.Int64("from_provider_id", change.PreviousProviderID), zap.Int64("to_provider_id", b.provider.Record.ID), zap.Bool("clean_thought_signature", true))
		}
	}
	return gatewaycapture.CaptureTextSelectionForResult(b.selection, b.provider), nil
}

// FirstSelectionFailure presents unsupported group models using a Google
// permission error. Other failures use group-scoped availability diagnosis
// respecting any forced platform; non-model failures retain selection details
// in their message and may record routing capacity limitation before Google
// error output.
func (b *nativeGeminiAttemptBridge) FirstSelectionFailure(err error, _ bool) {
	if routing.IsModelAttributeError(err) {
		failure := apperror.FromError(err)
		gatewayhttp.MarkOpsClientBusinessLimited(b.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalFeatureGate)
		gatewayhttp.WriteGoogleError(b.c, int(failure.Code), failure.Message)
		return
	}
	if handleGeminiGroupModelUnsupportedError(b.c, err) {
		return
	}
	cls := classifyNoProviderErrorFromGin(b.c, b.binding().diagnoser, b.apiKey, b.reqModel, b.reqModel, b.platform)
	if !cls.ModelNotFound {
		gatewayhttp.MarkOpsRoutingCapacityLimitedIfNoAvailable(b.c, err)
	}
	message := cls.Message
	if !cls.ModelNotFound {
		message = "No available Gemini providers: " + err.Error()
	}
	gatewayhttp.WriteGoogleError(b.c, cls.Status, message)
}

// Acquire adopts Gemini provider ownership or registers waiting before bounded
// slot acquisition. Missing plans and denied queue admission write Google
// errors. The returned ownership is wrapped for request cancellation and later
// forwarding cleanup. Acceptance freezes initial HTTP admission before sticky
// persistence; retries preserve that first endpoint and isolate later waiting.
//
// Only allowed wait registrations are released, and WaitResult itself decides
// whether a counter was confirmed. Successful waiting removes queue occupancy
// before sticky binding; binding failure is diagnostic and retains the usable
// slot. Deferred wait cleanup covers failure and cancellation paths, while a
// locally cleared flag prevents repeated success cleanup from removing another
// entry.
func (b *nativeGeminiAttemptBridge) Acquire() bool {
	// Adopt active selection capacity before registering wait ownership;
	// waiting replaces the release callback only after its provider slot is
	// actually obtained.
	b.providerReleaseFunc = b.selection.ReleaseFunc
	if b.selection.Acquired {
		gatewayhttp.MarkOpsProviderSlotAcquired(b.c)
	} else {
		if b.selection.WaitPlan == nil {
			gatewayhttp.MarkOpsRoutingCapacityLimited(b.c)
			gatewayhttp.WriteGoogleError(b.c, http.StatusServiceUnavailable, "No available Gemini providers")
			return false
		}
		providerWaitCounted := false
		waitEntry, err := b.geminiConcurrency.EnterProviderWait(b.c.Request.Context(), b.provider.Record.ID, b.selection.WaitPlan.MaxWaiting)
		canWait := waitEntry.Allowed
		// An error entering wait registration leaves no acquired entry;
		// log it and proceed to the bounded provider acquisition path,
		// which retains its own error handling.
		if err != nil {
			b.reqLog.Warn("gemini.provider_wait_counter_increment_failed", zap.Int64("provider_id", b.provider.Record.ID), zap.Error(err))
		} else if !canWait {
			b.reqLog.Info("gemini.provider_wait_queue_full",
				zap.Int64("provider_id", b.provider.Record.ID),
				zap.Int("max_waiting", b.selection.WaitPlan.MaxWaiting),
			)
			gatewayhttp.WriteGoogleError(b.c, http.StatusTooManyRequests, "Too many pending requests, please retry later")
			return false
		}
		if err == nil && canWait {
			providerWaitCounted = true
		}
		// Waiting failure and cancellation still release an allowed
		// registration. WaitResult skips uncertain increments, and the
		// success path clears this local flag after early cleanup.
		defer func() {
			if providerWaitCounted {
				waitEntry.Release()
			}
		}()

		b.providerReleaseFunc, err = b.geminiConcurrency.AcquireProviderSlotWithWaitTimeout(
			b.c,
			b.provider.Record.ID,
			b.selection.WaitPlan.MaxConcurrency,
			b.selection.WaitPlan.Timeout,
			b.stream,
			b.streamStarted,
		)
		if err != nil {
			b.reqLog.Warn("gemini.provider_slot_acquire_failed", zap.Int64("provider_id", b.provider.Record.ID), zap.Error(err))
			gatewayhttp.WriteGoogleError(b.c, http.StatusTooManyRequests, err.Error())
			return false
		}
		// Remove allowed wait ownership before publishing stickiness so
		// the selected active request no longer occupies a confirmed
		// queue entry during that cache write.
		if providerWaitCounted {
			waitEntry.Release()
			providerWaitCounted = false
		}
		gatewayhttp.MarkOpsProviderSlotAcquired(b.c)
		// Sticky persistence failure leaves the acquired slot available to
		// this attempt, while preserved escaped bindings skip overwriting
		// the stored session affinity until upstream forwarding succeeds.
		if b.selection == nil || !b.selection.PreserveStickyBinding {
			if err := b.binding().bindSticky(b.c.Request.Context(), b.apiKey.GroupID, b.sessionKey, b.provider.Record.ID); err != nil {
				b.reqLog.Warn("gemini.bind_sticky_session_failed", zap.Int64("provider_id", b.provider.Record.ID), zap.Error(err))
			}
		}
	}
	// Wrap active provider ownership for cancellation as well as forwarding
	// return, sharing one release when request teardown and completion
	// overlap.
	b.providerReleaseFunc = scheduler.WrapRelease(b.c.Request.Context(), scheduler.ReleaseOnCancel, b.providerReleaseFunc)
	if b.sessionAttempts != nil {
		b.sessionAttempts.Own(b.provider.Record.ID, b.providerReleaseFunc)
	}

	return true
}

// Forward executes the selected native or converted Gemini action and releases
// its provider callback on return. Native generation actions recheck the
// effective billing model price for every attempt, while converted targets run
// preflight pricing inside UnifiedTextExecutor or delegate counting locally.
//
// Missing price stops before forwarding with local Google policy output. Other
// pricing failures retain their cause and write a safe server error. A positive
// switch count is added to the execution context without replacing Gin context.
// After a platform call, scheduler feedback receives its success flag and any
// retained result; cleanup follows when this function returns. Partial results
// and typed failover remain separate loop evidence.
// @project-doc docs/domains/routing_and_billing.md#missing_model_pricing
func (b *nativeGeminiAttemptBridge) Forward(state textflow.AttemptState) textflow.Outcome {
	if b.providerReleaseFunc != nil {
		defer b.providerReleaseFunc()
	}
	b.result = nil
	b.convertedResult = nil
	b.lastAttemptConverted = false

	requestCtx := b.c.Request.Context()
	if state.SwitchCount > 0 {
		requestCtx = requeststate.WithProviderSwitchCount(requestCtx, state.SwitchCount)
	}

	attemptProvider, nativeRoute, routeErr := resolveGeminiAttemptTarget(requestCtx, b.provider, b.action)
	if routeErr != nil {
		b.reqLog.Error("gemini.pricing_check_failed", zap.Error(routeErr))
		gatewayhttp.WriteGoogleError(b.c, http.StatusInternalServerError, "Failed to check model pricing")
		return textflow.Outcome{Err: routeErr, Stop: true}
	}
	if b.acquireImage != nil && attemptProvider.Route.Image() && !b.acquireImage() {
		return textflow.Outcome{Stop: true, Err: errors.New("image generation concurrency limit exceeded")}
	}
	if !nativeRoute {
		b.lastAttemptConverted = true
		return b.forwardConvertedAttempt(requestCtx, attemptProvider)
	}

	// Token counting is handled by the platform executor; each native generation
	// attempt checks pricing and cost-guard admission again.
	if b.action == "generateContent" || b.action == "streamGenerateContent" {
		billingModel, resolved, err := gatewayhttp.ResolveTextModelPricing(
			requestCtx, b.binding().pricing, b.apiKey, b.provider,
			b.reqModel, b.modelName, nil, protocol.ProtocolGeminiGenerateContent,
		)
		if err != nil {
			if errors.Is(err, admission.ErrModelPricingRejected) {
				gatewayhttp.MarkOpsClientBusinessLimited(b.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
				gatewayhttp.WriteGoogleError(b.c, http.StatusBadRequest, admission.ModelPricingUnavailableMessage)
			} else {
				b.reqLog.Error("gemini.pricing_check_failed", zap.Error(err))
				gatewayhttp.WriteGoogleError(b.c, http.StatusInternalServerError, "Failed to check model pricing")
			}
			return textflow.Outcome{Err: err, Stop: true}
		}
		if b.binding().costGuard != nil && resolved != nil {
			sub, _ := gatewayhttp.SubscriptionFromContext(b.c)
			if err = gatewayhttp.CheckChatCostGuard(requestCtx, b.binding().costGuard, gatewayhttp.ErrorRequestID(b.c), b.apiKey, sub, resolved, billingModel, b.body); err != nil {
				if admission.IsChatCostRejected(err) {
					gatewayhttp.WriteChatCostRejectedError(b.c, protocol.ProtocolGeminiGenerateContent, err)
				} else {
					b.reqLog.Error("gemini.cost_guard_check_failed", zap.Error(err))
					gatewayhttp.WriteGoogleError(b.c, http.StatusInternalServerError, "Failed to evaluate request cost guard")
				}
				return textflow.Outcome{Err: err, Stop: true}
			}
		}
	}

	attemptBody, prepErr := b.prepareNativeAttemptBody(requestCtx, attemptProvider)
	if prepErr != nil {
		gatewayhttp.WriteGoogleError(b.c, http.StatusBadRequest, "Failed to parse request body")
		return textflow.Outcome{Err: prepErr, Stop: true}
	}

	// Capture after admission and pricing so queue heartbeats cannot become real
	// output attributed to this forwarding attempt when deciding whether to retry.
	before := gatewayhttp.HeartbeatAdjustedWrittenSize(b.c)
	var nativeResult *forwardcore.MessagesResult
	var err error
	sessionGroupID := derefGroupID(b.apiKey.GroupID)
	if b.provider.Record.Platform == capability.PlatformAntigravity {
		nativeResult, err = b.binding().forwardAntigravityGemini(
			requestCtx,
			b.c,
			b.provider,
			b.modelName,
			b.action,
			b.stream,
			attemptBody,
			forwardcore.WithGeminiSession(sessionGroupID, b.sessionKey),
		)
	} else {
		nativeResult, err = b.binding().forwardGeminiNative(requestCtx, b.c, b.provider, b.modelName, b.action, b.stream, attemptBody)
	}
	b.result = nativeResult
	b.reportAttemptSchedule(err)
	attemptResult := messageObservedAttempt(nativeResult, err)
	// Preserve native Gemini's entry rule that errored native streams retain
	// AttemptResult observations without submitting partial billing records,
	// while converted non-Gemini attempts retain convertedResult for partial settlement.
	if err != nil {
		b.result = nil
	}
	out := textflow.Outcome{Attempt: attemptResult, Err: err, HasResult: b.result != nil, OutputChanged: gatewayhttp.HeartbeatAdjustedWrittenSize(b.c) != before}
	out.Attempt.HTTPCommitted = b.c.Writer.Written()
	out.Attempt.RetryCommitted = out.OutputChanged
	if retry, ok := errors.AsType[*forwardcore.UpstreamFailoverError](err); ok {
		out.Failure = &textflow.AttemptFailure{Cause: err, Policy: retry.RetryFailure()}
	}
	return out
}

// resolveGeminiAttemptTarget resolves target's per-attempt protocol route and
// reports whether execution stays on native Gemini/Antigravity transport.
// Gemini and Antigravity platforms stay native without an early route check so
// generation pricing preflight preserves its existing route-error handling,
// while non-Google platforms (such as OpenCode Gemini models) route countTokens
// through local converted estimation because they expose no :countTokens URL.
func resolveGeminiAttemptTarget(
	ctx context.Context,
	target *gatewaycapture.ExecutionProvider,
	action string,
) (*gatewaycapture.ExecutionProvider, bool, error) {
	if target == nil {
		return nil, true, nil
	}
	switch target.Record.Platform {
	case capability.PlatformGemini, capability.PlatformAntigravity:
		if !requeststate.ImageIntentFromContext(ctx).Infer {
			return target, true, nil
		}
	}
	resolved, err := gatewaycapture.ProviderForProtocolAttempt(ctx, target)
	if err != nil {
		return nil, false, err
	}
	if action == "countTokens" {
		return resolved, false, nil
	}
	if resolved.Route.Protocol() == protocol.ProtocolGeminiGenerateContent {
		return resolved, true, nil
	}
	return resolved, false, nil
}

// prepareNativeAttemptBody cleans bare cross-provider thoughtSignatures before
// unpacking matching trc1 continuity envelopes or stripping foreign trc1:*
// carriers on a local per-attempt body slice, then fills missing functionCall
// signatures on native Antigravity gemini-* routes. b.body stays untouched.
func (b *nativeGeminiAttemptBridge) prepareNativeAttemptBody(
	ctx context.Context,
	target *gatewaycapture.ExecutionProvider,
) ([]byte, error) {
	attemptBody := b.body
	upstreamModel := b.modelName
	if target != nil {
		policy := gatewaycapture.ExecutionModelPolicy(target).WithContext(ctx)
		if target.Record.Platform == capability.PlatformGemini {
			upstreamModel = policy.Mapped(b.modelName)
		} else {
			upstreamModel = policy.UpstreamModel(ctx, b.modelName)
		}
	}
	antigravityModel := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(upstreamModel)), "models/")
	isAntigravity := target != nil && target.Record.Platform == capability.PlatformAntigravity
	isAntigravityClaude := isAntigravity && strings.HasPrefix(antigravityModel, "claude-")
	isAntigravityGemini := isAntigravity && strings.HasPrefix(antigravityModel, "gemini-")

	if b.cleanNativeSignatures && b.action != "countTokens" {
		placeholder := protocolgemini.DummyThoughtSignature
		if isAntigravityClaude {
			placeholder = ""
		}
		attemptBody = protocolgemini.CleanBareThoughtSignatures(
			attemptBody,
			placeholder,
			ir.CarrierPrefix,
		)
	}
	if bytes.Contains(attemptBody, []byte(ir.CarrierPrefix)) &&
		(b.action == "generateContent" || b.action == "streamGenerateContent" || b.action == "countTokens") {
		res, err := gatewaycapture.ResolveModelAttributes(
			ctx,
			target,
			upstreamModel,
			b.binding().geminiAttributes,
			string(protocol.ProtocolGeminiGenerateContent),
		)
		if err != nil {
			return nil, err
		}
		if b.action == "countTokens" {
			// Mark countTokens on the resolved target so ConversionDialect omits
			// non-Base64 dummy signature placeholders on Google countTokens payloads.
			res.Target.Endpoint = "countTokens"
		}
		rewritten, _, err := gatewaycapture.PrepareNativeReplayWithResolution(
			ctx,
			target,
			res,
			attemptBody,
			protocol.ProtocolGeminiGenerateContent,
			protocol.ProtocolGeminiGenerateContent,
		)
		if err != nil {
			return nil, err
		}
		attemptBody = rewritten
	}
	if isAntigravityGemini && (b.action == "generateContent" || b.action == "streamGenerateContent") {
		attemptBody = protocolgemini.NativeEnsureGeminiFunctionCallThoughtSignatures(
			protocolgemini.DummyThoughtSignature,
			attemptBody,
		)
	}
	return attemptBody, nil
}

// forwardConvertedAttempt dispatches a non-Gemini target protocol attempt for
// countTokens, generateContent, or streamGenerateContent, leaving countTokens
// free of billing results while retaining convertedResult for generation.
func (b *nativeGeminiAttemptBridge) forwardConvertedAttempt(
	requestCtx context.Context,
	attemptProvider *gatewaycapture.ExecutionProvider,
) textflow.Outcome {
	before := gatewayhttp.HeartbeatAdjustedWrittenSize(b.c)
	switch b.action {
	case "countTokens":
		if b.binding().forwardGeminiCountTokens == nil {
			gatewayhttp.WriteGoogleError(b.c, http.StatusServiceUnavailable, "Token count service is unavailable")
			return textflow.Outcome{Err: errors.New("gemini countTokens executor is unavailable"), Stop: true}
		}
		err := b.binding().forwardGeminiCountTokens(requestCtx, b.c, attemptProvider, b.body, b.reqModel, b.modelName)
		b.reportAttemptSchedule(err)
		outputChanged := gatewayhttp.HeartbeatAdjustedWrittenSize(b.c) != before
		out := textflow.Outcome{
			Attempt: upstream.AttemptResult{
				Served:         err == nil,
				Cancelled:      errors.Is(err, context.Canceled),
				HTTPCommitted:  b.c.Writer.Written(),
				RetryCommitted: outputChanged || gatewayhttp.IsResponseCommitted(b.c),
			},
			Err:           err,
			HasResult:     false,
			OutputChanged: outputChanged,
		}
		if retry, ok := errors.AsType[*forwardcore.UpstreamFailoverError](err); ok {
			out.Failure = &textflow.AttemptFailure{Cause: err, Policy: retry.RetryFailure()}
		}
		return out

	case "generateContent", "streamGenerateContent":
		if b.binding().forwardGeminiConverted == nil {
			gatewayhttp.WriteGoogleError(b.c, http.StatusServiceUnavailable, "Protocol conversion service is unavailable")
			return textflow.Outcome{Err: errors.New("gemini converted executor is unavailable"), Stop: true}
		}
		var err error
		b.convertedResult, err = b.binding().forwardGeminiConverted(
			requestCtx,
			b.c,
			attemptProvider,
			b.body,
			b.convertedPromptCacheKey(),
			b.reqModel,
			b.modelName,
			b.stream,
		)
		b.reportConvertedAttemptSchedule(err)
		outputChanged := gatewayhttp.HeartbeatAdjustedWrittenSize(b.c) != before
		out := textflow.Outcome{
			Attempt:       geminiConvertedObservedAttempt(b.convertedResult, err),
			Err:           err,
			HasResult:     b.convertedResult != nil,
			OutputChanged: outputChanged,
		}
		out.Attempt.HTTPCommitted = b.c.Writer.Written()
		out.Attempt.RetryCommitted = outputChanged || gatewayhttp.IsResponseCommitted(b.c)
		var policy *anthropic.BetaBlockedError
		var retry *forwardcore.UpstreamFailoverError
		switch {
		case errors.As(err, &policy):
			out.Kind = textflow.FailurePolicy
		case errors.As(err, &retry):
			out.Failure = &textflow.AttemptFailure{Cause: err, Policy: retry.RetryFailure()}
		}
		return out

	default:
		err := errors.New("unsupported Gemini action: " + b.action)
		gatewayhttp.WriteGoogleError(b.c, http.StatusNotFound, "Unsupported Gemini action: "+b.action)
		return textflow.Outcome{Err: err, Stop: true}
	}
}

// reportConvertedAttemptSchedule projects convertedResult timing and disconnect
// evidence into a temporary MessagesResult view for advanced scheduler feedback
// without clobbering b.result.
func (b *nativeGeminiAttemptBridge) reportConvertedAttemptSchedule(err error) {
	if b.provider == nil {
		return
	}
	var projected *forwardcore.MessagesResult
	if b.convertedResult != nil {
		projected = &forwardcore.MessagesResult{
			RequestID:        b.convertedResult.RequestID,
			Model:            b.convertedResult.Model,
			UpstreamModel:    b.convertedResult.UpstreamModel,
			Stream:           b.convertedResult.Stream,
			Duration:         b.convertedResult.Duration,
			Timings:          b.convertedResult.Timings,
			ClientDisconnect: b.convertedResult.ClientDisconnect,
		}
	}
	if err == nil {
		b.reportedFailureProviderID = 0
		b.binding().reportSchedule(b.selection, b.provider.Record.ID, true, projected)
		return
	}
	clientDisconnected := (b.convertedResult != nil && b.convertedResult.ClientDisconnect) ||
		(b.c != nil && b.c.Request != nil && b.c.Request.Context().Err() != nil)
	if clientDisconnected || shouldSkipTextAttemptScheduleFailure(b.c, err) {
		return
	}
	if b.reportedFailureProviderID == b.provider.Record.ID {
		return
	}
	b.reportedFailureProviderID = b.provider.Record.ID
	b.binding().reportSchedule(b.selection, b.provider.Record.ID, false, projected)
}

// geminiConvertedObservedAttempt projects an OpenAIResult from
// UnifiedTextExecutor.GenerateContent into upstream.AttemptResult so the serial
// text loop evaluates Served, HasUsage, and Cancelled identically to compatible
// text routes.
func geminiConvertedObservedAttempt(result *forwardcore.OpenAIResult, err error) upstream.AttemptResult {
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
	out.Usage = upstream.TokenUsage{
		InputTokens:              result.Usage.InputTokens,
		OutputTokens:             result.Usage.OutputTokens,
		CacheCreationInputTokens: result.Usage.CacheCreationInputTokens,
		CacheReadInputTokens:     result.Usage.CacheReadInputTokens,
		ImageOutputTokens:        result.Usage.ImageOutputTokens,
	}
	if result.NativeUsage != nil {
		out.Usage = *result.NativeUsage
	}
	out.ImageInputTokens = result.Usage.ImageInputTokens
	out.HasUsage = out.Usage.HasObservedTokens() || result.ImageCount > 0 || result.SearchCount > 0 || result.WebSearchCalls > 0 || result.AudioUsage != nil || result.Usage.ImageInputTokens > 0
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

// PolicyFailure presents a recognized Anthropic beta-block policy error in the
// Google Gemini error envelope and records local business limitation.
func (b *nativeGeminiAttemptBridge) PolicyFailure(err error) {
	if original, ok := errors.AsType[*anthropic.BetaBlockedError](err); ok {
		gatewayhttp.MarkOpsClientBusinessLimited(b.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		gatewayhttp.WriteGoogleError(b.c, http.StatusBadRequest, original.Message)
	}
}

// OtherFailure logs the native platform error after forwarding has supplied
// client presentation. Client disconnections retain committed headers or select
// 499 via FailoverClientGone and log at info level instead of emitting an error
// log.
func (b *nativeGeminiAttemptBridge) OtherFailure(err error) {
	// Record client disconnects at info level and select 499 when unwritten so
	// access logs do not emit status 0 or error-level forward failures.
	clientDisconnect := (b.result != nil && b.result.ClientDisconnect) ||
		(b.convertedResult != nil && b.convertedResult.ClientDisconnect)
	if gatewayhttp.MarkClientDisconnect(b.c, clientDisconnect) {
		b.reqLog.Info("gemini.client_disconnected", zap.Int64("provider_id", b.provider.Record.ID), zap.Error(err))
		return
	}
	if b.lastAttemptConverted &&
		b.c != nil &&
		(!b.c.Writer.Written() || gatewayhttp.CommittedSSE(b.c)) &&
		!gatewayhttp.IsResponseCommitted(b.c) &&
		!gatewayhttp.TerminalSSEDelivered(b.c) {
		gatewayhttp.WriteGoogleError(b.c, http.StatusBadGateway, "Upstream request failed")
	}
	// The platform forwarder owns the client error response.
	b.reqLog.Error("gemini.forward_failed", zap.Int64("provider_id", b.provider.Record.ID), zap.Error(err))
}

// Complete captures a nonnil native or converted result and admitted funding
// for usage submission. Converted non-Gemini executions build snapshots via
// CaptureOpenAI and submit to openAIRecorder with compatible input-bucket
// accounting, while native Gemini and Antigravity executions use CaptureMessages.
//
// Digest fallback affinity is saved before capture when the retained chain and
// prefix qualify. A cache failure logs its cause and recording proceeds.
// The switch count identifies the attempt in diagnostics. Both completion
// paths take their token counts from the result returned by that attempt.
func (b *nativeGeminiAttemptBridge) Complete(state textflow.AttemptState) {
	if b.result == nil && b.convertedResult == nil {
		return
	}
	completionActorID := b.subject.UserID
	completionModel := b.modelName
	// Capture request metadata while the HTTP context is available.
	userAgent := b.c.GetHeader("User-Agent")
	clientIP := clientip.GetClientIP(b.c)

	// Save qualifying digest affinity before usage capture so later
	// requests can match this provider history; cache failure remains
	// diagnostic and recording proceeds.
	if b.useDigestFallback && b.geminiDigestChain != "" && b.geminiPrefixHash != "" && b.binding().saveGeminiSession != nil {
		if err := b.binding().saveGeminiSession(
			b.c.Request.Context(),
			derefGroupID(b.apiKey.GroupID),
			b.geminiPrefixHash,
			b.geminiDigestChain,
			b.geminiSessionUUID,
			b.provider.Record.ID,
			b.matchedDigestChain,
		); err != nil {
			b.reqLog.Warn("gemini.digest_session_save_failed", zap.Int64("provider_id", b.provider.Record.ID), zap.Error(err))
		}
	}

	// Prepare metadata for submission to the configured usage worker pool.
	requestPayloadHash := billing.HashUsageRequestPayload(b.body)
	inboundEndpoint := gatewayhttp.GetInboundEndpoint(b.c)
	clientSessionID := gatewayhttp.ExtractClientSessionID(b.c)

	if b.convertedResult != nil {
		res := b.convertedResult
		gatewayhttp.StampOpenAIRequestedReasoningEffort(res, b.c)
		upstreamEndpoint := strings.TrimSpace(res.UpstreamEndpoint)
		if upstreamEndpoint == "" {
			upstreamEndpoint = gatewayhttp.GetActualOpenAIUpstreamEndpoint(b.c)
		}
		if upstreamEndpoint == "" {
			upstreamEndpoint = gatewayhttp.GetUpstreamEndpoint(b.c, b.provider.Record.Platform)
		}
		completionInput := gatewaycapture.CaptureOpenAI(gatewayhttp.CompletionContext(b.c), &gatewaycapture.OpenAICapture{
			Result:             res,
			APIKey:             b.apiKey,
			User:               b.apiKey.User,
			Provider:           gatewaycapture.ExecutionCompletionRecord(b.provider),
			Subscription:       b.subscription,
			InboundEndpoint:    inboundEndpoint,
			UpstreamEndpoint:   upstreamEndpoint,
			UserAgent:          userAgent,
			IPAddress:          clientIP,
			ClientSessionID:    clientSessionID,
			RequestPayloadHash: requestPayloadHash,
			RequestBody:        b.body,
			APIKeyService:      b.binding().apiKeyService,
			PricingUsageFields: b.groupMapping.ToUsageFields(b.reqModel, res.UpstreamModel),
		})
		completionRuntime := b.binding().openAIRecorder
		if completionRuntime == nil {
			completionRuntime = b.binding().recorder
		}
		if completionRuntime == nil {
			return
		}
		b.binding().submitUsageRecordTask(b.c, func(ctx context.Context) {
			if err := completionRuntime.Record(ctx, completionInput, true); err != nil {
				logging.L().With(
					zap.String("component", "handler.gemini_v1beta.models"),
					zap.Int64("user_id", completionActorID),
					zap.Int64("api_key_id", completionInput.APIKey.ID),
					zap.Any("group_id", completionInput.APIKey.GroupID),
					zap.String("model", completionModel),
					zap.Int64("provider_id", completionInput.Provider.ID),
				).Error("gemini.record_usage_failed", zap.Error(err))
			}
		})
		b.reqLog.Debug("gemini.request_completed",
			zap.Int64("provider_id", b.provider.Record.ID),
			zap.Int("switch_count", state.SwitchCount),
		)
		return
	}

	upstreamEndpoint := gatewayhttp.GetUpstreamEndpoint(b.c, b.provider.Record.Platform)
	// Capture admitted funding, usage and request attribution before
	// submission, letting the recorder run after Gin and provider attempt
	// state have moved on.
	gatewayhttp.StampForwardRequestedReasoningEffort(b.result, b.c)
	completionInput := gatewaycapture.CaptureMessages(gatewayhttp.CompletionContext(b.c), &gatewaycapture.MessagesCapture{
		Result: b.result,

		APIKey:             b.apiKey,
		User:               b.apiKey.User,
		Provider:           gatewaycapture.ExecutionCompletionRecord(b.provider),
		Subscription:       b.subscription,
		InboundEndpoint:    inboundEndpoint,
		UpstreamEndpoint:   upstreamEndpoint,
		UserAgent:          userAgent,
		IPAddress:          clientIP,
		RequestPayloadHash: requestPayloadHash,
		RequestBody:        b.body,
		APIKeyService:      b.binding().apiKeyService,
		ClientSessionID:    clientSessionID,
		PricingUsageFields: b.groupMapping.ToUsageFields(b.reqModel, b.result.UpstreamModel),
	})
	completionRuntime := b.binding().recorder
	if completionRuntime == nil {
		return
	}
	b.binding().submitUsageRecordTask(b.c, func(ctx context.Context) {
		// Shared billing applies catalogue long-context tiers and the
		// group's pricing settings.
		if err := completionRuntime.Record(ctx, completionInput, false); err != nil {
			logging.L().With(
				zap.String("component", "handler.gemini_v1beta.models"),
				zap.Int64("user_id", completionActorID),
				zap.Int64("api_key_id", completionInput.APIKey.ID),
				zap.Any("group_id", completionInput.APIKey.GroupID),
				zap.String("model", completionModel),
				zap.Int64("provider_id", completionInput.Provider.ID),
			).Error("gemini.record_usage_failed", zap.Error(err))
		}
	})
	b.reqLog.Debug("gemini.request_completed",
		zap.Int64("provider_id", b.provider.Record.ID),
		zap.Int("switch_count", state.SwitchCount),
	)
}

// Begin initializes request session tracking and enables the inherited retry
// hint when the admitted group has one provider. Other groups leave the
// inherited hint unchanged before selection begins.
func (b *nativeGeminiAttemptBridge) Begin() {
	if b.binding().newSessionAttempts != nil {
		b.sessionAttempts = b.binding().newSessionAttempts()
	}
	if b.binding().singleProviderGroup != nil && b.binding().singleProviderGroup(b.Context(), b.apiKey.GroupID) {
		b.SingleProviderRetry()
	}
}

// PrepareAttempt accepts the native Gemini request already prepared by the HTTP
// entry.
func (b *nativeGeminiAttemptBridge) PrepareAttempt() bool { return true }

// Intercept reports no local probe interception for the native Gemini adapter.
func (b *nativeGeminiAttemptBridge) Intercept() bool { return false }

// Abandon releases tracked session-limit entries for an excluded provider
// before selection advances to the next candidate.
func (b *nativeGeminiAttemptBridge) Abandon(id int64) {
	if b.sessionAttempts != nil {
		b.sessionAttempts.Abandon(id)
	}
}

// Success updates applicable Anthropic OAuth soft-RPM counters and rebinds
// health-escaped sticky affinity after successful native or converted
// forwarding. Store failures are logged without undoing the served response.
func (b *nativeGeminiAttemptBridge) Success() {
	if b.provider != nil &&
		b.provider.View().IsAnthropicOAuthOrSetupToken() &&
		gatewaycapture.ExecutionRuntimeConfig(b.provider).GetBaseRPM() > 0 &&
		b.binding().incrementRPM != nil &&
		b.c != nil && b.c.Request != nil {
		if err := b.binding().incrementRPM(b.c.Request.Context(), b.provider.Record.ID); err != nil {
			b.reqLog.Warn("gemini.rpm_increment_failed", zap.Int64("provider_id", b.provider.Record.ID), zap.Error(err))
		}
	}
	if b.sessionKey != "" && b.selection != nil && b.selection.StickyRebindOnSuccess &&
		b.provider != nil && b.apiKey != nil && b.c != nil && b.c.Request != nil {
		if err := b.binding().bindSticky(b.c.Request.Context(), b.apiKey.GroupID, b.sessionKey, b.provider.Record.ID); err != nil {
			b.reqLog.Warn("gemini.bind_sticky_session_failed", zap.Int64("provider_id", b.provider.Record.ID), zap.Error(err))
		}
	}
}

// convertedPromptCacheKey derives a bounded, tenant-isolated prompt-cache key
// (<= 20 ASCII bytes) for converted OpenAI or Grok attempts from explicit
// Gemini CLI temporary-directory session hashes. Non-CLI requests return "" so
// downstream converters derive a deterministic opening-prefix cache key across turns.
func (b *nativeGeminiAttemptBridge) convertedPromptCacheKey() string {
	var apiKeyID int64
	if b.apiKey != nil {
		apiKeyID = b.apiKey.ID
	}
	if b.sessionKey != "" && gatewayhttp.GeminiCLITmpDirRegex.Match(b.body) {
		return "gem_" + upstream.IsolateSessionID(apiKeyID, b.sessionKey)
	}
	return ""
}

// Exhausted extracts typed upstream evidence when present and delegates final
// Google presentation. Missing or unrecognized causes pass nil to the bound
// exhaustion helper, allowing it to choose the shared no-provider fallback.
func (b *nativeGeminiAttemptBridge) Exhausted(failure *textflow.AttemptFailure, _ string, _ bool) {
	var original *forwardcore.UpstreamFailoverError
	if failure != nil {
		errors.As(failure.Cause, &original)
	}
	b.binding().handleGeminiFailoverExhausted(b.c, original)
}
