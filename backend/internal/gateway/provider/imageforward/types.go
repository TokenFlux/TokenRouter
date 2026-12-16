package imageforward

import (
	"context"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// types.go defines HTTP-independent image execution dependencies and attempt diagnostics shared between gateway services and Creative Studio.
// Separating protocol execution, failover state, provider health updates, and
// Ops error collection from Gin HTTP contexts lets asynchronous tasks reuse the
// same multi-provider resilience rules without forging synthetic HTTP writers.
//
// Image consumers borrow validated documents only during the native exchange.
// Only sanitized metadata may leave the request scope through diagnostics.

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

// CompatibleSelector is the Images scheduler used by creative failover.
// The one-attempt HTTP exchange does not depend on a concrete scheduler.
type CompatibleSelector interface {
	SelectProviderWithSchedulerForImages(context.Context, *int64, string, string, map[int64]struct{}) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error)
	ReportOpenAIProviderScheduleResultForSelection(*gatewayprovider.SelectionResult, int64, string, bool, *int)
}

// GeminiSelector preserves generic scheduler admission and timing feedback.
type GeminiSelector interface {
	SelectProviderWithLoadAwareness(context.Context, *int64, string, string, map[int64]struct{}) (*gatewayprovider.SelectionResult, error)
	ReportAdvancedProviderScheduleResult(*gatewayprovider.SelectionResult, int64, bool, *forward.MessagesResult)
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
	SelectCompatible CompatibleSelector // OpenAI and Grok load-aware provider selector
	SelectGeneric    GeminiSelector     // Gemini load-aware provider selector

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

// AttemptDiagnostics carries the result of one provider exchange. Response,
// Outputs and RawMessage are transient and must never be logged directly.
type AttemptDiagnostics struct {
	SentSize         string       // actual image size or resolution sent to the provider
	SentQuality      string       // requested quality after target capability filtering
	Response         *ir.Response // validated image output for delivery to protocol clients
	Losses           []ir.Loss    // conversion diagnostics for this attempt
	InputImageCount  int          // number of submitted references excluding the mask
	ObservedImages   int          // completed upstream images, including failed deliveries
	ImageOutputSizes []string     // sizes in completion order when available
	ImageFrameCount  int          // validated GIF billing units

	ObservedStatus int    // real upstream status when the gateway synthesized a failure
	Detail         string // numeric-only diagnostics

	StatusCode         int                       // observed HTTP status or 0 for transport/semantic errors
	ErrorCode          string                    // upstream or semantic protocol error code
	ErrorType          string                    // upstream protocol error category
	RawMessage         string                    // extracted upstream diagnostic text before prompt scrubbing
	Retryable          bool                      // whether queue-level retries may run if failover exhausts
	UserError          bool                      // true when failure stems from prompt, media, or parameter input
	UpstreamURL        string                    // query-stripped outbound endpoint URL
	RequestID          string                    // upstream request correlation header
	SkipOps            bool                      // administrator passthrough rule requested skip_monitoring
	ExcludeSLA         bool                      // administrator passthrough rule requested exclude_from_sla
	FailoverErr        error                     // non-nil when gateway/media.RunImages should switch providers
	TerminalErr        error                     // terminal classified CreativeUpstreamError when switching declines
	ServedImageQuality string                    // Quality reported on an image receipt.
	Outputs            []creative.CreativeOutput // decoded generated image outputs from succeeded attempt
	Usage              *ir.Usage                 // disjoint counters retained independently of output delivery
	ServiceTier        string                    // upstream billing service tier reported on response
	ModelVersion       string                    // upstream model version identifier when returned
}

// providerProxyURL returns the configured proxy URL string for an execution
// provider when both proxy ID and hydrated proxy record are present.
func providerProxyURL(value *gatewayprovider.ExecutionProvider) string {
	if value == nil || value.Record.ProxyID == nil || value.Record.Proxy == nil {
		return ""
	}
	return value.Record.Proxy.URL()
}
