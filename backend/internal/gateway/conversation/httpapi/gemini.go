package httpapi

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolgemini "github.com/TokenFlux/TokenRouter/internal/protocol/gemini"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// gemini.go prepares native signature replay and dispatches model actions.

// isCountTokens reports whether this session handles the slot-free Gemini
// :countTokens action.
func (b *textSession) isCountTokens() bool {
	return b.source == protocol.ProtocolGeminiGenerateContent && b.action == "countTokens"
}

// observeGeminiTarget latches bare-signature invalidation across retries.
func (b *textSession) observeGeminiTarget() {
	var bareSigBody []byte
	if protocolgemini.HasBareThoughtSignature(b.forwardBody, ir.CarrierPrefix) {
		bareSigBody = b.forwardBody
	}
	change := b.signatureState.Select(b.provider.Record.ID, b.sessionHash != "", bareSigBody)
	// Latch bare-signature cleanup across retries once signatureState invalidates
	// bare native signatures so b.forwardBody and trc1 envelopes stay immutable.
	if change.Clean && len(bareSigBody) > 0 {
		b.cleanNativeSignatures = true
		if change.Missing {
			b.reqLog.Info("gemini.sticky_session_binding_missing", zap.Bool("clean_thought_signature", true))
		} else {
			b.reqLog.Info("gemini.sticky_session_provider_switched", zap.Int64("from_provider_id", change.PreviousProviderID), zap.Int64("to_provider_id", b.provider.Record.ID), zap.Bool("clean_thought_signature", true))
		}
	}
}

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

func (b *textSession) prepareNativeAttemptBody(
	ctx context.Context,
	target *gatewaycapture.ExecutionProvider,
) ([]byte, error) {
	attemptBody := b.forwardBody
	upstreamModel := b.forwardModel
	if target != nil {
		policy := gatewaycapture.ExecutionModelPolicy(target).WithContext(ctx)
		if target.Record.Platform == capability.PlatformGemini {
			upstreamModel = policy.Mapped(b.forwardModel)
		} else {
			upstreamModel = policy.UpstreamModel(ctx, b.forwardModel)
		}
	}
	antigravityModel := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(upstreamModel)), "models/")
	isAntigravity := target != nil && target.Record.Platform == capability.PlatformAntigravity
	isAntigravityClaude := isAntigravity && strings.HasPrefix(antigravityModel, "claude-")
	isAntigravityGemini := isAntigravity && strings.HasPrefix(antigravityModel, "gemini-")

	if b.cleanNativeSignatures && b.action != "countTokens" {
		placeholder := protocol.DummyThoughtSignature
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
			b.bindings.Forward.GeminiAttributes,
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
		rewritten, _, err := modelinput.PrepareNativeReplayWithResolution(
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
			protocol.DummyThoughtSignature,
			attemptBody,
		)
	}
	return attemptBody, nil
}

func (b *textSession) convertedPromptCacheKey() string {
	var apiKeyID int64
	if b.apiKey != nil {
		apiKeyID = b.apiKey.ID
	}
	if b.sessionHash != "" && GeminiCLITmpDirRegex.Match(b.forwardBody) {
		return "gem_" + upstream.IsolateSessionID(apiKeyID, b.sessionHash)
	}
	return ""
}

func (b *textSession) forwardGemini(requestCtx context.Context) conversation.Outcome {
	attemptProvider, nativeRoute, routeErr := resolveGeminiAttemptTarget(requestCtx, b.provider, b.action)
	if routeErr != nil {
		b.reqLog.Error("gemini.route_resolution_failed", zap.Error(routeErr))
		gatewayhttp.WriteGoogleError(b.c, http.StatusInternalServerError, "Failed to prepare provider route")
		return conversation.Outcome{Err: routeErr, Stop: true}
	}
	if b.acquireImage != nil && attemptProvider.Route.Operation().IsImage() && !b.acquireImage() {
		return conversation.Outcome{Stop: true, Err: errors.New("image generation concurrency limit exceeded")}
	}
	if b.action == "countTokens" {
		var err error
		if nativeRoute {
			_, err = b.sendNativeGemini(requestCtx, attemptProvider)
		} else {
			if b.bindings.Forward.ForwardGeminiCountTokens == nil {
				gatewayhttp.WriteGoogleError(b.c, http.StatusServiceUnavailable, "Token count service is unavailable")
				return conversation.Outcome{Stop: true, Err: errors.New("gemini countTokens executor is unavailable")}
			}
			err = b.bindings.Forward.ForwardGeminiCountTokens(requestCtx, b.c, attemptProvider, b.forwardBody, b.reqModel, b.forwardModel)
		}
		return conversation.Outcome{Err: err, Attempt: gatewayexecution.TextAttempt{Served: err == nil, Cancelled: errors.Is(err, context.Canceled)}}
	}
	if b.action != "generateContent" && b.action != "streamGenerateContent" {
		// Native platforms own their action vocabulary. Converted actions must
		// have a known IR operation before dispatch.
		if nativeRoute {
			_, err := b.sendNativeGemini(requestCtx, attemptProvider)
			return conversation.Outcome{Err: err}
		}
		gatewayhttp.WriteGoogleError(b.c, http.StatusNotFound, "Unsupported Gemini action: "+b.action)
		return conversation.Outcome{Stop: true, Err: errors.New("unsupported Gemini action: " + b.action)}
	}
	in := gatewayexchange.TextExchange{Source: b.source, Body: b.forwardBody, ClientModel: b.reqModel, MappedModel: b.forwardModel, CacheKey: b.convertedPromptCacheKey(), Stream: b.reqStream}
	if nativeRoute {
		in.NativeGemini = b.sendNativeGemini
	}
	result, err := b.bindings.Forward.Exchange(requestCtx, b.c, attemptProvider, in)
	if nativeRoute && err != nil {
		// Native streaming interruptions expose usage for diagnostics only.
		// Retain disconnect detection while leaving b.result nil so failed
		// native Gemini attempts are not billed.
		b.nativeClientDisconnect = result != nil && result.ClientDisconnect
		return conversation.Outcome{Attempt: result.Snapshot(err), Err: err}
	}
	return b.observeResult(result, err)
}

// sendNativeGemini replays signatures only after the route passes pricing.
func (b *textSession) sendNativeGemini(ctx context.Context, target *gatewaycapture.ExecutionProvider) (*gatewayexecution.NativeResult, error) {
	body, err := b.prepareNativeAttemptBody(ctx, target)
	if err != nil {
		gatewayhttp.MarkOpsClientBusinessLimited(b.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		gatewayhttp.WriteGoogleError(b.c, http.StatusBadRequest, "Failed to parse request body")
		return nil, &gatewayexchange.TextPreparationError{Cause: err}
	}
	if target.Record.Platform == capability.PlatformAntigravity {
		return b.bindings.Forward.ForwardAntigravityGemini(ctx, b.c, target, b.forwardModel, b.action, b.reqStream, body, conversation.WithGeminiSession(derefGroupID(b.apiKey.GroupID), b.sessionHash))
	}
	return b.bindings.Forward.ForwardGeminiNative(ctx, b.c, target, b.forwardModel, b.action, b.reqStream, body)
}

// derefGroupID returns the pointed-to group identifier or zero for absence.
// Callers use zero as the missing-group value in session operations; positive
// group validation remains with request admission.
func derefGroupID(value *int64) int64 {
	if value == nil {
		return 0
	}
	return *value
}
