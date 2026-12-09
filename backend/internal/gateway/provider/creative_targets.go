package provider

import (
	"context"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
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

	// Requests supplies endpoint validation and generation transport policy.
	Requests       CreativeRequestServices
	Credentials    *providercore.OpenAIExecutionCredentials
	Identity       *ExecutionAgentIdentity
	Transport      httpclient.UpstreamTransport
	Routes         GrokRoutes
	GeminiTokens   *providercore.GeminiTokenSource
	Attributes     *routing.ModelAttributeService
	OpenAIHealth   *provideradapter.OpenAIResponseHealth
	ImageCooldown  *provideradapter.ImageToolCooldown
	GrokHealth     *provideradapter.GrokHealth
	GrokProber     GrokMediaEligibilityProber
	GeminiHealth   *provideradapter.GeminiErrorObserver
	UpstreamHealth *provideradapter.UpstreamHealth
	ErrorRules     *errorpolicy.ErrorPassthroughService
	OpsService     *ops.OpsService
	OpsQueue       *ops.ErrorLogQueue
	StopOAuth429   func(*ExecutionProvider, int, int, *failover.OAuth429State) bool
	Enter          func() (func(), error)
	MaxSwitches    int

	// Execute Hook allows app wiring to bind the imageforward.Runner implementation
	// without introducing a package cycle between gateway/provider and subpackages.
	Execute func(
		ctx context.Context,
		group *routing.Group,
		allowUpstream func(string) bool,
		groupMappedModel string,
		headerHashKey []byte,
		initial *SelectionResult,
		initialModel string,
		initialRelease func(),
		run creative.CreativeRun,
		payload creative.CreativeRunPayload,
	) (*creative.CreativeExecuteResult, error)
}

// ImageDownloader builds a public-host image downloader routed through
// provider's configured proxy while omitting provider authentication headers.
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
