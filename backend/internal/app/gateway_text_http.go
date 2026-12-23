package app

import (
	"context"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/gateway"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	conversationhttp "github.com/TokenFlux/TokenRouter/internal/gateway/conversation/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	"github.com/TokenFlux/TokenRouter/internal/gateway/promptpolicy"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/gateway/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	openaiwire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/upstream/gemini"
)

// gateway_text_http.go assembles HTTP text generation and shared
// concurrency and image admission resources.
// HTTP text endpoints share user slots and a local image limiter with media
// and WS handlers. Assembly keeps image admission options beside those
// resources, then binds route planning, session ownership, prompt policy, and
// protocol-specific request-wide recovery limits.

// provideOpenAIHTTPResources constructs shared concurrency and local image
// admission resources. Nil cfg leaves zero ping duration and nil image options;
// supplied ping seconds configure the helper, while the image limiter starts
// with its zero state.
func provideOpenAIHTTPResources(concurrency *scheduler.ConcurrencyService, cfg *config.Config) *gatewayhttp.OpenAIHTTPResources {
	ping := time.Duration(0)
	imageOptions := openAIImageAdmissionOptions(cfg)
	if cfg != nil {
		// Waiting response heartbeats use the configured ping interval in seconds.
		ping = time.Duration(cfg.Gateway.Streaming.WaitPingIntervalSeconds) * time.Second
	}
	return &gatewayhttp.OpenAIHTTPResources{Concurrency: gatewayhttp.NewConcurrencyHelper(concurrency, gatewayhttp.SSEPingFormatComment, ping), Images: &scheduler.ImageConcurrencyLimiter{}, ImageOptions: imageOptions}
}

// openAIImageAdmissionOptions returns nil for absent configuration or copied
// image settings. OverflowMode enables waiting only after trimming matches the
// configured wait constant, and timeout seconds become a duration for
// admission.
func openAIImageAdmissionOptions(cfg *config.Config) *gatewayhttp.OpenAIImageAdmissionOptions {
	if cfg == nil {
		return nil
	}
	value := cfg.Gateway.Images.Concurrency
	// Image wait timeout is expressed in configuration seconds and consumed as a duration.
	return &gatewayhttp.OpenAIImageAdmissionOptions{Enabled: value.Enabled, Limit: value.MaxConcurrentRequests, Wait: strings.TrimSpace(value.OverflowMode) == config.ImageConcurrencyOverflowModeWait, Timeout: time.Duration(value.WaitTimeoutSeconds) * time.Second, MaxWaiting: value.MaxWaitingRequests}
}

// provideTextHTTP assembles OpenAI text preparation around the attempt
// runtime. All protocols share the same execution runtime and request barrier.
func provideTextHTTP(
	source *gatewayexchange.OpenAIResponsesExecutor,
	funding *admission.FundingAdmission,
	keys *apikey.APIKeyService,
	resources *gatewayhttp.OpenAIHTTPResources,
	cyber *gatewayhttp.CyberHandler,
	rules *errorpolicy.ErrorPassthroughService,
	moderator *moderation.ContentModerationService,
	prompts *promptpolicy.Service,
	cfg *config.Config,
	attempts conversationhttp.AttemptBindings,
	activity *gatewayRequestActivity,
	planner *gatewayadapter.RoutePlanner, cache session.GatewayCache,
	settings *gateway.RuntimeSettings,
	subscriptions *billing.SubscriptionService,
	geminiServices conversationhttp.GeminiServices,
) *conversationhttp.TextHandler {
	options := textOptions(cfg)
	options.Observe = telemetry.Failover
	bindings := textBindings(source, funding, keys, resources, cyber, rules, moderator, planner, cache, subscriptions)
	if settings != nil {
		bindings.ClientVersions = settings.GetClaudeCodeVersionBounds
	}
	result := conversationhttp.NewTextHandler(options, bindings, prompts, attempts)
	result.Gemini = geminiServices
	result.BindRequestActivity(activity.Enter)
	return result
}

// textOptions captures body limits and the shared switch limit.
// Positive configured switches replace the default, positive keepalive seconds
// become a Compact duration, and ForceCodexCLI is copied from startup
// configuration.
func textOptions(cfg *config.Config) conversationhttp.TextOptions {
	options := conversationhttp.TextOptions{MaxSwitches: 10}
	if cfg != nil {
		options.ForceCodexCLI = cfg.Gateway.OpenAI.Codex.ForceCLI
		options.MaxBodyBytes = cfg.Gateway.MaxRequestBodyBytes
		if cfg.Gateway.Failover.MaxProviderSwitches > 0 {
			options.MaxSwitches = cfg.Gateway.Failover.MaxProviderSwitches
		}
		if cfg.Gateway.Streaming.KeepaliveIntervalSeconds > 0 {
			// Compact heartbeats use the positive keepalive interval in configured seconds.
			options.CompactKeepaliveInterval = time.Duration(cfg.Gateway.Streaming.KeepaliveIntervalSeconds) * time.Second
		}
	}
	return options
}

// textBindings binds preparation, owner lookup, admission, and
// destination fallback. Dependency flags let the HTTP handler reject missing
// services; owner lookup returns untyped nil when source, Lineage, or Store is
// absent, and the route-planning callback requires planner when invoked after
// those dependency checks.
func textBindings(source *gatewayexchange.OpenAIResponsesExecutor, funding *admission.FundingAdmission, keys *apikey.APIKeyService, resources *gatewayhttp.OpenAIHTTPResources, cyber *gatewayhttp.CyberHandler, rules *errorpolicy.ErrorPassthroughService, moderator *moderation.ContentModerationService, planner *gatewayadapter.RoutePlanner, cache session.GatewayCache, subscriptions *billing.SubscriptionService) conversationhttp.TextBindings {
	var moderationPort gatewayhttp.ModerationPort
	if moderator != nil {
		moderationPort = moderator
	}
	bindings := conversationhttp.TextBindings{
		Dependencies: gatewayhttp.OpenAIDependencies{
			Handler:     true,
			Gateway:     source != nil,
			Funding:     funding != nil,
			Keys:        keys != nil,
			Concurrency: resources != nil && resources.Concurrency != nil && resources.Concurrency.Service() != nil,
		},
		Resources: resources,
		ResponseOwner: func() session.HTTPResponseOwnerReader {
			if source == nil || source.Lineage == nil || source.Lineage.Store == nil {
				return nil
			}
			return source.Lineage.Store
		},
		Moderation: moderationPort,
		PlanRoute: func(ctx context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
			return planner.PlanKey(ctx, key, model)
		},
		ReplaceModel:        openaiwire.ReplaceModelInBody,
		ClientGroupFallback: provideClientGroupFallbackResolver(keys, funding, subscriptions, cache),
		Errors:              rules,
		Funding:             funding,
		Cyber:               cyber,
		IsolateSession:      messageSessionIsolation(cache),
	}
	return bindings
}

// provideGeminiServices binds the sticky-session store.
func provideGeminiServices(choices *selection.Generic, resources *gatewayhttp.OpenAIHTTPResources) conversationhttp.GeminiServices {
	var concurrency *gatewayhttp.ConcurrencyHelper
	if resources != nil {
		concurrency = resources.Concurrency
	}
	return conversationhttp.GeminiServices{
		Images: resources, Concurrency: concurrency,

		ValidateModel: gemini.IsSafeGeminiModelPathSegment, Lookup: choices.GetCachedSessionProviderID,
	}
}
