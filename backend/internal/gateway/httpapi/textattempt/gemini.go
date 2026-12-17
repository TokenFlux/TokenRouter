package textattempt

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	textflow "github.com/TokenFlux/TokenRouter/internal/gateway/text"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolgemini "github.com/TokenFlux/TokenRouter/internal/protocol/gemini"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// gemini.go prepares native signature replay and dispatches model actions.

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

func (b *textSession) convertedPromptCacheKey() string {
	var apiKeyID int64
	if b.apiKey != nil {
		apiKeyID = b.apiKey.ID
	}
	if b.sessionHash != "" && gatewayhttp.GeminiCLITmpDirRegex.Match(b.forwardBody) {
		return "gem_" + upstream.IsolateSessionID(apiKeyID, b.sessionHash)
	}
	return ""
}

func (b *textSession) forwardGemini(requestCtx context.Context) textflow.Outcome {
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
		return b.forwardConvertedAttempt(requestCtx, attemptProvider)
	}

	// Token counting is handled by the platform executor; each native generation
	// attempt checks pricing and cost-guard admission again.
	if b.action == "generateContent" || b.action == "streamGenerateContent" {
		billingModel, resolved, err := gatewayhttp.ResolveTextModelPricing(
			requestCtx, b.bindings.Pricing, b.apiKey, b.provider,
			b.reqModel, b.forwardModel, nil, protocol.ProtocolGeminiGenerateContent,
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
		if b.bindings.CostGuard != nil && resolved != nil {
			sub, _ := gatewayhttp.SubscriptionFromContext(b.c)
			if err = gatewayhttp.CheckChatCostGuard(requestCtx, b.bindings.CostGuard, gatewayhttp.ErrorRequestID(b.c), b.apiKey, sub, resolved, billingModel, b.forwardBody); err != nil {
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

	var nativeResult *forwardcore.MessagesResult
	var err error
	sessionGroupID := derefGroupID(b.apiKey.GroupID)
	if b.provider.Record.Platform == capability.PlatformAntigravity {
		nativeResult, err = b.bindings.Forward.ForwardAntigravityGemini(
			requestCtx,
			b.c,
			b.provider,
			b.forwardModel,
			b.action,
			b.reqStream,
			attemptBody,
			forwardcore.WithGeminiSession(sessionGroupID, b.sessionHash),
		)
	} else {
		nativeResult, err = b.bindings.Forward.ForwardGeminiNative(requestCtx, b.c, b.provider, b.forwardModel, b.action, b.reqStream, attemptBody)
	}
	b.nativeResult = nativeResult

	attemptResult := messageObservedAttempt(nativeResult, err)
	// Preserve native Gemini's entry rule that errored native streams retain
	// AttemptResult observations without submitting partial billing records,
	// while converted non-Gemini attempts retain convertedResult for partial settlement.
	if err != nil {
		b.nativeResult = nil
	}
	return textflow.Outcome{Attempt: attemptResult, Err: err, HasResult: b.nativeResult != nil}
}

func (b *textSession) forwardConvertedAttempt(ctx context.Context, target *gatewaycapture.ExecutionProvider) textflow.Outcome {
	f := b.bindings.Forward
	switch b.action {
	case "countTokens":
		if f.ForwardGeminiCountTokens == nil {
			gatewayhttp.WriteGoogleError(b.c, http.StatusServiceUnavailable, "Token count service is unavailable")
			return textflow.Outcome{Stop: true, Err: errors.New("gemini countTokens executor is unavailable")}
		}
		err := f.ForwardGeminiCountTokens(ctx, b.c, target, b.forwardBody, b.reqModel, b.forwardModel)
		return textflow.Outcome{Err: err, Attempt: upstream.AttemptResult{Served: err == nil, Cancelled: errors.Is(err, context.Canceled)}}
	case "generateContent", "streamGenerateContent":
		if f.ForwardGeminiConverted == nil {
			gatewayhttp.WriteGoogleError(b.c, http.StatusServiceUnavailable, "Protocol conversion service is unavailable")
			return textflow.Outcome{Stop: true, Err: errors.New("gemini converted executor is unavailable")}
		}
		result, err := f.ForwardGeminiConverted(ctx, b.c, target, b.forwardBody, b.convertedPromptCacheKey(), b.reqModel, b.forwardModel, b.reqStream)
		return b.observeResult(result, err)
	default:
		gatewayhttp.WriteGoogleError(b.c, http.StatusNotFound, "Unsupported Gemini action: "+b.action)
		return textflow.Outcome{Stop: true, Err: errors.New("unsupported Gemini action: " + b.action)}
	}
}
