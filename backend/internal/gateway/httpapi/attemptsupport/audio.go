package attemptsupport

import (
	"context"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/capture"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
)

// audio.go freezes audio usage under a mode-specific financial identity.
// Ordinary voice calls and realtime turns reach this boundary only after
// their own independent completion checks.

// RecordAudioUsage captures measured TTS, STT or Realtime usage for
// mandatory completion submission. Missing outer dependencies or AudioUsage
// returns immediately; callers provide a hydrated Key.User when recording
// proceeds. Existing prefixed request IDs are retained, and missing IDs are
// generated through the mode-specific helper.
//
// The payload fingerprint uses body bytes, then endpoint text when no body
// hash exists. Endpoint and provider identities, client metadata, funding and
// pricing fields are captured before the queued callback runs. Recording
// errors are logged after execution; this operation performs no additional
// upstream request and leaves completion persistence to the shared recorder.
func (h *Operation) RecordAudioUsage(
	c *gin.Context,
	apiKey *apikey.APIKey,
	provider *gatewaycapture.ExecutionProvider,
	subscription *billing.UserSubscription,
	endpoint string,
	body []byte,
	result *gatewayexecution.Observation,
) {
	if h == nil || c == nil || apiKey == nil || provider == nil || result == nil {
		return
	}
	if result.AudioUsage == nil {
		return
	}
	// Keep an existing prefixed financial key when completion receives it; blank
	// identities need one generated seed so later recording can retain that same key.
	snapshot := *result
	result = &snapshot
	if mode := strings.TrimSpace(result.AudioUsage.Mode); mode == "realtime" {
		result.RequestID = capture.StableRealtimeBillingRequestID(result.RequestID)
	} else {
		result.RequestID = capture.StableAudioBillingRequestID(result.RequestID)
	}
	userAgent := c.GetHeader("User-Agent")
	clientIP := clientip.GetClientIP(c)
	sessionID := gatewayhttp.ExtractClientSessionID(c)
	requestPayloadHash := billing.HashUsageRequestPayload(body)
	// Body-free resource/session calls still need fingerprint input for completion;
	// the endpoint identifies that operation when no request body supplies a hash.
	if requestPayloadHash == "" {
		requestPayloadHash = billing.HashUsageRequestPayload([]byte(endpoint))
	}
	inboundEndpoint := gatewayhttp.GetInboundEndpoint(c)
	upstreamEndpoint := gatewayhttp.GetUpstreamEndpoint(c, provider.Record.Platform)

	model := strings.TrimSpace(result.Model)
	if model == "" {
		model = endpoint
	}

	pricingFields := gatewayhttp.ClientRequestedUsageFields(c, routing.GroupMappingResult{}, model, result.UpstreamModel)
	// Capture request metadata before submission; the callback reads completionInput
	// and its captured logger after Gin request state may have been released.
	completionInput := capture.CaptureOpenAI(c.Request.Context(), &capture.OpenAICapture{
		Result:             result,
		APIKey:             apiKey,
		User:               apiKey.User,
		Provider:           gatewaycapture.ExecutionCompletionRecord(provider),
		Subscription:       subscription,
		InboundEndpoint:    inboundEndpoint,
		UpstreamEndpoint:   upstreamEndpoint,
		UserAgent:          userAgent,
		IPAddress:          clientIP,
		RequestPayloadHash: requestPayloadHash,
		APIKeyService:      h.Quota,

		ClientSessionID:    sessionID,
		PricingUsageFields: pricingFields,
	})
	completionRecorder := h.Common.Recorder
	completionLog := logging.L().With(
		zap.String("component", "handler.openai_gateway.grok_voice"),
		zap.Int64("user_id", apiKey.User.ID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
		zap.String("endpoint", endpoint),
		zap.Int64("provider_id", provider.Record.ID),
	)
	h.Common.Support.Submission.SubmitMandatory(c, func(ctx context.Context) {
		if err := completionRecorder.Record(ctx, completionInput); err != nil {
			completionLog.Error("grok_voice.record_usage_failed", zap.Error(err))
		}
	})
}
