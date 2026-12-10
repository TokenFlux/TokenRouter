package provider

import (
	"context"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// creative_targets.go binds shared Gin-free transport, credential, health,
// error-rule, and Ops dependencies for Creative Studio image execution.
// Creative image tasks share the API gateway's outbound transport, public-image
// URL download isolation, provider health and cooldown services, administrator
// passthrough rules, and Ops error queue without coupling to HTTP framework
// request state.

// CreativeRequestServices supplies URL builders, outbound allowlist checks, and
// TLS fingerprint lookup for Creative Studio execution.
type CreativeRequestServices interface {
	// ImagesURL resolves the selected provider's image endpoint for generation requests.
	ImagesURL(*ExecutionProvider, string) (string, error)
	// ValidateBaseURL applies outbound URL policy to generation and public image download targets.
	ValidateBaseURL(string) (string, error)
	// TLSProfile resolves the selected provider's TLS profile for authenticated image generation.
	TLSProfile(*ExecutionProvider, ...egress.TLSFingerprintRouterMatchResult) *tlsfingerprint.Profile
}

// CreativeTargets retains shared Gin-free execution, health, error-policy, and
// Ops services consumed by the Creative Studio failover runner.
type CreativeTargets struct {
	// ImageResponses constructs an OAuth carrier request using gateway headers
	// and identity. It is required only for selected OAuth creative execution.
	ImageResponses func(context.Context, *ExecutionProvider, []byte, string) (*http.Request, error)

	Requests      CreativeRequestServices                                          // URL builders, allowlists, and TLS fingerprint hooks
	Credentials   *providercore.OpenAIExecutionCredentials                         // OpenAI and Grok execution credential resolver
	Identity      *ExecutionAgentIdentity                                          // Agent Identity header and recovery manager
	Transport     httpclient.UpstreamTransport                                     // shared outbound HTTP transport pool
	Routes        GrokRoutes                                                       // Grok media endpoint URL resolver
	GeminiTokens  *providercore.GeminiTokenSource                                  // Gemini OAuth and Vertex bearer token source
	Attributes    *routing.ModelAttributeService                                   // five-layer model attribute service
	OpenAIHealth  *provideradapter.OpenAIResponseHealth                            // OpenAI provider health and rate-limit observer
	ImageCooldown *provideradapter.ImageToolCooldown                               // Codex OAuth image-tool cooldown recorder
	GrokHealth    *provideradapter.GrokHealth                                      // Grok provider health and cooldown observer
	GrokProber    GrokMediaEligibilityProber                                       // optional Grok media quota prober
	GeminiHealth  *provideradapter.GeminiErrorObserver                             // Gemini 429 and auth health observer
	ErrorRules    *errorpolicy.ErrorPassthroughService                             // administrator error passthrough matcher
	OpsService    *ops.OpsService                                                  // Ops error persistence service
	OpsQueue      *ops.ErrorLogQueue                                               // nonblocking Ops batch error queue
	StopOAuth429  func(*ExecutionProvider, int, int, *failover.OAuth429State) bool // OAuth 429 switch limit callback
	Enter         func() (func(), error)                                           // optional active-request tracker hook
	MaxSwitches   int                                                              // maximum in-turn failover provider transitions
}

// ImageDownloader builds a public-host image downloader routed through
// provider's configured proxy while omitting provider authentication headers.
// A nil receiver, missing request validator, or missing transport returns zero
// options; a nil provider omits per-provider proxy and concurrency bindings.
func (s *CreativeTargets) ImageDownloader(provider *ExecutionProvider) openai.ImageBackfillOptions {
	if s == nil || s.Requests == nil || s.Transport == nil {
		return openai.ImageBackfillOptions{}
	}
	return openai.ImageBackfillOptions{
		ValidateURL: func(raw string) (string, error) {
			return s.Requests.ValidateBaseURL(raw)
		},
		Do: func(req *http.Request) (*http.Response, error) {
			var id int64
			var concurrency int
			if provider != nil {
				id = provider.Record.ID
				concurrency = provider.Record.Concurrency
			}
			req = req.WithContext(telemetry.WithoutRequestCapture(req.Context()))
			return s.Transport.Do(req, creativeTargetProxyURL(provider), id, concurrency)
		},
	}
}

// creativeTargetProxyURL returns the hydrated proxy URL for a target with both
// proxy ID and record. Nil targets or incomplete proxy hydration select an
// empty transport proxy string.
func creativeTargetProxyURL(value *ExecutionProvider) string {
	if value == nil || value.Record.ProxyID == nil || value.Record.Proxy == nil {
		return ""
	}
	return value.Record.Proxy.URL()
}
