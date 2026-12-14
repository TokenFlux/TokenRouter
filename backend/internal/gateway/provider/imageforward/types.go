package imageforward

import (
	"context"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// types.go defines HTTP-independent image execution dependencies and attempt diagnostics shared between gateway services and Creative Studio.
// Separating protocol execution, failover state, provider health updates, and
// Ops error collection from Gin HTTP contexts lets asynchronous tasks reuse the
// same multi-provider resilience rules without forging synthetic HTTP writers.
//
// Image consumers borrow validated documents only during the native exchange.
// Diagnostics retain no prompt or media bytes.

// RequestBuilderServices supplies URL resolution, outbound allowlist checks,
// TLS profile lookup, and OAuth Responses carrier construction.
type RequestBuilderServices interface {
	// ImagesURL resolves the selected provider's native OpenAI Images endpoint.
	ImagesURL(*gatewayprovider.ExecutionProvider, string) (string, error)
	// ValidateBaseURL applies outbound URL allowlist rules to generation and download URLs.
	ValidateBaseURL(string) (string, error)
	// TLSProfile selects the TLS fingerprint profile configured for the provider.
	TLSProfile(*gatewayprovider.ExecutionProvider, ...egress.TLSFingerprintRouterMatchResult) *tlsfingerprint.Profile
}

// Dependencies holds shared Gin-free execution, scheduling, health, error-rule,
// and Ops services used by Runner across image generation attempts.
type Dependencies struct {
	ImageLimits protocol.ImageLimits // configured file and response limits
	// ImageResponses builds an authenticated OpenAI OAuth /v1/responses request
	// carrying the hosted image_generation tool payload.
	ImageResponses func(context.Context, *gatewayprovider.ExecutionProvider, []byte, string) (*http.Request, error)
	Requests       RequestBuilderServices                     // URL, allowlist, and TLS profile helpers
	Credentials    *providercore.OpenAIExecutionCredentials   // OpenAI and Grok credential resolver
	Identity       *gatewayprovider.ExecutionAgentIdentity    // Agent Identity header and recovery service
	Transport      httpclient.UpstreamTransport               // shared outbound HTTP transport pool
	Routes         gatewayprovider.GrokRoutes                 // Grok media endpoint URL builder
	GeminiTokens   *providercore.GeminiTokenSource            // Gemini OAuth and Vertex bearer token source
	Attributes     *routing.ModelAttributeService             // five-layer model attribute resolver
	OpenAIHealth   *provideradapter.OpenAIResponseHealth      // OpenAI provider health and rate-limit observer
	ImageCooldown  *provideradapter.ImageToolCooldown         // Codex OAuth image-tool cooldown recorder
	GrokHealth     *provideradapter.GrokHealth                // Grok provider health and cooldown observer
	GrokProber     gatewayprovider.GrokMediaEligibilityProber // optional Grok media quota prober
	GeminiHealth   *provideradapter.GeminiErrorObserver       // Gemini 429 and auth health observer
	ErrorRules     *errorpolicy.ErrorPassthroughService       // administrator error passthrough matcher
	OpsService     *ops.OpsService                            // Ops error persistence service
	OpsQueue       *ops.ErrorLogQueue                         // nonblocking Ops batch error queue

	// SelectCompatible and SelectGeneric drive in-turn failover across OpenAI,
	// Grok, and Gemini candidate providers within the run's target group when
	// earlier provider attempts fail with retryable errors.
	SelectCompatible *selection.Compatible // OpenAI and Grok load-aware provider selector
	SelectGeneric    *selection.Generic    // Gemini load-aware provider selector

	// StopOAuth429 optionally stops further provider switches after configured
	// OAuth 429 limits are reached; nil disables OAuth-specific switch caps.
	StopOAuth429 func(*gatewayprovider.ExecutionProvider, int, int, *failover.OAuth429State) bool
	// Enter optionally registers each outbound exchange with active request
	// activity tracking and returns its completion callback when non-nil.
	Enter       func() (func(), error)
	MaxSwitches int // maximum in-turn provider transitions (defaults to 3 when <= 0)
}

// InitialSelection carries the first provider admitted during worker preparation
// into the failover loop so its slot is consumed and released on attempt zero.
type InitialSelection struct {
	Selection     *gatewayprovider.SelectionResult // initially admitted scheduler selection
	UpstreamModel string                           // validated upstream model for initial provider
	Release       func()                           // idempotent initial provider slot release
}

// attemptDiagnostics retains sanitized error metadata and Ops observations from
// a single provider exchange without storing user prompts or media payloads.
type attemptDiagnostics struct {
	ObservedStatus int    // real upstream status when the gateway synthesized a failure
	Detail         string // numeric-only diagnostics

	StatusCode         int                         // observed HTTP status or 0 for transport/semantic errors
	ErrorCode          string                      // upstream or semantic protocol error code
	ErrorType          string                      // upstream protocol error category
	RawMessage         string                      // extracted upstream diagnostic text before prompt scrubbing
	Retryable          bool                        // whether queue-level retries may run if failover exhausts
	UserError          bool                        // true when failure stems from prompt, media, or parameter input
	UpstreamURL        string                      // query-stripped outbound endpoint URL
	RequestID          string                      // upstream request correlation header
	SkipOps            bool                        // administrator passthrough rule requested skip_monitoring
	ExcludeSLA         bool                        // administrator passthrough rule requested exclude_from_sla
	FailoverErr        error                       // non-nil when gateway/media.RunImages should switch providers
	TerminalErr        error                       // terminal classified CreativeUpstreamError when switching declines
	ServedImageQuality string                      // Quality reported on an image receipt.
	Outputs            []creative.CreativeOutput   // decoded generated image outputs from succeeded attempt
	Usage              creative.CreativeTokenUsage // normalized six-bucket multimodal token usage counters
	ServiceTier        string                      // upstream billing service tier reported on response
	ModelVersion       string                      // upstream model version identifier when returned
}

// providerProxyURL returns the configured proxy URL string for an execution
// provider when both proxy ID and hydrated proxy record are present.
func providerProxyURL(value *gatewayprovider.ExecutionProvider) string {
	if value == nil || value.Record.ProxyID == nil || value.Record.Proxy == nil {
		return ""
	}
	return value.Record.Proxy.URL()
}
