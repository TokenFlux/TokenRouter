package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/modeltrace"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	gatewaysession "github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// text_bindings.go binds text HTTP admission to routing, moderation,
// funding and session services.
// Text entries prepare HTTP state through app-bound resources and policy
// callbacks before the provider loop runs. API-key copies carry the currently
// admitted group into route, moderation, funding and session checks, while
// optional error and isolation bindings determine their documented default
// behavior.

// TextBindings carries app-owned text-entry resources and synchronous
// policy callbacks. Text handlers borrow these services during
// admission; callers keep their bindings available while live requests wait
// and execute.
type TextBindings struct {
	// ClientVersions supplies minimum/maximum bounds for recognized Claude Code
	// clients. PrepareMessages skips that range check when this callback is nil.
	// Messages client version resolver
	ClientVersions func(context.Context) (string, string)
	// protocol destination-group fallback resolver
	ClientGroupFallback gatewayhttp.ClientGroupFallbackResolver
	// bound entry dependency presence
	Dependencies gatewayhttp.OpenAIDependencies
	// Resources supplies configured user admission during text entry. Image
	// admission uses its optional limiter/settings and can bypass with nil cleanup.
	Resources *gatewayhttp.OpenAIHTTPResources // shared HTTP admission resources
	// ResponseOwner supplies continuation ownership lookup. ValidateOwner
	// rejects unavailable evidence when this factory is nil or returns nil.
	ResponseOwner func() gatewaysession.HTTPResponseOwnerReader
	Moderation    gatewayhttp.ModerationPort // shared gateway content moderation
	// admitted group route planner
	PlanRoute func(context.Context, *apikey.APIKey, string) routing.RoutePlan
	// group-mapped request body replacer
	ReplaceModel requeststate.ModelBodyReplacer
	// Errors is bound by BindErrors when present. A nil value leaves final
	// output using ordinary protocol error presentation rather than administrator rules.
	// optional error presentation service
	Errors *errorpolicy.ErrorPassthroughService
	// Funding supplies the post-slot eligibility call. The HTTP binding passes
	// afterWait false, so the common checker includes its normal RPM admission.
	Funding interface {
		// CheckKey validates admitted key funding with its subscription and platform.
		// afterWait selects a funding-only recheck in the common admission service;
		// text admission invokes the normal path with false after user-slot waiting.
		CheckKey(context.Context, *apikey.APIKey, *billing.UserSubscription, string, bool) error
	}
	Cyber *gatewayhttp.CyberHandler // shared session cyber-risk handler
	// IsolateSession performs explicit identity admission when present. Isolate
	// returns nil when absent, so that binding can permit execution without this check.
	// optional explicit-session admission callback
	IsolateSession func(context.Context, *apikey.APIKey, int64, string, string) error
}

// ResolveOpenAIMessagesProviderLayerModel trims the admitted group-mapped
// model for later provider rules.
func ResolveOpenAIMessagesProviderLayerModel(groupMappedModel string) string {
	return strings.TrimSpace(groupMappedModel)
}

// ResolveOpenAIMessagesProviderLayerModelForRequest trims the group-mapped
// model and registers it in response model tracing. This stage does not apply
// another provider mapping; later provider execution consumes the returned
// model with its own policy.
func ResolveOpenAIMessagesProviderLayerModelForRequest(ctx context.Context, groupMappedModel string) string {
	model := ResolveOpenAIMessagesProviderLayerModel(groupMappedModel)
	modeltrace.RegisterStage(ctx, model)
	return model
}

// textAccess selects the request-effective key, or copies the authenticated key
// when its slot is absent or differently typed. The boolean retains the
// source pointer assertion, so typed nil can return nil with true; entries
// rely on authentication publishing a nonnil admitted key.
func textAccess(c *gin.Context) (*apikey.APIKey, bool) {
	if key, ok := gatewayhttp.EffectiveAPIKey(c); ok {
		return key, true
	}
	key, ok := keyhttp.GetAPIKeyFromContext(c)
	return apikey.CopyAPIKey(key), ok
}

// Plan calls the configured route planner with a copied admitted key and
// client model.
func (p *TextHandler) Plan(ctx context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
	old := apikey.CopyAPIKey(key)
	return p.bindings.PlanRoute(ctx, old, model)
}

// ImageSlot delegates image admission with the current started state and
// returns release/admission. Missing optional limiter settings can bypass
// admission with nil cleanup; callers invoke any returned release when
// execution finishes.
func (p *TextHandler) ImageSlot(c *gin.Context, started, canWait bool) (func(), bool) {
	if canWait {
		return p.bindings.Resources.AcquireImage(c, started)
	}
	release, ok := p.bindings.Resources.AcquireImageSlot(c.Request.Context(), false)
	if !ok {
		gatewayhttp.DefaultOpenAIErrorOutput().StreamError(c, http.StatusTooManyRequests, "rate_limit_error", gatewayhttp.ImageConcurrencyLimitMessage, started)
	}
	return release, ok
}

// RejectCyber delegates session-risk rejection using a copied key and
// client-protocol error format. Responses is the default format; Messages and
// Chat select their respective forms, and true tells the HTTP entry to
// terminate processing.
func (p *TextHandler) RejectCyber(c *gin.Context, key *apikey.APIKey, body []byte, model string, proto protocol.ProtocolID) bool {
	format := gatewayhttp.CyberBlockResponses
	if proto == protocol.ProtocolAnthropicMessages {
		format = gatewayhttp.CyberBlockAnthropic
	}
	if proto == protocol.ProtocolOpenAIChatCompletions {
		format = gatewayhttp.CyberBlockChat
	}
	return p.bindings.Cyber.RejectSession(c, apikey.CopyAPIKey(key), body, model, format)
}

// Isolate delegates explicit-session admission with a copied effective key
// when its callback is configured. A nil callback returns nil, while conflicts
// and service errors propagate for the entry's protocol-specific rejection
// handling.
func (p *TextHandler) Isolate(ctx context.Context, key *apikey.APIKey, user int64, source, hash string) error {
	if p.bindings.IsolateSession == nil {
		return nil
	}
	return p.bindings.IsolateSession(ctx, apikey.CopyAPIKey(key), user, source, hash)
}

// allowsMessages admits nil keys/groups or a group allowing the Messages
// protocol. The copied group supplies the current protocol collection, and the
// entry handles false before dependency checks or body reading.
func allowsMessages(key *apikey.APIKey) bool {
	projected := apikey.CopyAPIKey(key)
	return projected == nil || projected.Group == nil || projected.Group.AllowsClientProtocol(protocol.ProtocolAnthropicMessages)
}

// textModerationProtocol maps client protocol IDs to the shared
// moderation identifiers.
func textModerationProtocol(proto protocol.ProtocolID) string {
	switch proto {
	case protocol.ProtocolGeminiGenerateContent:
		return moderation.ContentModerationProtocolGemini
	case protocol.ProtocolAnthropicMessages:
		return moderation.ContentModerationProtocolAnthropicMessages
	case protocol.ProtocolOpenAIChatCompletions:
		return moderation.ContentModerationProtocolOpenAIChat
	default:
		return moderation.ContentModerationProtocolOpenAIResponses
	}
}
