package httpapi

import (
	"context"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewaycaptureadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider/capture"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
)

// completion.go freezes serving-provider evidence before asynchronous usage recording.

// Complete captures billing and identity synchronously before queue submission.
func (b *textSession) Complete() {
	if b.action == "countTokens" || b.result == nil {
		return
	}
	recorder := b.bindings.Recorder
	input := b.captureCompletion(gatewaycaptureadapter.OpenAICapture{
		Result:             b.result,
		RequestPayloadHash: b.payloadHash(),
		PricingUsageFields: b.groupMapping.ToUsageFields(b.reqModel, b.result.UpstreamModel),
		NativeCompactionV2: b.source == protocol.ProtocolOpenAIResponses && b.nativeCompactionV2,
	})
	if recorder == nil || input == nil {
		return
	}
	user, model := b.subject.UserID, b.reqModel
	task := func(ctx context.Context) {
		if err := recorder.Record(ctx, input); err != nil {
			logging.L().Error("gateway.record_usage_failed", zap.Int64("user_id", user), zap.Int64("api_key_id", input.APIKey.ID), zap.Int64("provider_id", input.Provider.ID), zap.String("model", model), zap.Error(err))
		}
	}
	// Pass the live request context so completion.SubmitTask can hand off any
	// CostHoldHandle before snapshotting correlation values onto a detached context.
	b.bindings.Support.Submission.SubmitImages(b.c.Request.Context(), b.result.ImageCount, task)
}

func (b *textSession) captureCompletion(capture gatewaycaptureadapter.OpenAICapture) *completion.Input {
	gatewayexchange.StampOpenAIRequestedReasoningEffort(capture.Result, b.c)
	capture.UserAgent = b.c.GetHeader("User-Agent")
	capture.IPAddress = clientip.GetClientIP(b.c)
	capture.InboundEndpoint = gatewayhttp.GetInboundEndpoint(b.c)
	capture.UpstreamEndpoint = gatewayhttp.ResolveOpenAIUpstreamEndpoint(b.c, b.provider, capture.Result)
	capture.ClientSessionID = gatewayhttp.ExtractClientSessionID(b.c)
	capture.APIKey = b.apiKey
	capture.User = b.apiKey.User
	capture.Provider = gatewaycapture.ExecutionCompletionRecord(b.provider)
	capture.Subscription = b.subscription
	capture.RequestBody = b.body
	capture.APIKeyService = b.bindings.Support.Quota
	capture.CyberBlocked = b.cyberPolicyHandled
	return gatewaycaptureadapter.CaptureOpenAI(gatewayhttp.CompletionContext(b.c), &capture)
}
