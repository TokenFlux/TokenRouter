package exchange

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/gateway/inference"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewaycredentials "github.com/TokenFlux/TokenRouter/internal/gateway/provider/credentials"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/health"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/transport"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/pkg/querycache"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	openaiprotocol "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_auxiliary_search.go executes AlphaSearch through standalone search or
// PAT Responses requests and captures per-call usage.
// Standalone Alpha Search and PAT hosted search produce client search output
// through different upstream protocols. Provider mapping supplies the upstream
// model while the requested name remains available for completion. PAT
// credentials lacking account identity can acquire metadata before
// construction, and a failed durable write can leave request-local credentials
// updated.
//
// The native executor owns response resources and conversion. Error callbacks
// may install replay readers for health handling, so cleanup targets the
// original acquired body. Successful searches carry one per-call billing unit;
// handled HTTP errors return no completion result. API-key missing endpoints
// and other classified failures can switch providers before output, while the
// shared error resolver excludes authentication and endpoint-compatibility
// statuses from health side effects.

// chatgptCodexAlphaSearchURL and openAIPlatformAlphaSearchURL are default
// standalone search targets, selected by credential type before API-key base
// validation and incoming query handling.
const (
	// chatgptCodexAlphaSearchURL is the standalone Codex search target.
	chatgptCodexAlphaSearchURL = "https://chatgpt.com/backend-api/codex/alpha/search"
	// openAIPlatformAlphaSearchURL is the public API-key search target.
	openAIPlatformAlphaSearchURL = "https://api.openai.com/v1/alpha/search"
)

// InferenceExecutor runs standalone Alpha search and embeddings for an
// already selected provider. Only Alpha search reads PAT metadata and Codex usage.
type InferenceExecutor struct {
	Requests      *OpenAIRequests                     // shared outgoing request services
	Output        *OpenAIResponseOutput               // shared response and health adapters
	CodexUsage    *provideradapter.CodexUsageObserver // Codex quota-header observation service
	Authorization *providercore.OpenAIAuthorization   // PAT account-metadata discovery service
	// Enter optionally registers application work before the native
	// exchange. Successful admission returns cleanup that execution invokes
	// after original response-body closure.
	Enter func() (func(), error)
}

// ForwardAlphaSearch executes standalone search or the selected PAT's
// hosted-search path. It requires a service, Gin context, provider, and string
// model before preparing credential identity, provider mapping, sanitized
// input, and authentication metadata. Native execution owns the original
// upstream body throughout HTTP handling.
//
// PAT providers use Responses web_search; other supported credentials use Alpha
// Search. Success returns one WebSearchCalls unit for outer completion billing.
// A handled upstream error can return nil result and nil error, so callers use
// result availability to decide whether to record a search charge.
func (s *InferenceExecutor) ForwardAlphaSearch(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult,
) (*gatewayexecution.Observation, error) {
	if s == nil || c == nil || provider == nil {
		return nil, fmt.Errorf("service, context, and provider are required")
	}
	// DeepSeek API-key providers execute Codex Alpha Search directly without
	// Codex identity headers, OpenAI model normalization, or PAT conversion.
	if provider.Record.Platform == capability.PlatformDeepseek {
		return s.forwardDeepSeekAlphaSearch(ctx, c, provider, body, tlsRouterMatch...)
	}
	gatewayhttp.PrepareCodexIdentity(c, provider)
	modelResult := gjson.GetBytes(body, "model")
	requestedModel := strings.TrimSpace(modelResult.String())
	if modelResult.Type != gjson.String || requestedModel == "" {
		return nil, fmt.Errorf("model is required")
	}
	ctx = transport.WithClientModelIfAbsent(ctx, requestedModel)

	upstreamModel := gatewayprovider.ExecutionModelPolicy(provider).NormalizeOpenAI(gatewayprovider.ExecutionModelPolicy(provider).Mapped(requestedModel))
	if upstreamModel != "" && upstreamModel != requestedModel {
		body = openaiprotocol.ReplaceModelInBody(body, upstreamModel)
	}
	sanitizedBody, err := openai.SanitizeOpenAIAlphaSearchBody(body)
	if err != nil {
		return nil, fmt.Errorf("sanitize alpha search request body: %w", err)
	}
	body = sanitizedBody

	token, _, err := s.Requests.Credentials.Resolve(ctx, gatewayprovider.ExecutionRecord(provider))
	if err != nil {
		return nil, err
	}

	proxyURL := ""
	if provider.Record.ProxyID != nil && provider.Record.Proxy != nil {
		proxyURL = provider.Record.Proxy.URL()
	}
	if err := s.ensureOpenAIAlphaSearchAuthMetadata(ctx, provider, token, proxyURL); err != nil {
		return nil, err
	}
	gatewayhttp.SetOpsUpstreamModel(c, upstreamModel)

	// PAT credentials select hosted web_search through the Responses
	// builder, which converts alpha input and maps the successful Responses
	// events back to search JSON.
	if provider.View().IsOpenAIPersonalAccessToken() {
		return s.forwardAlphaSearchViaResponsesWebSearch(ctx, c, provider, body, token, proxyURL, requestedModel, upstreamModel, tlsRouterMatch...)
	}

	req, err := s.buildOpenAIAlphaSearchRequest(ctx, c, provider, body, token, tlsRouterMatch...)
	if err != nil {
		return nil, err
	}

	target := &openai.AlphaSearchTarget{
		ProviderID: provider.Record.ID, Request: req, ResponsesFallback: false, Model: upstreamModel, Enter: s.Enter,
		Do: func(request *http.Request) (*http.Response, error) {
			return s.Requests.Transport.DoWithTLS(request, proxyURL, provider.Record.ID, provider.Record.Concurrency, s.Requests.TLSProfile(provider, tlsRouterMatch...))
		},
		Latency: func(duration time.Duration) {
			gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsUpstreamLatencyMsKey, duration.Milliseconds())
		},
		TransportError: func(err error) error { return s.Requests.Failure.Handle(ctx, c, provider, err, true) },
		ReadBody: func(reader io.Reader) ([]byte, error) {
			return gatewayhttp.ReadUpstreamResponseBody(reader, s.Output.Options.ReadLimit, c, gatewayhttp.OpenAIResponseTooLarge)
		},
		HTTPError: func(resp *http.Response, body []byte) error {
			return s.alphaRejection(ctx, c, provider, requestedModel, resp, body, isOpenAIAlphaSearchEndpointUnsupported(provider, resp.StatusCode))
		},
		UpdateQuota: func(headers http.Header) {
			s.CodexUsage.Headers(ctx, provider.Record.ID, headers)
		},
		Headers: func(dst, src http.Header) {
			WriteOpenAIPassthroughResponseHeaders(dst, src, s.Output.Headers)
		},
	}
	result, err := (openai.AlphaSearchExecutor{}).Execute(ctx, upstream.AttemptInput{Protocol: protocol.ProtocolAlphaSearch, ResponseModel: requestedModel, Target: target}, gatewayhttp.ResponseSink{Writer: c.Writer})
	if err != nil {
		return nil, err
	}
	// A handled upstream error may already have been forwarded. Without a
	// successful search count, return no completion result for the outer
	// per-call billing entry.
	if result.SearchCount == 0 {
		return nil, nil
	}
	output := &gatewayexecution.Observation{
		RequestAttempt:  result.RequestAttempt,
		RequestID:       result.RequestID,
		UpstreamHeaders: result.UpstreamHeaders,
		ModelIdentity:   gatewayexecution.ModelIdentity{Model: requestedModel, UpstreamModel: upstreamModel},
		Duration:        result.Duration,
		ToolResult:      gatewayexecution.ToolResult{WebSearchCalls: 1},
	}
	return output, nil
}

// forwardDeepSeekAlphaSearch forwards a Codex Alpha Search request to a
// selected DeepSeek API-key provider, bills successful sub-operations under
// DeepSeek Search/Fetch counters, and applies DeepSeek tool error policy.
func (s *InferenceExecutor) forwardDeepSeekAlphaSearch(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult,
) (*gatewayexecution.Observation, error) {
	modelResult := gjson.GetBytes(body, "model")
	requestedModel := strings.TrimSpace(modelResult.String())
	if modelResult.Type != gjson.String || requestedModel == "" {
		return nil, fmt.Errorf("model is required")
	}
	ctx = transport.WithClientModelIfAbsent(ctx, requestedModel)
	upstreamModel := gatewayprovider.ExecutionModelPolicy(provider).Mapped(requestedModel)
	if upstreamModel != "" && upstreamModel != requestedModel {
		body = openaiprotocol.ReplaceModelInBody(body, upstreamModel)
	}
	sanitizedBody, err := openai.SanitizeOpenAIAlphaSearchBody(body)
	if err != nil {
		return nil, fmt.Errorf("sanitize alpha search request body: %w", err)
	}
	body = sanitizedBody
	token, _, err := s.Requests.Credentials.Resolve(ctx, gatewayprovider.ExecutionRecord(provider))
	if err != nil {
		return nil, err
	}
	baseURL := (providercore.ProtocolTarget{Record: provider.View(), Protocol: protocol.ProtocolAlphaSearch}).BaseURL()
	validatedURL, err := s.Requests.ValidateBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	targetURL := deepseek.AlphaSearchEndpointURL(validatedURL)
	gatewayhttp.SetOpsUpstreamModel(c, upstreamModel)
	gatewayhttp.SetActualUpstreamEndpoint(c, gatewayhttp.EndpointAlphaSearch)

	proxyURL := ""
	if provider.Record.ProxyID != nil && provider.Record.Proxy != nil {
		proxyURL = provider.Record.Proxy.URL()
	}
	target := &deepseek.ToolTarget{
		ProviderID: provider.Record.ID,
		URL:        targetURL,
		Token:      token,
		ReadLimit:  s.Output.Options.ReadLimit,
		Enter:      s.Enter,
		ApplyHeaders: func(h http.Header) {
			transport.ApplyExecutionHeadersWithModel(ctx, provider, upstreamModel, h)
			transport.FinalizeRequestHeaders(provider, targetURL, ClientHeaderReader(c), h)
		},
		Do: func(req *http.Request) (*http.Response, error) {
			return s.Requests.Transport.DoWithTLS(req, proxyURL, provider.Record.ID, provider.Record.Concurrency, s.Requests.TLSProfile(provider, tlsRouterMatch...))
		},
		WriteHeaders: func(dst, src http.Header) {
			WriteOpenAIPassthroughResponseHeaders(dst, src, s.Output.Headers)
		},
	}

	result, err := (deepseek.AlphaSearchExecutor{}).Execute(ctx, target, body, requestedModel, upstreamModel, gatewayhttp.ResponseSink{Writer: c.Writer})
	gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsUpstreamLatencyMsKey, result.Duration.Milliseconds())
	if result.Served {
		return &gatewayexecution.Observation{
			RequestAttempt:   result.RequestAttempt,
			RequestID:        result.RequestID,
			UpstreamHeaders:  result.UpstreamHeaders,
			ResponseHeaders:  result.UpstreamHeaders.Clone(),
			ModelIdentity:    gatewayexecution.ModelIdentity{Model: requestedModel, UpstreamModel: upstreamModel},
			UpstreamEndpoint: gatewayhttp.EndpointAlphaSearch,
			Duration:         result.Duration,
			ToolResult:       gatewayexecution.ToolResult{DeepSeekSearchCalls: result.SearchCount, DeepSeekFetchCalls: result.FetchCount, DeepSeekToolStandalone: true},
		}, nil
	}
	if failure, ok := errors.AsType[*deepseek.HTTPError](err); ok {
		gatewayhttp.AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{
			RuleBody:           failure.Body,
			Platform:           provider.Record.Platform,
			ProviderID:         provider.Record.ID,
			ProviderName:       provider.Record.Name,
			UpstreamStatusCode: failure.Status,
			UpstreamRequestID:  failure.Header.Get("x-request-id"),
			Kind:               "upstream_error",
			Message:            failure.Error(),
		})
		decision := deepseek.ClassifyToolHTTPError(failure.Status)
		shouldDisable := false
		if decision.RecordHealth {
			resp := &http.Response{
				StatusCode: failure.Status,
				Header:     failure.Header,
				Body:       io.NopCloser(bytes.NewReader(failure.Body)),
			}
			shouldDisable = s.Output.ApplyHTTPFailure(ctx, resp, provider, failure.Body, openAIAlphaSearchSchedulingModel(provider, requestedModel)).StopScheduling
		}
		if decision.Failover {
			retryable := !shouldDisable &&
				!decision.BalanceCooldown &&
				provider.View().IsPoolMode() &&
				provider.View().IsPoolModeRetryableStatus(failure.Status)
			return nil, &failover.UpstreamFailoverError{
				Platform:                provider.Record.Platform,
				StatusCode:              failure.Status,
				ResponseBody:            failure.Body,
				ResponseHeaders:         failure.Header.Clone(),
				RetryableOnSameProvider: retryable,
			}
		}
		// Terminal client/target errors pass through directly without billing or failover.
		if !c.Writer.Written() {
			WriteOpenAIPassthroughResponseHeaders(c.Writer.Header(), failure.Header, s.Output.Headers)
			if status, kind, message, matched := gatewayhttp.ApplyErrorPassthroughRule(c, provider.Record.Platform, failure.Status, failure.Body, failure.Status, "upstream_error", "Upstream request failed"); matched {
				c.Header("Content-Type", "application/json; charset=utf-8")
				c.Writer.Header().Del("Content-Encoding")
				gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, status, kind, message)
			} else {
				contentType := failure.Header.Get("Content-Type")
				if contentType == "" {
					contentType = "application/json"
				}
				c.Data(failure.Status, contentType, failure.Body)
			}
		}
		return nil, nil
	}
	if result.FailureClass == "transport" {
		return nil, s.Requests.Failure.Handle(ctx, c, provider, err, true)
	}
	return nil, err
}

// forwardAlphaSearchViaResponsesWebSearch executes a PAT search through
// Responses web_search. The supplied alpha input becomes hosted-search input
// sent to Codex. Empty upstream model uses the requested name; successful
// conversion returns one search-call unit and Responses endpoint/header
// metadata for outer completion.
//
// HTTP failures follow the shared search recovery rules. Native execution
// closes its original response body even when error handling installs a replay
// reader. Handled responses with no successful search return nil result,
// leaving completion eligibility to the outer media caller.
func (s *InferenceExecutor) forwardAlphaSearchViaResponsesWebSearch(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	alphaBody []byte,
	token string,
	proxyURL string,
	requestedModel string,
	upstreamModel string,
	tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult,
) (*gatewayexecution.Observation, error) {
	if upstreamModel == "" {
		upstreamModel = requestedModel
	}
	responsesBody, err := openai.BuildOpenAIAlphaSearchResponsesWebSearchBody(alphaBody, upstreamModel)
	if err != nil {
		return nil, err
	}
	req, err := s.buildOpenAIAlphaSearchResponsesWebSearchRequest(ctx, c, provider, alphaBody, responsesBody, token, tlsRouterMatch...)
	if err != nil {
		return nil, err
	}
	gatewayhttp.SetActualOpenAIUpstreamEndpoint(c, "/v1/responses")

	target := &openai.AlphaSearchTarget{
		ProviderID: provider.Record.ID, Request: req, ResponsesFallback: true, Model: upstreamModel, Enter: s.Enter,
		Do: func(request *http.Request) (*http.Response, error) {
			return s.Requests.Transport.DoWithTLS(request, proxyURL, provider.Record.ID, provider.Record.Concurrency, s.Requests.TLSProfile(provider, tlsRouterMatch...))
		},
		Latency: func(duration time.Duration) {
			gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsUpstreamLatencyMsKey, duration.Milliseconds())
		},
		TransportError: func(err error) error { return s.Requests.Failure.Handle(ctx, c, provider, err, true) },
		ReadBody: func(reader io.Reader) ([]byte, error) {
			return gatewayhttp.ReadUpstreamResponseBody(reader, s.Output.Options.ReadLimit, c, gatewayhttp.OpenAIResponseTooLarge)
		},
		HTTPError: func(resp *http.Response, body []byte) error {
			return s.alphaRejection(ctx, c, provider, requestedModel, resp, body, false)
		},
		UpdateQuota: func(headers http.Header) {
			s.CodexUsage.Headers(ctx, provider.Record.ID, headers)
		},
		Headers: func(dst, src http.Header) {
			WriteOpenAIPassthroughResponseHeaders(dst, src, s.Output.Headers)
		},
	}
	result, err := (openai.AlphaSearchExecutor{}).Execute(ctx, upstream.AttemptInput{Protocol: protocol.ProtocolAlphaSearch, ResponseModel: requestedModel, Target: target}, gatewayhttp.ResponseSink{Writer: c.Writer})
	if err != nil {
		return nil, err
	}
	// A handled upstream error may already have been forwarded. Without a
	// successful search count, return no completion result for the outer
	// per-call billing entry.
	if result.SearchCount == 0 {
		return nil, nil
	}
	output := &gatewayexecution.Observation{
		RequestAttempt:  result.RequestAttempt,
		RequestID:       result.RequestID,
		UpstreamHeaders: result.UpstreamHeaders,
		ModelIdentity:   gatewayexecution.ModelIdentity{Model: requestedModel, UpstreamModel: upstreamModel},
		Duration:        result.Duration,
		ToolResult:      gatewayexecution.ToolResult{WebSearchCalls: 1},
	}
	output.UpstreamEndpoint = "/v1/responses"
	output.ResponseHeaders = result.UpstreamHeaders.Clone()
	return output, nil
}

// alphaRejection shares health and presentation between native and hosted
// search. The executor relays original bytes only if no rule took ownership.
func (s *InferenceExecutor) alphaRejection(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider, model string, resp *http.Response, body []byte, unsupported bool) error {
	status := resp.StatusCode
	message := logredact.SanitizeUpstreamQueries(strings.TrimSpace(upstream.ExtractErrorMessage(body)))
	gatewayhttp.SetOpsUpstreamError(c, status, message, "")
	if health.ShouldFailoverOpenAIResponse(status, message, body) || unsupported {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		disabled := false
		if inference.AlphaProviderErrorSideEffects(status) {
			disabled = s.Output.ApplyHTTPFailure(ctx, resp, provider, body, openAIAlphaSearchSchedulingModel(provider, model)).StopScheduling
		}
		retry := !disabled && provider.View().IsPoolMode() && provider.View().IsPoolModeRetryableStatus(status)
		// Ordinary search errors classify using response headers without
		// retaining them in the failure shared with the next attempt.
		var retained http.Header
		if (provider.View().IsOpenAIOAuthLike() && status == http.StatusTooManyRequests) || health.IsOpenAIHTTPUpstreamAccessStateError(status, message, body) {
			retained = resp.Header
		}
		policy := health.OpenAIFailoverPolicy{Health: s.Output.Health}
		return policy.NewProviderFailureWithClassificationHeaders(provider, status, retained, resp.Header, body, message, disabled, retry)
	}
	if code, kind, msg, matched := gatewayhttp.ApplyErrorPassthroughRule(c, provider.Record.Platform, status, body, status, "upstream_error", "Upstream request failed"); matched {
		gatewayhttp.MarkResponseCommitted(c)
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, code, kind, msg)
		return fmt.Errorf("alpha search upstream rejection: %d", status)
	}
	return nil
}

// openAIAlphaSearchSchedulingModel returns the provider's canonical model for
// search health feedback.
func openAIAlphaSearchSchedulingModel(provider *gatewayprovider.ExecutionProvider, requestedModel string) string {
	return gatewayprovider.ExecutionModelPolicy(provider).CanonicalSchedulingModel(requestedModel)
}

// buildOpenAIAlphaSearchResponsesWebSearchRequest constructs a Codex
// hosted-search POST. It binds current identity and passthrough user-agent
// callbacks, optional inbound query/header readers, and delegates session
// metadata and capability filtering to the selected upstream request builder.
func (s *InferenceExecutor) buildOpenAIAlphaSearchResponsesWebSearchRequest(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider, alphaBody []byte, body []byte, token string, tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult) (*http.Request, error) {
	targetURL := ChatgptCodexURL
	wireModel, _ := readOpenAIRoutingBodyFields(body)
	options := s.Requests.responseOptions(ctx, c, provider, token, targetURL, wireModel, true, "http", tlsRouterMatch...)
	options.ApplyUserAgent = func(req *http.Request) { s.Requests.ApplyUserAgent(ctx, c, provider, req, true, tlsRouterMatch...) }
	return openai.BuildAlphaSearchResponsesRequest(ctx, alphaBody, body, openai.AlphaSearchRequestOptions{
		ResponsesRequestOptions: options,
		Query: func() url.Values {
			if c == nil || c.Request == nil || c.Request.URL == nil {
				return nil
			}
			return c.Request.URL.Query()
		},
		OAuth:         func() bool { return provider.Record.Type == capability.ProviderTypeOAuth },
		InboundHeader: func(key string) string { return openAIAlphaSearchInboundHeader(c, key) },
		IdentityWithKey: func(headers http.Header, key int64) {
			openai.ApplyCodexProviderIdentityHeaders(headers, provideradapter.CodexIdentityNamespace(gatewayhttp.CodexIdentityRecord(c, provider.View())), key)
		},
		ResponsesLiteHeader: gatewayimage.ResponsesLiteHeaderKey,
	})
}

// buildOpenAIAlphaSearchRequest constructs the selected provider's standalone
// search POST. Target validation precedes construction. The upstream builder
// receives inbound query and trimmed header values, OAuth eligibility, and the
// current provider's identity callbacks.
func (s *InferenceExecutor) buildOpenAIAlphaSearchRequest(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	token string,
	tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult,
) (*http.Request, error) {
	targetURL, err := s.openAIAlphaSearchURL(provider)
	if err != nil {
		return nil, err
	}
	wireModel, _ := readOpenAIRoutingBodyFields(body)
	options := s.Requests.responseOptions(ctx, c, provider, token, targetURL, wireModel, true, "http", tlsRouterMatch...)
	options.ApplyUserAgent = func(req *http.Request) { s.Requests.ApplyUserAgent(ctx, c, provider, req, true, tlsRouterMatch...) }
	return openai.BuildAlphaSearchRequest(ctx, body, openai.AlphaSearchRequestOptions{
		ResponsesRequestOptions: options,
		Query: func() url.Values {
			if c == nil || c.Request == nil || c.Request.URL == nil {
				return nil
			}
			return c.Request.URL.Query()
		},
		OAuth:         func() bool { return provider.Record.Type == capability.ProviderTypeOAuth },
		InboundHeader: func(key string) string { return openAIAlphaSearchInboundHeader(c, key) },
		IdentityWithKey: func(headers http.Header, key int64) {
			openai.ApplyCodexProviderIdentityHeaders(headers, provideradapter.CodexIdentityNamespace(gatewayhttp.CodexIdentityRecord(c, provider.View())), key)
		},
		ResponsesLiteHeader: gatewayimage.ResponsesLiteHeaderKey,
	})
}

// openAIAlphaSearchInboundHeader returns a trimmed inbound value for search
// construction. A nil context returns empty text, allowing the upstream request
// builder to select its normal metadata defaults for that request.
func openAIAlphaSearchInboundHeader(c *gin.Context, key string) string {
	if c == nil {
		return ""
	}
	return strings.TrimSpace(c.GetHeader(key))
}

// ensureOpenAIAlphaSearchAuthMetadata fills missing account identity for
// selected PAT credentials. Absent authorization capability or existing account
// metadata skips lookup. Callers hold exclusive execution-record access; local
// credentials are applied before optional storage, and storage errors can leave
// that local update visible.
func (s *InferenceExecutor) ensureOpenAIAlphaSearchAuthMetadata(ctx context.Context, provider *gatewayprovider.ExecutionProvider, token string, proxyURL string) error {
	if s == nil || provider == nil || !provider.View().IsOpenAIPersonalAccessToken() {
		return nil
	}
	if strings.TrimSpace(provider.View().GetChatGPTAccountID()) != "" {
		return nil
	}
	oauthService := s.Authorization
	if oauthService == nil {
		return nil
	}
	// Request-visible metadata is applied before optional persistence.
	// Shallow credential copies separate top-level maps while retaining
	// shared nested values from existing configuration.
	ports := providercore.OpenAIAlphaMetadataPorts{
		Apply: func(credentials map[string]any) { provider.Record.Credentials = querycache.ShallowMap(credentials) },
	}
	if s.Requests.Providers != nil {
		ports.Persist = func(ctx context.Context, credentials map[string]any) error {
			return gatewaycredentials.PersistExecutionCredentials(ctx, s.Requests.Providers, provider, credentials)
		}
	}
	return oauthService.EnsureAlphaSearchMetadata(ctx, gatewayprovider.ExecutionRecord(provider), token, proxyURL, ports)
}

// isOpenAIAlphaSearchEndpointUnsupported reports API-key search endpoint
// compatibility failures. The shared predicate checks absent-endpoint statuses
// for API-key targets; OAuth and missing providers do not select this
// endpoint-recovery rule.
func isOpenAIAlphaSearchEndpointUnsupported(provider *gatewayprovider.ExecutionProvider, statusCode int) bool {
	return inference.AlphaEndpointUnsupported(provider != nil && provider.Record.Type == capability.ProviderTypeAPIKey, statusCode)
}

// openAIAlphaSearchURL selects a standalone target for supported credential
// types. OAuth and setup tokens use Codex; API keys use the public default or a
// validated protocol base. Missing providers and unsupported types return
// errors.
func (s *InferenceExecutor) openAIAlphaSearchURL(provider *gatewayprovider.ExecutionProvider) (string, error) {
	if provider == nil {
		return "", fmt.Errorf("provider is required")
	}
	switch provider.Record.Type {
	case capability.ProviderTypeOAuth, capability.ProviderTypeSetupToken:
		return chatgptCodexAlphaSearchURL, nil
	case capability.ProviderTypeAPIKey:
		baseURL := gatewayprovider.ExecutionProtocolTarget(provider).BaseURL()
		if baseURL == "" {
			return openAIPlatformAlphaSearchURL, nil
		}
		validatedURL, err := s.Requests.ValidateBaseURL(baseURL)
		if err != nil {
			return "", err
		}
		return httpclient.BuildOpenAIEndpointURL(validatedURL, "/v1/alpha/search"), nil
	default:
		return "", fmt.Errorf("unsupported OpenAI provider type: %s", provider.Record.Type)
	}
}
