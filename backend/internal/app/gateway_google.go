package app

import (
	"context"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/generatecontent"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	providerpostgres "github.com/TokenFlux/TokenRouter/internal/provider/postgres"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream/gemini"
)

// gateway_google.go constructs Gemini and Antigravity forwarding runtimes and
// their HTTP executors.
// Gemini and Antigravity forwarding share the application's transport, request
// activity, and process-local GeminiToolCalls call-binding store. Gemini
// rate-limit observation uses its daily quota reset as a parser fallback, while
// both runtimes receive startup response limits and platform-specific
// credential and health services.

// geminiRateLimits accepts daily quota deadlines from Gemini forwarding.
type geminiRateLimits interface {
	SetRateLimited(context.Context, int64, time.Time) error
}

// provideGeminiToolCalls constructs the process-local scoped tool-call store
// shared by Gemini and Antigravity forwarding runtimes.
func provideGeminiToolCalls() *session.GeminiToolCalls {
	return &session.GeminiToolCalls{}
}

// googleForwardOptions copies Google forwarding limits and destination policy
// from required cfg. A nonpositive response-read limit selects the
// configuration default, and AllowedHosts is copied so this option slice can be
// held separately.
func googleForwardOptions(cfg *config.Config) generatecontent.Options {
	limit := cfg.Gateway.UpstreamResponseMaxBytes
	if limit <= 0 {
		limit = config.DefaultUpstreamResponseReadMaxBytes
	}
	return generatecontent.Options{
		Configured:           true,
		LogErrorBody:         cfg.Gateway.UpstreamErrorBodyLog.Enabled,
		LogErrorBodyMaxBytes: cfg.Gateway.UpstreamErrorBodyLog.MaxBytes,
		DebugHeaders:         cfg.Gateway.Gemini.DebugResponseHeaders,
		ResponseReadLimit:    limit,
		MaxLineSize:          cfg.Gateway.MaxSSELineBytes,
		StreamInterval:       cfg.Gateway.Streaming.DataIdleTimeoutSeconds,
		URLAllowlistEnabled:  cfg.Security.URLAllowlist.Enabled,
		AllowInsecureHTTP:    cfg.Security.URLAllowlist.AllowInsecureHTTP,
		AllowedHosts:         append([]string(nil), cfg.Security.URLAllowlist.UpstreamHosts...),
		AllowPrivateHosts:    cfg.Security.URLAllowlist.AllowPrivateHosts,
	}
}

// provideGeminiForward assembles Gemini credentials, transport, quota
// observation, shared tool-call bindings, and activity tracking. cfg and
// activity are required; the reset-time parser receives a daily fallback
// computed at observation time in the Gemini quota location.
func provideGeminiForward(store geminiRateLimits, tokens *provider.GeminiTokenSource, health *provideradapter.UpstreamHealth, precheck *provider.GeminiPrecheck, transport httpclient.UpstreamTransport, filter *egress.CompiledHeaderFilter, cfg *config.Config, activity *gatewayRequestActivity, attributes *routing.ModelAttributeService, toolCalls *session.GeminiToolCalls) *generatecontent.Gemini {
	daily := func() *int64 {
		// The reset parser expects a Unix-second timestamp for the quota deadline.
		value := provider.GeminiDailyResetTime(time.Now(), geminiQuotaLocation()).Unix()
		return &value
	}
	return &generatecontent.Gemini{
		Attributes:   attributes,
		Options:      googleForwardOptions(cfg),
		Tokens:       tokens,
		Health:       health,
		Transport:    transport,
		HeaderFilter: filter,
		ToolCalls:    toolCalls,
		Enter:        activity.Enter,
		Errors: &provideradapter.GeminiErrorObserver{
			Other:          health,
			Precheck:       precheck,
			SetRateLimited: store.SetRateLimited,
			DailyReset:     daily,
			ResetTime:      func(body []byte) *int64 { return gemini.ParseGeminiRateLimitResetTime(body, daily) },
		},
	}
}

// provideGeminiExecutor exposes the assembled Gemini runtime to gateway HTTP
// execution.
func provideGeminiExecutor(runtime *generatecontent.Gemini) *gatewayexchange.GeminiExecutor {
	return &gatewayexchange.GeminiExecutor{Runtime: runtime}
}

// provideAntigravityForward assembles Antigravity execution with retry, health,
// shared tool-call bindings, and runtime setting readers. cfg, readers, and
// activity are required by construction; credential, tool-call, and
// sticky-session dependencies are shared with the application graph.
func provideAntigravityForward(store *providerpostgres.ProviderStore, tokens *provider.AntigravityTokenSource, retry *provideradapter.AntigravityRetry, observer *provideradapter.AntigravityErrorObserver, transport httpclient.UpstreamTransport, readers *gatewayadapter.RuntimeReaders, sticky session.GatewayCache, cfg *config.Config, activity *gatewayRequestActivity, toolCalls *session.GeminiToolCalls) *generatecontent.Antigravity {
	return &generatecontent.Antigravity{
		Attributes: readers.Attributes,
		Options:    googleForwardOptions(cfg),
		Tokens:     tokens,
		Retry:      retry,
		Errors:     observer,
		Store:      store,
		Transport:  transport,
		Gateway:    readers.Gateway,
		Sticky:     sticky,
		ToolCalls:  toolCalls,
		Enter:      activity.Enter,
	}
}

// provideAntigravityExecutor exposes Antigravity forwarding through the gateway
// HTTP executor.
func provideAntigravityExecutor(runtime *generatecontent.Antigravity) *gatewayexchange.AntigravityExecutor {
	return &gatewayexchange.AntigravityExecutor{Runtime: runtime}
}
