package imageforward

import (
	"bytes"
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
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// types.go defines HTTP-independent image execution dependencies, buffered
// sinks, and attempt diagnostics shared between gateway services and Creative Studio.
// Separating protocol execution, failover state, provider health updates, and
// Ops error collection from Gin HTTP contexts lets asynchronous tasks reuse the
// same multi-provider resilience rules without forging synthetic HTTP writers.
//
// BufferedSink implements upstream.OutputSink in memory so native OpenAI and
// Grok media executors run unmodified while keeping retry windows open across
// provider switches. Diagnostics accumulate sanitized per-attempt observations
// under zero-prompt-retention rules before asynchronous Ops persistence.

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

// BufferedSink captures upstream status, headers, and body bytes in memory for
// non-HTTP media execution callers.
type BufferedSink struct {
	Status    int          // captured response HTTP status code
	Headers   http.Header  // captured response headers
	Committed bool         // true after Begin records output metadata
	Body      bytes.Buffer // accumulated response payload bytes
}

// attemptDiagnostics retains sanitized error metadata and Ops observations from
// a single provider exchange without storing user prompts or media payloads.
type attemptDiagnostics struct {
	StatusCode   int                         // observed HTTP status or 0 for transport/semantic errors
	ErrorCode    string                      // upstream or semantic protocol error code
	ErrorType    string                      // upstream protocol error category
	RawMessage   string                      // extracted upstream diagnostic text before prompt scrubbing
	Retryable    bool                        // whether queue-level retries may run if failover exhausts
	UserError    bool                        // true when failure stems from prompt, media, or parameter input
	UpstreamURL  string                      // query-stripped outbound endpoint URL
	RequestID    string                      // upstream request correlation header
	SkipOps      bool                        // administrator passthrough rule requested skip_monitoring
	ExcludeSLA   bool                        // administrator passthrough rule requested exclude_from_sla
	FailoverErr  error                       // non-nil when gateway/media.RunImages should switch providers
	TerminalErr  error                       // terminal classified CreativeUpstreamError when switching declines
	Outputs      []creative.CreativeOutput   // decoded generated image outputs from succeeded attempt
	Usage        creative.CreativeTokenUsage // normalized six-bucket multimodal token usage counters
	ServiceTier  string                      // upstream billing service tier reported on response
	ModelVersion string                      // upstream model version identifier when returned
}

// Reset clears captured status, headers, and buffered bytes before another
// provider attempt reuses this sink.
func (s *BufferedSink) Reset() {
	if s == nil {
		return
	}
	s.Status = 0
	s.Headers = nil
	s.Committed = false
	s.Body.Reset()
}

// Begin records response status and clones headers into memory.
func (s *BufferedSink) Begin(head upstream.OutputHead) error {
	s.Committed = true
	s.Status = head.Status
	if head.Header != nil {
		s.Headers = head.Header.Clone()
	}
	return nil
}

// Emit appends borrowed event payload bytes into the sink's owned buffer.
func (s *BufferedSink) Emit(event upstream.OutputEvent) error {
	if len(event.Data) > 0 {
		_, _ = s.Body.Write(event.Data)
	}
	return nil
}

// Bytes returns the buffered response payload slice.
func (s *BufferedSink) Bytes() []byte {
	if s == nil {
		return nil
	}
	return s.Body.Bytes()
}

// providerProxyURL returns the configured proxy URL string for an execution
// provider when both proxy ID and hydrated proxy record are present.
func providerProxyURL(value *gatewayprovider.ExecutionProvider) string {
	if value == nil || value.Record.ProxyID == nil || value.Record.Proxy == nil {
		return ""
	}
	return value.Record.Proxy.URL()
}
