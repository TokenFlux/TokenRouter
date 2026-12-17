package textattempt

import (
	"context"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
)

// completion.go freezes serving-provider evidence before asynchronous usage recording.

// Complete captures billing and identity synchronously before queue submission.
func (b *textSession) Complete() {
	if b.action == "countTokens" || b.result == nil && b.nativeResult == nil {
		return
	}
	if b.useDigestFallback && b.geminiDigestChain != "" && b.geminiPrefixHash != "" && b.bindings.Forward.SaveGeminiSession != nil {
		if err := b.bindings.Forward.SaveGeminiSession(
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

	var input *completion.Input
	recorder := b.bindings.Recorder
	compatible := b.result != nil
	if compatible {
		hash := ""
		if b.source != protocol.ProtocolOpenAIChatCompletions {
			hash = b.payloadHash()
		}
		input = b.captureCompletion(gatewaycapture.OpenAICapture{Result: b.result, RequestPayloadHash: hash, PricingUsageFields: b.groupMapping.ToUsageFields(b.reqModel, b.result.UpstreamModel), NativeCompactionV2: b.source == protocol.ProtocolOpenAIResponses && b.nativeCompactionV2})
	} else {
		recorder = b.bindings.NativeRecorder
		gatewayhttp.StampForwardRequestedReasoningEffort(b.nativeResult, b.c)
		input = gatewaycapture.CaptureMessages(gatewayhttp.CompletionContext(b.c), &gatewaycapture.MessagesCapture{
			Result: b.nativeResult, APIKey: b.apiKey, User: b.apiKey.User, Provider: gatewaycapture.ExecutionCompletionRecord(b.provider),
			Subscription: b.subscription, InboundEndpoint: gatewayhttp.GetInboundEndpoint(b.c), UpstreamEndpoint: gatewayhttp.GetUpstreamEndpoint(b.c, b.provider.Record.Platform),
			UserAgent: b.c.GetHeader("User-Agent"), IPAddress: clientip.GetClientIP(b.c), RequestPayloadHash: b.payloadHash(), RequestBody: b.body,
			APIKeyService: b.support().Quota, ClientSessionID: gatewayhttp.ExtractClientSessionID(b.c),
			PricingUsageFields: b.groupMapping.ToUsageFields(b.reqModel, b.nativeResult.UpstreamModel),
		})
	}
	if recorder == nil || input == nil {
		return
	}
	user, model := b.subject.UserID, b.reqModel
	task := func(ctx context.Context) {
		if err := recorder.Record(ctx, input, compatible); err != nil {
			logging.L().Error("gateway.record_usage_failed", zap.Int64("user_id", user), zap.Int64("api_key_id", input.APIKey.ID), zap.Int64("provider_id", input.Provider.ID), zap.String("model", model), zap.Error(err))
		}
	}
	ctx := gatewayhttp.CompletionContext(b.c)
	if compatible {
		b.support().Submission.SubmitImages(ctx, b.result.ImageCount, task)
	} else {
		b.support().Submission.Submit(b.c, task)
	}
}

func (b *textSession) captureCompletion(capture gatewaycapture.OpenAICapture) *completion.Input {
	gatewayhttp.StampOpenAIRequestedReasoningEffort(capture.Result, b.c)
	capture.UserAgent = b.c.GetHeader("User-Agent")
	capture.IPAddress = clientip.GetClientIP(b.c)
	capture.InboundEndpoint = gatewayhttp.GetInboundEndpoint(b.c)
	capture.UpstreamEndpoint = attemptsupport.ResolveOpenAIUpstreamEndpoint(b.c, b.provider, capture.Result)
	capture.ClientSessionID = gatewayhttp.ExtractClientSessionID(b.c)
	capture.APIKey = b.apiKey
	capture.User = b.apiKey.User
	capture.Provider = gatewaycapture.ExecutionCompletionRecord(b.provider)
	capture.Subscription = b.subscription
	capture.RequestBody = b.body
	capture.APIKeyService = b.support().Quota
	capture.CyberBlocked = b.cyberPolicyHandled
	return gatewaycapture.CaptureOpenAI(gatewayhttp.CompletionContext(b.c), &capture)
}
