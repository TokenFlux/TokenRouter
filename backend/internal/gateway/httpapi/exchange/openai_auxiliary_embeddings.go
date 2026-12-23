package exchange

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	egressadapter "github.com/TokenFlux/TokenRouter/internal/egress/provider"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/health"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/transport"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	openaiprotocol "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_auxiliary_embeddings.go executes selected-provider Embeddings
// requests and returns usage with client, billing, and upstream model
// identities.
// Embedding requests can use a client alias while the selected provider
// requires a different model and protocol base. The payload uses the mapped,
// normalized model; completion data keeps the original client name, billing
// name, and upstream name separately. Batch content and other input fields
// remain in the bytes sent to the native executor.
//
// The native executor builds the POST, owns response cleanup, and parses usage.
// HTTP policy distinguishes invalid input from provider failures before
// applying configured health and retry decisions. Failover returns captured
// response evidence before output is committed, while terminal responses use
// filtered headers and bounded body reading. The outer media entry owns
// completion submission after this attempt returns.

// ForwardEmbeddings executes selected-provider embedding input and returns
// observed usage. It requires a model, protocol API key, and validated
// OpenAI-format base before sending. Native execution owns response cleanup and
// uses DetachUpstreamContext; caller-facing errors can be written before a
// returned execution failure.
//
// Provider mapping determines the wire model and billing identity while the
// returned Model retains the client's trimmed name. Invalid-input errors pass
// through before health policy. Classified provider failures return to the
// outer media loop with retry evidence while its client writer remains
// available.
func (s *InferenceExecutor) ForwardEmbeddings(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	defaultMappedModel string,
) (*gatewayexecution.Observation, error) {
	startTime := time.Now()

	originalModel := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	if originalModel == "" {
		gatewayhttp.WriteEmbeddingsError(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return nil, fmt.Errorf("missing model in request")
	}
	ctx = transport.WithClientModelIfAbsent(ctx, originalModel)

	billingModel := gatewayprovider.ExecutionModelPolicy(provider).ForwardModel(originalModel, defaultMappedModel)
	upstreamModel := gatewayprovider.ExecutionModelPolicy(provider).NormalizeOpenAI(billingModel)
	gatewayhttp.SetOpsUpstreamModel(c, upstreamModel)
	upstreamBody := body
	// Replace the wire model while retaining originalModel for client
	// attribution and billingModel for completion, so provider aliases do
	// not replace the client's identity.
	if upstreamModel != originalModel {
		upstreamBody = openaiprotocol.ReplaceModelInBody(body, upstreamModel)
	}

	logging.L().Debug("openai embeddings: forwarding",
		zap.Int64("provider_id", provider.Record.ID),
		zap.String("original_model", originalModel),
		zap.String("billing_model", billingModel),
		zap.String("upstream_model", upstreamModel),
	)

	apiKey := strings.TrimSpace(provider.View().GetOpenAIProtocolAPIKey())
	if apiKey == "" {
		return nil, fmt.Errorf("provider %d missing api_key", provider.Record.ID)
	}
	// A provider's Anthropic protocol base can end in /anthropic. Use its
	// OpenAI-format base so embeddings follows the corresponding compatible
	// API path rather than that suffix.
	baseURL := gatewayprovider.ExecutionProtocolTarget(provider).GetOpenAIFormatBaseURL()
	if baseURL == "" {
		baseURL = "https://api.openai.com"
	}
	validatedURL, err := s.Requests.ValidateBaseURL(baseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid base_url: %w", err)
	}
	targetURL := buildOpenAIEmbeddingsURL(validatedURL)

	proxyURL := ""
	if provider.Record.Proxy != nil {
		proxyURL = provider.Record.Proxy.URL()
	}
	forwardHeaders := make(http.Header)
	for key, values := range c.Request.Header {
		if AllowOpenAIRawChatHeader(strings.ToLower(key)) {
			forwardHeaders[key] = append([]string(nil), values...)
		}
	}
	target := &openai.EmbeddingsTarget{
		ProviderID: provider.Record.ID,

		Model: upstreamModel,

		URL: targetURL,

		Token: apiKey,

		ForwardHeaders: forwardHeaders,

		UserAgent: provider.View().GetOpenAIUserAgent(),

		ApplyHeaders: transport.BindExecutionHeadersWithModel(ctx, provider, upstreamModel),

		RequestContext: transport.DetachUpstreamContext,

		Enter: s.Enter,

		StartedAt: startTime,

		Do: func(request *http.Request) (*http.Response, error) {
			return s.Requests.Transport.Do(request, proxyURL, provider.Record.ID, provider.Record.Concurrency)
		},

		TransportError: func(err error) error {
			// Return client cancellation unwrapped before writing a 502 or Ops error
			// so outer Embeddings handling marks client disconnect instead.
			if errors.Is(err, context.Canceled) {
				return err
			}
			safeErr := logredact.SanitizeUpstreamQueries(err.Error())
			gatewayhttp.SetOpsUpstreamError(c, 0, safeErr, "")
			gatewayhttp.AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{
				Platform: provider.Record.Platform,

				ProviderID: provider.Record.ID,

				ProviderName: provider.Record.Name,

				UpstreamStatusCode: 0,

				Kind: "request_error",

				Message: safeErr,
			})
			gatewayhttp.WriteEmbeddingsError(c, http.StatusBadGateway, "upstream_error", "Upstream request failed")
			return fmt.Errorf("upstream request failed: %s", safeErr)
		},

		ReadErrorBody: s.Output.ReadErrorBody,

		HTTPError: func(resp *http.Response, respBody []byte) error {
			upstreamMsg := logredact.SanitizeUpstreamQueries(strings.TrimSpace(upstream.ExtractErrorMessage(respBody)))
			observe := func(kind string) {
				detail := ""
				if s.Output.Options.LogUpstreamErrorBody {
					limit := s.Output.Options.LogUpstreamErrorBodyMaxBytes
					if limit <= 0 {
						limit = 2048
					}
					detail = logredact.TruncateUTF8(string(respBody), limit)
				}
				gatewayhttp.AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{
					RuleBody: respBody,
					Platform: provider.Record.Platform, ProviderID: provider.Record.ID, ProviderName: provider.Record.Name,
					UpstreamStatusCode: resp.StatusCode, UpstreamRequestID: resp.Header.Get("x-request-id"),
					Kind: kind, Message: upstreamMsg, Detail: detail,
				}, telemetry.RequestAttemptFromResponse(resp))
			}
			deliver := func() {
				observe("http_error")
				gatewayhttp.SetOpsUpstreamError(c, resp.StatusCode, upstreamMsg, "")
				if status, kind, message, ok := gatewayhttp.ApplyErrorPassthroughRule(c, provider.Record.Platform, resp.StatusCode, respBody, resp.StatusCode, "upstream_error", "Upstream request failed"); ok {
					gatewayhttp.WriteEmbeddingsError(c, status, kind, message)
					return
				}
				gatewayhttp.WriteEmbeddingsUpstreamResponse(c, resp, respBody, s.Output.Headers)
			}
			if openai.IsOpenAIClientInvalidRequestError(resp.StatusCode, upstreamMsg, respBody) {
				deliver()
				return fmt.Errorf("upstream invalid request: %d", resp.StatusCode)
			}
			decision := s.Output.ApplyHTTPFailure(ctx, resp, provider, respBody, upstreamModel)
			if decision.ShouldReturnGenericError() {
				observe("http_error")
				gatewayhttp.WriteEmbeddingsError(c, http.StatusInternalServerError, "upstream_error", "Upstream gateway error")
				return fmt.Errorf("upstream error: %d (not in custom error codes)", resp.StatusCode)
			}
			failure := (health.OpenAIFailoverPolicy{Health: s.Output.Health}).ResponseFailure(provider, resp, respBody, upstreamMsg, decision)
			if failure == nil {
				deliver()
				return fmt.Errorf("upstream returned status %d", resp.StatusCode)
			}
			observe("failover")
			return failure
		},

		ReadBody: func(reader io.Reader) ([]byte, error) {
			return gatewayhttp.ReadUpstreamResponseBody(reader, s.Output.Options.ReadLimit, c, gatewayhttp.OpenAIResponseTooLarge)
		},

		ReadFailure: func(err error) error {
			if !errors.Is(err, httpclient.ErrResponseBodyTooLarge) {
				gatewayhttp.WriteEmbeddingsError(c, http.StatusBadGateway, "api_error", "Failed to read upstream response")
			}
			return fmt.Errorf("read upstream body: %w", err)
		},

		WriteHeaders: func(output, input http.Header) {
			egressadapter.WriteFilteredHeaders(output, input, s.Output.Headers)
		},
	}
	result, err := (openai.EmbeddingsExecutor{}).Execute(ctx, upstream.AttemptInput{
		Protocol:      protocol.ProtocolEmbeddings,
		Body:          upstreamBody,
		ResponseModel: originalModel,
		Target:        target,
	}, gatewayhttp.ResponseSink{Writer: c.Writer})
	if err != nil {
		return nil, err
	}
	return &gatewayexecution.Observation{
		UsageState:      result.UsageState,
		RequestAttempt:  result.RequestAttempt,
		RequestID:       result.RequestID,
		UpstreamHeaders: result.UpstreamHeaders,
		Usage: openaiprotocol.ForwardUsage{
			InputTokens:              result.Usage.InputTokens,
			ImageInputTokens:         result.ImageInputTokens,
			ImageCacheReadTokens:     result.ImageCacheReadTokens,
			OutputTokens:             result.Usage.OutputTokens,
			CacheReadInputTokens:     result.Usage.CacheReadInputTokens,
			CacheCreationInputTokens: result.Usage.CacheCreationInputTokens,
		},
		ModelIdentity: gatewayexecution.ModelIdentity{Model: originalModel, BillingModel: billingModel, UpstreamModel: upstreamModel},
		Stream:        false,
		Duration:      result.Duration,
	}, nil
}

// buildOpenAIEmbeddingsURL appends the embedding endpoint using
// OpenAI-compatible base-path handling.
func buildOpenAIEmbeddingsURL(base string) string {
	return httpclient.BuildOpenAIEndpointURL(base, "/v1/embeddings")
}
