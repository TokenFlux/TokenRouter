package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/tierpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/ws"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
	claude "github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// text_pricing.go checks each text attempt's effective billing model before
// forwarding to the selected provider. A text request can carry different
// requested, group-mapped and provider model names. Price preflight checks the
// completion billing choice after resolving this attempt's protocol, so a
// configured upstream or requested source cannot borrow a price from another
// name in that chain. Image generation models use the separate media admission
// rule.
//
// Compact can replace the ordinary upstream name through provider or global
// compaction settings, while passthrough and WebSocket completion supply
// different billing inputs. The shared completion selector combines those
// inputs with group mapping fields before the price service is queried for the
// effective group. Each provider attempt repeats this decision before
// forwarding begins.

// ResolveTextModelPricing resolves the attempt's billing model and pricing
// record after protocol and model resolution, rejecting unpriced models or
// image-only routes before upstream forwarding.
func ResolveTextModelPricing(ctx context.Context, prices *admission.ModelPricing, key *apikey.APIKey, target *gatewayprovider.ExecutionProvider, requested, mapped string, compact *CompactExecutor, source protocol.ProtocolID) (string, *pricing.ResolvedPricing, error) {
	// Resolve the same candidate protocol used by execution before model policy
	// lookup, so conversion-specific mappings cannot price a different forwarding route.
	target, err := gatewayprovider.ProviderForProtocolAttempt(ctx, target)
	if err != nil {
		return "", nil, err
	}
	return priceSelectedTextModel(ctx, prices, key, target, requested, mapped, compact, source)
}

// priceSelectedTextModel uses the exact resolved candidate that will be dispatched.
// It only mutates the private attempt copy when attaching model attributes.
func priceSelectedTextModel(ctx context.Context, prices *admission.ModelPricing, key *apikey.APIKey, target *gatewayprovider.ExecutionProvider, requested, mapped string, compact *CompactExecutor, source protocol.ProtocolID) (string, *pricing.ResolvedPricing, error) {
	mapping := routing.GroupMappingResult{MappedModel: mapped}
	if plan, ok := requeststate.RoutePlanFromContext(ctx); ok {
		mapping = plan.Mapping()
		requested = plan.Models().RequestedModel
	}
	policy := gatewayprovider.ExecutionModelPolicy(target).WithContext(ctx)
	result := &completion.Result{Model: mapped}
	if target.View().IsOpenAICompatible() {
		result.BillingModel, result.UpstreamModel = policy.ForwardMappedModels(mapped, compact != nil)
	} else if target.Record.Platform == capability.PlatformGemini {
		result.UpstreamModel = policy.Mapped(mapped)
	} else {
		result.UpstreamModel = policy.UpstreamModel(ctx, mapped)
	}
	switch source {
	case protocol.ProtocolResponsesWebSocket:
		result.BillingModel = ws.EntryBillingModel(nil, mapping, requested, result.UpstreamModel)
	case protocol.ProtocolOpenAIResponses:
		profile := openAIForwardProfile(target)
		usesResponses := profile.Upstream != protocol.ProtocolOpenAIChatCompletions && profile.Upstream != protocol.ProtocolAnthropicMessages
		if compact != nil && target.View().IsOpenAICompatible() && !profile.Grok && usesResponses {
			// Resolve eligible Compact mappings before completion chooses its billing
			// source; provider compaction overrides can replace the configured global model.
			if model := compact.ResolveModel(target, mapped); model != "" {
				result.UpstreamModel = model
			}
		}
		if profile.Passthrough && usesResponses {
			// HTTP passthrough completion uses the group-routed name in Model. Clear
			// the preliminary billing override before applying that same source selector.
			result.BillingModel = ""
		}
	}
	attributes, err := gatewayprovider.ResolveModelAttributes(ctx, target, result.UpstreamModel, nil)
	if err != nil {
		return "", nil, err
	}
	target.Capabilities = &attributes
	if attributes.Attributes.OutputOnly("image") {
		if compact != nil ||
			source == protocol.ProtocolResponsesCompact ||
			source == protocol.ProtocolOpenAIChatCompletions ||
			source == protocol.ProtocolAnthropicMessages ||
			(source == protocol.ProtocolGeminiGenerateContent && target.Route.Protocol() != protocol.ProtocolGeminiGenerateContent && !gatewayprovider.IsImageAttempt(ctx, target)) {
			return "", nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "the selected model route produces only images")
		}
		return "", nil, nil
	}
	model := completion.OpenAIUsageBillingModel(result, mapping.ToUsageFields(requested, result.UpstreamModel))
	var groupID *int64
	if key != nil {
		groupID = key.GroupID
	}
	if prices == nil {
		return model, nil, nil
	}
	resolved, err := prices.ResolveAndCheck(ctx, groupID, model)
	if err != nil {
		return model, nil, err
	}
	return model, resolved, nil
}

// CheckChatCostGuard evaluates single-request cost caps and acquires a
// per-request soft hold using the already-resolved pricing record and request body.
// The effective service tier is resolved through tierpolicy.Resolve (or the
// Anthropic Fast Mode policy) rather than trusting raw request JSON fields.
func CheckChatCostGuard(ctx context.Context, guard *admission.ChatCostGuard, requestID string, key *apikey.APIKey, subscription *billing.UserSubscription, resolved *pricing.ResolvedPricing, billingModel string, body []byte) error {
	if guard == nil || resolved == nil || key == nil {
		return nil
	}
	source, _ := requeststate.ClientProtocolFromContext(ctx)
	serviceTier := resolveEstimatedServiceTier(ctx, key, nil, source, "", resolved, billingModel, body)
	return checkChatCostGuardWithTier(ctx, guard, requestID, key, subscription, resolved, billingModel, body, serviceTier)
}

func checkChatCostGuardWithTier(ctx context.Context, guard *admission.ChatCostGuard, requestID string, key *apikey.APIKey, subscription *billing.UserSubscription, resolved *pricing.ResolvedPricing, billingModel string, body []byte, serviceTier string) error {
	if guard == nil || resolved == nil || key == nil {
		return nil
	}
	return guard.CheckAndHold(ctx, admission.ChatCostGuardInput{
		RequestID:       requestID,
		Key:             key,
		Subscription:    subscription,
		ResolvedPricing: resolved,
		BillingModel:    billingModel,
		Body:            body,
		ServiceTier:     serviceTier,
		ReasoningEffort: requeststate.RoutingReasoningEffortFromContext(ctx),
	})
}

// checkPricing validates selected-model output, pricing, and chat cost guard
// admission before execution. Capability, missing-price, and cost-guard
// rejections write local protocol errors and mark the request locally limited.
func (e *UnifiedTextExecutor) checkPricing(c *gin.Context, target *gatewayprovider.ExecutionProvider, body []byte, source protocol.ProtocolID) error {
	reqCtx := c.Request.Context()
	var requested, mapped string
	// Gemini GenerateContent routes carry their client and group-mapped models
	// out of band from the URL action path rather than a top-level JSON model member.
	if source != protocol.ProtocolGeminiGenerateContent {
		requested = strings.TrimSpace(gjson.GetBytes(body, "model").String())
		mapped = requested
	}
	if requested == "" {
		requested = requeststate.ClientModelFromContext(reqCtx)
		mapped = requeststate.MappedModelFromContext(reqCtx)
		if mapped == "" {
			mapped = requested
		}
	}
	key, _ := EffectiveAPIKey(c)
	var compact *CompactExecutor
	if source == protocol.ProtocolOpenAIResponses && IsOpenAIResponsesCompactPath(c) {
		compact = &CompactExecutor{}
		if e.OpenAI != nil && e.OpenAI.Text != nil && e.OpenAI.Text.Compact != nil {
			compact = e.OpenAI.Text.Compact
		}
	}
	billingModel, resolved, err := priceSelectedTextModel(reqCtx, e.Pricing, key, target, requested, mapped, compact, source)
	if reason := apperror.Reason(err); reason == "MODEL_CAPABILITY_UNKNOWN" || reason == "MODEL_CAPABILITY_UNSUPPORTED" || reason == "MODEL_ATTRIBUTES_UNAVAILABLE" {
		writeLocalTextError(c, source, apperror.FromError(err), reason)
		return err
	}
	if errors.Is(err, admission.ErrModelPricingRejected) {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
		switch source {
		case protocol.ProtocolGeminiGenerateContent:
			WriteGoogleError(c, http.StatusBadRequest, admission.ModelPricingUnavailableMessage)
		case protocol.ProtocolAnthropicMessages:
			DefaultOpenAIErrorOutput().WriteAnthropicStreamingError(c, http.StatusBadRequest, "invalid_request_error", admission.ModelPricingUnavailableMessage, c.Writer.Written())
		default:
			DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, http.StatusBadRequest, "invalid_request_error", "model_pricing_unavailable", admission.ModelPricingUnavailableMessage, c.Writer.Written(), false)
		}
		return err
	}
	if err != nil {
		return err
	}
	if e.CostGuard != nil && resolved != nil {
		sub, _ := SubscriptionFromContext(c)
		serviceTier := resolveEstimatedServiceTier(reqCtx, key, target, source, c.GetHeader("anthropic-beta"), resolved, billingModel, body)
		if err = checkChatCostGuardWithTier(reqCtx, e.CostGuard, ErrorRequestID(c), key, sub, resolved, billingModel, body, serviceTier); err != nil {
			if admission.IsChatCostRejected(err) {
				WriteChatCostRejectedError(c, source, err)
			}
			return err
		}
	}
	return nil
}

// WriteChatCostRejectedError renders a ChatCostGuard rejection in the inbound
// client protocol and marks the request locally limited so failover terminates.
func WriteChatCostRejectedError(c *gin.Context, source protocol.ProtocolID, err error) {
	if IsResponseCommitted(c) {
		return
	}
	status, code, msg, _ := BillingErrorDetails(err)
	if status < http.StatusInternalServerError {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
	}
	rejection, detailed := errors.AsType[*admission.ChatCostRejection](err)
	if source == protocol.ProtocolGeminiGenerateContent {
		if !detailed {
			WriteGoogleError(c, status, msg)
			return
		}
		// Google reserves error.code for the HTTP number. Keep the canonical
		// ErrorInfo reason and the exact gateway code in its string metadata.
		body, _ := json.Marshal(gin.H{"error": gin.H{
			"code": status, "message": msg, "status": httpx.HTTPStatusToGoogleStatus(status),
			"details": []gin.H{{
				"@type":  "type.googleapis.com/google.rpc.ErrorInfo",
				"reason": strings.ToUpper(code), "domain": "tokenrouter",
				"metadata": gin.H{"code": code},
			}},
		}})
		writeGoogleErrorBody(c, status, body)
		return
	}
	errType := chatCostErrorType(status)
	if source == protocol.ProtocolAnthropicMessages {
		var reason string
		if detailed {
			reason = rejection.Code
		}
		DefaultOpenAIErrorOutput().writeAnthropicStreamingErrorWithCode(c, status, errType, reason, msg, c.Writer.Written())
	} else {
		DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, status, errType, code, msg, c.Writer.Written(), false)
	}
	MarkResponseCommitted(c)
}

// chatCostErrorType classifies preflight failures for HTTP and WS clients.
func chatCostErrorType(status int) string {
	switch status {
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusForbidden:
		return "billing_error"
	case http.StatusServiceUnavailable:
		return "api_error"
	default:
		return "invalid_request_error"
	}
}

// resolveEstimatedServiceTier resolves the effective billing service tier for
// ChatCostGuard through the shared group and API Key policies so pre-flight
// cost estimates reflect forced, filtered, blocked, or downgraded tiers instead
// of raw JSON hints.
func resolveEstimatedServiceTier(
	ctx context.Context,
	key *apikey.APIKey,
	target *gatewayprovider.ExecutionProvider,
	source protocol.ProtocolID,
	betaHeader string,
	resolved *pricing.ResolvedPricing,
	billingModel string,
	body []byte,
) string {
	group, _ := requeststate.GroupFromContext(ctx)
	if !routing.IsGroupContextValid(group) && key != nil && key.Group != nil {
		group = key.Group
	}
	keyPolicy := func() string {
		if ctx != nil {
			if access, ok := apikey.AccessSnapshotFromContext(ctx); ok {
				if raw := strings.TrimSpace(access.FastModePolicy()); raw != "" {
					if normalized, valid := apikey.NormalizeAPIKeyFastModePolicy(raw); valid {
						return normalized
					}
				}
			}
		}
		if key != nil {
			if normalized, valid := apikey.NormalizeAPIKeyFastModePolicy(strings.TrimSpace(key.FastModePolicy)); valid {
				return normalized
			}
		}
		return apikey.APIKeyFastModePolicyFollowRequest
	}
	tierResult := gjson.GetBytes(body, "service_tier")
	isAnthropicRoute := (target != nil && (target.View().IsAnthropic() || target.Route.Protocol() == protocol.ProtocolAnthropicMessages)) ||
		(target == nil && (source == protocol.ProtocolAnthropicMessages || (!tierResult.Exists() && strings.TrimSpace(gjson.GetBytes(body, "speed").String()) != "")))
	if isAnthropicRoute {
		settings := gatewayprovider.GroupAnthropicSettings(ctx)
		if routing.IsGroupContextValid(group) {
			settings = group.EffectiveAnthropicPolicySettings()
		}
		if settings.FastPolicy == routing.GroupAnthropicFastPolicyBlock ||
			settings.FastPolicy == routing.GroupAnthropicFastPolicyFilter ||
			keyPolicy() == apikey.APIKeyFastModePolicyForceOff {
			return ""
		}
		if resolved == nil || !resolved.SupportsServiceTier {
			return ""
		}
		if claude.HasFastSpeed(body) || claude.ContainsBetaToken(betaHeader, anthropic.BetaFastMode) {
			return "fast"
		}
		canForceAnthropic := target == nil || (target.View().IsAnthropic() && target.Record.Type == capability.ProviderTypeAPIKey)
		if canForceAnthropic && (settings.FastPolicy == routing.GroupAnthropicFastPolicyForceFast || keyPolicy() == apikey.APIKeyFastModePolicyForceOn) {
			return "fast"
		}
		return ""
	}
	isOpenAI := (target != nil && target.View().IsOpenAI()) ||
		(target == nil && (source == "" ||
			source == protocol.ProtocolOpenAIResponses ||
			source == protocol.ProtocolOpenAIChatCompletions ||
			source == protocol.ProtocolResponsesCompact ||
			source == protocol.ProtocolResponsesWebSocket))
	groupSettings := routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyFollowRequest}
	if isOpenAI && routing.IsGroupContextValid(group) {
		groupSettings = group.EffectiveOpenAIFastSettings()
	}
	var serviceTiers *[]string
	if target != nil && target.Capabilities != nil {
		serviceTiers = target.Capabilities.Attributes.ServiceTiers
	}
	decision := tierpolicy.Resolve(tierpolicy.DecisionInput{
		ServiceTiers: serviceTiers,
		Model:        billingModel,
		Group:        groupSettings,
		OpenAI:       isOpenAI,
		KeyPolicy:    keyPolicy,
		CanForceTier: func(tier string) bool {
			if !isOpenAI || resolved == nil {
				return false
			}
			switch tier {
			case openai.ServiceTierPriority:
				return resolved.SupportsServiceTier
			case openai.ServiceTierUltrafast:
				return resolved.SupportsUltrafast()
			default:
				return false
			}
		},
	}, tierResult.String(), tierResult.Exists())
	if decision.Blocked != nil || decision.DeleteField {
		return ""
	}
	return decision.Tier
}

// writeLocalTextError reports pre-dispatch validation once in the client protocol.
// Request handlers can receive the same error after forwarding returns. The
// handled marker prevents a second terminal response, including after keepalives.
func writeLocalTextError(c *gin.Context, source protocol.ProtocolID, failure *apperror.ApplicationError, code string) {
	if IsResponseCommitted(c) {
		return
	}
	MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
	if source == protocol.ProtocolGeminiGenerateContent {
		WriteGoogleError(c, int(failure.Code), failure.Message)
		return
	}
	if source == protocol.ProtocolAnthropicMessages {
		DefaultOpenAIErrorOutput().WriteAnthropicStreamingError(c, int(failure.Code), "invalid_request_error", failure.Message, c.Writer.Written())
	} else {
		DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, int(failure.Code), "invalid_request_error", code, failure.Message, c.Writer.Written(), false)
	}
	MarkResponseCommitted(c)
}
