package httpapi

import (
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/moderationflow"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/capture"
	gatewaysession "github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
)

// attempt_moderation.go captures immutable warning and billing evidence on the request goroutine.

// RecordOpenAICyberWarning delegates upstream evidence with the current prompt
// excerpt and request snapshot. The operation decides completion eligibility.
func (h *AttemptResources) RecordOpenAICyberWarning(c *gin.Context, reqLog *zap.Logger, apiKey *apikey.APIKey, provider *gatewayprovider.ExecutionProvider, model string, statusCode int, responseBody []byte, warningText string) {
	h.RecordOpenAICyberWarningWithSnapshot(c, reqLog, apiKey, provider, model, statusCode, responseBody, warningText, CurrentOpenAICyberWarningPromptExcerpt(c), CurrentOpenAICyberWarningSnapshot(c))
}

// RecordOpenAICyberWarningWithSnapshot delegates evidence using the supplied
// moderation snapshot. Absent resources return false. The key is copied and
// provider identity projected before the shared recorder receives status, body,
// warning text, and excerpt.
func (h *AttemptResources) RecordOpenAICyberWarningWithSnapshot(c *gin.Context, reqLog *zap.Logger, apiKey *apikey.APIKey, provider *gatewayprovider.ExecutionProvider, model string, statusCode int, responseBody []byte, warningText string, promptExcerpt string, snapshot moderation.ContentModerationInput) bool {
	if h == nil {
		return false
	}
	return RecordOpenAICyberWarningWithSnapshot(GatewayModerationEndpoints{}, h.Moderation, c, reqLog, apikey.CopyAPIKey(apiKey), moderationProviderView(provider), model, statusCode, responseBody, warningText, promptExcerpt, snapshot)
}

// RecordOpenAIForwardErrorCyberWarning finds warning evidence carried by the
// forwarding error chain. It returns false when no warning exists, otherwise
// attempts recording and returns true regardless of that recording outcome. A
// positive warning status overrides the caller's supplied status.
func (h *AttemptResources) RecordOpenAIForwardErrorCyberWarning(c *gin.Context, reqLog *zap.Logger, apiKey *apikey.APIKey, provider *gatewayprovider.ExecutionProvider, model string, statusCode int, err error) bool {
	warning, ok := gatewayexecution.WarningFromError(err)
	if !ok || warning == nil {
		return false
	}
	if warning.StatusCode > 0 {
		statusCode = warning.StatusCode
	}
	// Evidence presence is the return criterion here. Recording delegates
	// its own handling rules, so callers must not interpret true as durable
	// warning persistence.
	h.RecordOpenAICyberWarning(c, reqLog, apiKey, provider, model, statusCode, warning.ResponseBody, warning.Message)
	return true
}

// moderationProviderView supplies the selected provider's identity fields for
// moderation operations. Nil provider returns nil. The result contains ID,
// name, and platform values used to associate upstream evidence with its
// current attempt.
func moderationProviderView(a *gatewayprovider.ExecutionProvider) *moderationflow.Provider {
	if a == nil {
		return nil
	}
	return &moderationflow.Provider{ID: a.Record.ID, Name: a.Record.Name, Platform: a.Record.Platform}
}

// RecordCyberPolicyIfMarked captures the current HTTP Cyber mark for policy
// recording. Nil support, unconfigured Cyber handling, or absent marks return
// false. The original request supplies both explicit and transcript keys.
//
// User, provider, subscription, endpoint, usage, and request observations are
// captured before CyberHandler receives the call. The first optional compaction
// flag overrides the request-context value. Callers supply request-local
// metadata, and the returned bool reflects that handler's policy processing
// rather than successful generation completion.
func (h *AttemptResources) RecordCyberPolicyIfMarked(c *gin.Context, apiKey *apikey.APIKey, provider *gatewayprovider.ExecutionProvider, subscription *billing.UserSubscription, model string, forwardErrored bool, body []byte, pricingFields routing.PricingUsageFields, requestPayloadHash string, nativeCompaction ...bool) bool {
	if h == nil || h.Cyber == nil || c == nil {
		return false
	}
	mark := GetOpsCyberPolicy(c)
	if mark == nil {
		return false
	}
	call := CyberPolicyCall{
		Key:            apikey.CopyAPIKey(apiKey),
		Provider:       moderationProviderView(provider),
		Model:          model,
		ForwardErrored: forwardErrored,
	}
	if apiKey != nil {
		explicit := CyberSessionExplicitBlockKey(apiKey.ID, c, body)
		transcript := gatewaysession.CyberSessionTranscriptBlockKeys(apiKey.ID, body)
		scope := ""
		if len(transcript) > 0 {
			scope = gatewaysession.CyberSessionScopeKey(apiKey.ID, strings.TrimSpace(clientip.GetClientIP(c)), c.GetHeader("User-Agent"))
		}
		call.Plan = moderationflow.BuildBlockPlan(explicit, transcript, scope)
	}
	// Capture request and usage values before handing the mark to
	// CyberHandler, so queued policy recording uses these snapshots after
	// the HTTP attempt finishes.
	compaction := IsOpenAINativeCompactionV2(c)
	if len(nativeCompaction) > 0 {
		compaction = nativeCompaction[0]
	}
	platform := capability.PlatformOpenAI
	if provider != nil && strings.TrimSpace(provider.Record.Platform) != "" {
		platform = provider.Record.Platform
	}
	call.Usage = capture.CaptureCyber(c.Request.Context(), capture.CyberCapture{
		APIKey:             apiKey,
		Provider:           gatewayprovider.ExecutionCompletionRecord(provider),
		Subscription:       subscription,
		RequestID:          telemetry.RequestIDValue(c.Request.Context()),
		Model:              model,
		Stream:             GetOpsStream(c),
		InputTokens:        mark.UpstreamInTok,
		OutputTokens:       mark.UpstreamOutTok,
		InboundEndpoint:    GetInboundEndpoint(c),
		UpstreamEndpoint:   GetUpstreamEndpoint(c, platform),
		UserAgent:          c.GetHeader("User-Agent"),
		IPAddress:          clientip.GetClientIP(c),
		ClientSessionID:    ExtractClientSessionID(c),
		RequestPayloadHash: requestPayloadHash,
		APIKeyService:      h.Quota,

		NativeCompactionV2: compaction,
		PricingUsageFields: pricingFields,
	})
	return h.Cyber.RecordPolicy(c, call)
}
