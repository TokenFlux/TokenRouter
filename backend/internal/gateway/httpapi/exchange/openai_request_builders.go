package exchange

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/compat"
	gatewayresponses "github.com/TokenFlux/TokenRouter/internal/gateway/provider/responses"
	gatewaytransport "github.com/TokenFlux/TokenRouter/internal/gateway/provider/transport"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_request_builders.go builds Responses requests with selected targets,
// model attributes and identity callbacks. Responses builders resolve the
// selected provider's protocol target before adding credentials and caller
// metadata. Ordinary and passthrough requests share dynamic identity, session,
// and header callbacks; the upstream builders apply them in order, while this
// adapter applies model attributes, DeepSeek per-user isolation digests, and
// native Kimi, Zhipu, and DeepSeek normalization.

// Target supplies deferred Responses URL selection for the current execution
// provider. OAuth and eligible setup-token providers choose Codex; API-key
// providers use a validated protocol base. Passthrough affects setup-token
// eligibility, and every resolved target receives the validated inbound
// Responses path suffix.
func (s *OpenAIRequests) Target(c *gin.Context, a *gatewayprovider.ExecutionProvider, passthrough bool) gatewayresponses.RequestTargetOptions {
	oauth := a.Record.Type == capability.ProviderTypeOAuth || a.Record.Type == capability.ProviderTypeSetupToken && (!passthrough || a.View().IsOpenAIOAuthLike())
	return gatewayresponses.RequestTargetOptions{
		OAuthTarget: oauth, APIKey: a.Record.Type == capability.ProviderTypeAPIKey, DefaultURL: OpenaiPlatformAPIURL, CodexURL: ChatgptCodexURL,
		BaseURL: func() string {
			target := gatewayprovider.ExecutionProtocolTarget(a)
			// Legacy adaptive Kimi, Zhipu, and DeepSeek calls can reach the
			// Responses builder before an operation protocol is attached.
			// Preserve its Responses slot selection while BaseURL owns
			// platform-specific address resolution.
			if target.UsesStatelessResponses() {
				target.Protocol = protocol.ProtocolOpenAIResponses
			}
			return target.BaseURL()
		}, Validate: s.ValidateBaseURL, FromBase: func(base string) string { return gatewayresponses.ResponsesEndpoint(a.Record.Platform, base) }, AppendSuffix: func(base string) string {
			return openai.AppendResponsesPathSuffix(base, gatewayhttp.OpenAIResponsesRequestPathSuffix(c))
		},
	}
}

// responseOptions binds synchronous header-building callbacks for transport on
// this HTTP attempt while sharing one final-body model/service_tier lookup across
// RoutingHint and Diagnostics.
func (s *OpenAIRequests) responseOptions(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider, token, targetURL, upstreamModel string, isCodexCLI bool, transport string, routerMatch ...egress.TLSFingerprintRouterMatchResult) openai.ResponsesRequestOptions {
	routingHint, diagnostics := BindOpenAIHTTPRoutingCallbacks(ctx, provider, transport)
	// Other platforms share these builders. Only ordinary HTTP Responses
	// generation on OpenAI API keys owns the zstd policy.
	var compression *httpclient.RequestZstd
	if provider != nil && provider.Record.IsOpenAI() && provider.Record.Type == capability.ProviderTypeAPIKey &&
		gatewayhttp.OpenAIResponsesRequestPathSuffix(c) == "" && !gatewayhttp.IsOpenAINativeCompactionV2(c) {
		minBytes, level := provider.Record.ResponsesZstd()
		compression = &httpclient.RequestZstd{MinBytes: minBytes, Level: level}
	}
	return openai.ResponsesRequestOptions{
		RequestZstd: compression,
		URL:         targetURL, ForwardHeaders: func() http.Header { return c.Request.Header },
		Authenticate: func(ctx context.Context) (http.Header, error) {
			return s.Identity.Headers(ctx, provider, token)
		},
		ProviderHeaders: func(ctx context.Context, headers http.Header) error {
			provideradapter.SetChatGPTAccountHeaders(headers, provider.View())
			return nil
		},
		UsesCodex:      provider.View().UsesOpenAICodexProtocol,
		IsCompact:      func() bool { return gatewayhttp.IsOpenAIResponsesCompactPath(c) },
		ForceCodexCLI:  func() bool { return s.Options.ForceCLI },
		AllowHeader:    func(name string) bool { return openaiAllowedHeaders[name] },
		GuardTurnState: func(headers http.Header) { s.Turns.Guard(c, provider, headers) },
		MessagesBridge: func(body []byte) bool {
			return IsOpenAICompatMessagesBridgeContext(c) || compat.IsOpenAICompatMessagesBridgeBody(body)
		},
		Originator:     func() string { return ResolveOpenAIUpstreamOriginator(c, isCodexCLI, routerMatch...) },
		CompactSession: func() string { return gatewayhttp.ResolveOpenAICompactSessionID(c) },
		APIKeyID:       func() int64 { return gatewayhttp.APIKeyIDFromContext(c) },
		IsolateSession: func(keyID int64, raw string) string {
			return openai.IsolateOpenAIUpstreamSessionID(keyID, provideradapter.CodexIdentityNamespace(gatewayhttp.CodexIdentityRecord(c, provider.View())), raw)
		},
		ApplyUserAgent: func(req *http.Request) { s.ApplyUserAgent(ctx, c, provider, req, false, routerMatch...) },
		ApplyProviderIdentity: func(headers http.Header) {
			openai.ApplyCodexProviderIdentityHeaders(headers, provideradapter.CodexIdentityNamespace(gatewayhttp.CodexIdentityRecord(c, provider.View())), gatewayhttp.APIKeyIDFromContext(c))
		},
		ApplyFingerprint: func(headers http.Header) { gatewayhttp.ApplyStagedCodexFingerprintHeaders(c, provider.View(), headers) },
		OverrideHeaders:  gatewaytransport.BindExecutionHeadersWithModel(ctx, provider, upstreamModel),
		FinalizeProviderHeaders: func(headers http.Header) {
			gatewaytransport.FinalizeRequestHeaders(provider, targetURL, ClientHeaderReader(c), headers)
		},
		BetaFeatures: func(headers http.Header) {
			gatewayhttp.ApplyOpenAICodexBetaFeatures(c, provider != nil && provider.View().IsOpenAIOAuthLike(), headers)
		},
		RoutingHint: routingHint,
		Diagnostics: diagnostics,
	}
}

// Build constructs an ordinary Responses request for the selected provider.
// Model attribute preparation may fail before target construction. The
// delegated builder records the selected endpoint, injects enabled DeepSeek
// per-user digests on non-Compact routes, normalizes Kimi and DeepSeek input,
// and applies request-specific headers using c and the supplied execution context.
func (s *OpenAIRequests) Build(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider, body []byte, token string, isStream bool, promptCacheKey string, isCodexCLI bool, routerMatch ...egress.TLSFingerprintRouterMatchResult) (*http.Request, error) {
	var err error
	body, err = s.applyModelAttributes(ctx, provider, body, "openai_responses")
	if err != nil {
		return nil, err
	}
	body = stripOpenAIWireEffortIfMatched(ctx, c, provider, body, protocol.ProtocolOpenAIResponses)
	if !gatewayhttp.IsOpenAIResponsesCompactPath(c) {
		body = applyDeepSeekOutboundUserID(ctx, c, provider, body, protocol.ProtocolOpenAIResponses)
	}
	wireModel, _ := readOpenAIRoutingBodyFields(body)
	return gatewayresponses.BuildResponsesRequest(ctx, body, promptCacheKey, s.Target(c, provider, false), func(path string) { gatewayhttp.SetActualOpenAIUpstreamEndpoint(c, path) }, func(b []byte) []byte {
		return gatewayresponses.NormalizeStatelessResponsesBody(provider != nil && gatewayprovider.ExecutionProtocolTarget(provider).UsesStatelessResponses(), b)
	}, func(target string) openai.ResponsesRequestOptions {
		return s.responseOptions(ctx, c, provider, token, target, wireModel, isCodexCLI, "http", routerMatch...)
	})
}

// BuildPassthrough constructs a Responses request with the passthrough header
// policy. It applies model attributes, enabled DeepSeek per-user digests on
// non-Compact routes, and Kimi and DeepSeek normalization before the upstream
// builder. Absent inbound request headers become nil; timeout forwarding uses
// startup permission, and user-agent selection receives passthrough mode for
// the current provider.
func (s *OpenAIRequests) BuildPassthrough(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	token string,
	routerMatch ...egress.TLSFingerprintRouterMatchResult,
) (*http.Request, error) {
	var err error
	body, err = s.applyModelAttributes(ctx, provider, body, "openai_responses")
	if err != nil {
		return nil, err
	}
	body = stripOpenAIWireEffortIfMatched(ctx, c, provider, body, protocol.ProtocolOpenAIResponses)
	if !gatewayhttp.IsOpenAIResponsesCompactPath(c) {
		body = applyDeepSeekOutboundUserID(ctx, c, provider, body, protocol.ProtocolOpenAIResponses)
	}
	wireModel, _ := readOpenAIRoutingBodyFields(body)
	return gatewayresponses.BuildPassthroughRequest(ctx, body, s.Target(c, provider, true), func(b []byte) []byte {
		return gatewayresponses.NormalizeStatelessResponsesBody(provider != nil && gatewayprovider.ExecutionProtocolTarget(provider).UsesStatelessResponses(), b)
	}, func(target string) openai.PassthroughRequestOptions {
		options := s.responseOptions(ctx, c, provider, token, target, wireModel, false, "http_passthrough", routerMatch...)
		// Passthrough can be built without inbound headers; a nil
		// source leaves authentication and required upstream headers to
		// the request builder callbacks.
		options.ForwardHeaders = func() http.Header {
			if c == nil || c.Request == nil {
				return nil
			}
			return c.Request.Header
		}
		options.ApplyUserAgent = func(req *http.Request) { s.ApplyUserAgent(ctx, c, provider, req, true, routerMatch...) }
		return openai.PassthroughRequestOptions{
			ResponsesRequestOptions: options,
			AllowTimeoutHeaders:     s.AllowTimeoutHeaders,
			AllowPassthroughHeader:  isOpenAIPassthroughAllowedRequestHeader,
			MatchedOriginator: func() string {
				if len(routerMatch) > 0 && routerMatch[0].Matched {
					return strings.TrimSpace(routerMatch[0].UpstreamOriginator)
				}
				return ""
			},
		}
	})
}

// stripOpenAIWireEffortIfMatched removes wire effort fields from outbound
// OpenAI-family or native Anthropic request bytes when the provider enables
// effort_model_mapping_strip_effort and an effort-scoped model rule matched
// this request. Route plan models are consulted first so already-rewritten
// bodies still evaluate against the pre-mapping request model.
func stripOpenAIWireEffortIfMatched(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider, body []byte, wireProtocol protocol.ProtocolID) []byte {
	if provider == nil || len(body) == 0 {
		return body
	}
	model := ""
	if plan, ok := requeststate.RoutePlanFromContext(ctx); ok {
		model = plan.Models().GroupMappedModel
		if model == "" {
			model = plan.Models().RequestedModel
		}
	}
	if model == "" && c != nil {
		model = gatewayhttp.ErrorRequestModel(c)
	}
	if model == "" {
		model = gjson.GetBytes(body, "model").String()
	}
	if !gatewayprovider.ExecutionModelPolicy(provider).ShouldStripWireEffort(ctx, model) {
		return body
	}
	return requeststate.StripWireReasoningEffortForContext(ctx, body, wireProtocol)
}

// applyDeepSeekOutboundUserID delegates DeepSeek per-user digest injection
// using ctx, falling back to c.Request.Context() when ctx carries no
// AccessSnapshot so detached or background-derived contexts still resolve the
// authenticated request actor.
func applyDeepSeekOutboundUserID(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	wireProtocol protocol.ProtocolID,
) []byte {
	if _, ok := apikey.AccessSnapshotFromContext(ctx); !ok && c != nil && c.Request != nil {
		ctx = c.Request.Context()
	}
	return gatewaytransport.ApplyDeepSeekOutboundUserID(ctx, provider, body, wireProtocol)
}

// isOpenAIPassthroughAllowedRequestHeader reports whether a lowercase header
// may pass through. Recognized timeout headers follow allowTimeoutHeaders
// independently of the general allowlist. Empty names are rejected; callers
// normalize header names before checking.
func isOpenAIPassthroughAllowedRequestHeader(lowerKey string, allowTimeoutHeaders bool) bool {
	if lowerKey == "" {
		return false
	}
	if isOpenAIPassthroughTimeoutHeader(lowerKey) {
		return allowTimeoutHeaders
	}
	return openaiPassthroughAllowedHeaders[lowerKey]
}

// isOpenAIPassthroughTimeoutHeader recognizes the supported lowercase client
// timeout header names.
func isOpenAIPassthroughTimeoutHeader(lowerKey string) bool {
	switch lowerKey {
	case "x-stainless-timeout", "x-stainless-read-timeout", "x-stainless-connect-timeout", "x-request-timeout", "request-timeout", "grpc-timeout":
		return true
	default:
		return false
	}
}

// BuildImageResponses prepares a worker-owned OAuth request with no inbound headers.
// Creative execution supplies the hosted image body and resolved token; the
// synthetic HTTP context retains only request construction state, never a client
// writer or client cookies. The standard builder still applies provider identity.
func (s *OpenAIRequests) BuildImageResponses(ctx context.Context, provider *gatewayprovider.ExecutionProvider, body []byte, token string) (*http.Request, error) {
	inbound, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", nil)
	if err != nil {
		return nil, err
	}
	c := &gin.Context{Request: inbound}
	ctx = openai.WithOpenAIImagesSelfBuiltRequest(ctx)
	req, err := s.Build(ctx, c, provider, body, token, true, "", false)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("OpenAI-Beta", "responses=experimental")
	return req, nil
}
