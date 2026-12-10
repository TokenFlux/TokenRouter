package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	protocolforward "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/messageforward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/tokenestimate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// gemini_count_tokens.go executes Gemini :countTokens requests when routing
// selects a non-Gemini upstream protocol, returning Google {"totalTokens": N}
// responses or Google error envelopes without billing completion.
// Gemini SDKs send either {"generateContentRequest": {...}} or a direct
// GenerateContent JSON object to :countTokens. UnwrapGeminiCountTokensBody
// normalizes both forms once before platform dispatch so upstream converters
// and local estimators receive clean Gemini wire objects without synthetic
// model members.
//
// Platform behavior aligns with /v1/messages/count_tokens: Qoder and AWS
// Bedrock return handled HTTP 404 NOT_FOUND responses, Grok and non-OpenAI
// compatible providers estimate tokens locally via tokenestimate.Gemini, OpenAI
// queries /v1/responses/input_tokens with an OAuth scope local-estimate
// fallback, and non-Bedrock Anthropic converts to Messages and reuses the
// shared Messages counting runtime.

// geminiMessagesCountBoundary adapts messageforward.Runtime.Count output from
// Anthropic {"input_tokens": N} and Anthropic error shapes into Google
// {"totalTokens": N} and Google error envelopes.
type geminiMessagesCountBoundary struct {
	*MessageForwardBoundary // shared request headers, filters, and Ops hooks
}

// geminiOpenAICountSink translates openai.CountInputTokens compatibility JSON
// ({"input_tokens": N}) into Google {"totalTokens": N} responses on c.
type geminiOpenAICountSink struct {
	c      *gin.Context // active client Gin response context
	status int          // status recorded from Begin
}

// ForwardConvertedGeminiCountTokens executes a Gemini :countTokens request on a
// selected provider whose resolved route protocol is not native Gemini
// GenerateContent. Handled 404 unsupported outcomes and OAuth local-estimate
// fallbacks write Google responses and return nil, while upstream failover
// candidates return *protocolforward.UpstreamFailoverError unwritten so the
// outer Gemini attempt loop can switch providers.
func ForwardConvertedGeminiCountTokens(
	ctx context.Context,
	c *gin.Context,
	target *gatewayadapter.ExecutionProvider,
	body []byte,
	clientModel, mappedModel string,
	messages *MessagesExecutor,
	auxiliary *OpenAIAuxiliary,
) error {
	if target == nil {
		WriteGoogleError(c, http.StatusServiceUnavailable, "Token count target is unavailable")
		return errors.New("gemini countTokens target is unavailable")
	}

	effectiveModel := strings.TrimSpace(mappedModel)
	if effectiveModel == "" {
		effectiveModel = strings.TrimSpace(clientModel)
	}
	if effectiveModel == "" {
		WriteGoogleError(c, http.StatusBadRequest, "Invalid model in URL")
		return errors.New("gemini countTokens model is required")
	}

	unwrappedBody, err := tokenestimate.UnwrapGeminiCountTokensBody(body)
	if err != nil {
		WriteGoogleError(c, http.StatusBadRequest, "Failed to parse request body")
		return err
	}

	platform := target.Record.Platform
	switch {
	case platform == capability.PlatformQoder || target.View().IsBedrock():
		WriteGoogleError(c, http.StatusNotFound, "countTokens endpoint is not supported for this provider")
		return nil

	case platform == capability.PlatformGrok || (target.View().IsOpenAICompatible() && !target.View().IsOpenAI()):
		estimated, estErr := tokenestimate.Gemini(unwrappedBody, effectiveModel)
		if estErr != nil {
			WriteGoogleError(c, http.StatusBadRequest, "Failed to parse request body")
			return estErr
		}
		c.JSON(http.StatusOK, gin.H{"totalTokens": estimated})
		return nil

	case target.View().IsOpenAI():
		if auxiliary != nil {
			return forwardGeminiCountViaOpenAI(ctx, c, target, unwrappedBody, clientModel, effectiveModel, auxiliary)
		}

	case platform == capability.PlatformAnthropic:
		if messages != nil && messages.runtime != nil {
			return forwardGeminiCountViaAnthropic(ctx, c, target, unwrappedBody, effectiveModel, messages, auxiliary)
		}
	}

	WriteGoogleError(c, http.StatusServiceUnavailable, "Token count service is unavailable")
	return errors.New("gemini countTokens executor is unavailable")
}

// forwardGeminiCountViaOpenAI converts unwrappedBody into a projected OpenAI
// /v1/responses/input_tokens request, executes CountInputTokens, and translates
// successful counts or OAuth scope fallbacks into {"totalTokens": N}.
func forwardGeminiCountViaOpenAI(
	ctx context.Context,
	c *gin.Context,
	target *gatewayadapter.ExecutionProvider,
	unwrappedBody []byte,
	clientModel, effectiveModel string,
	auxiliary *OpenAIAuxiliary,
) error {
	var attrService *routing.ModelAttributeService
	if auxiliary.Requests != nil && auxiliary.Requests.Readers != nil {
		attrService = auxiliary.Requests.Readers.Attributes
	}
	origModel := strings.TrimSpace(clientModel)
	if origModel == "" {
		origModel = effectiveModel
	}
	prepared, err := gatewayadapter.PrepareGeminiInputTokensWithAttributes(
		ctx,
		unwrappedBody,
		origModel,
		target,
		effectiveModel,
		attrService,
	)
	if err != nil {
		WriteGoogleError(c, http.StatusBadRequest, "Failed to parse request body")
		return err
	}

	upstreamBody, err := prepared.MarshalBody()
	if err != nil {
		WriteGoogleError(c, http.StatusInternalServerError, "Failed to build request")
		return fmt.Errorf("marshal openai input_tokens body: %w", err)
	}

	if auxiliary.Requests == nil || auxiliary.Requests.Credentials == nil || auxiliary.Requests.Transport == nil {
		WriteGoogleError(c, http.StatusServiceUnavailable, "Token count service is unavailable")
		return errors.New("openai auxiliary count dependencies are unavailable")
	}
	token, _, err := auxiliary.Requests.Credentials.Resolve(ctx, gatewayadapter.ExecutionRecord(target))
	if err != nil {
		WriteGoogleError(c, http.StatusBadGateway, "Failed to get access token")
		return fmt.Errorf("get access token: %w", err)
	}

	ctx = gatewayadapter.WithClientModelIfAbsent(ctx, prepared.OriginalModel)
	upstreamReq, err := auxiliary.buildInputTokensUpstreamRequest(ctx, c, target, upstreamBody, token)
	if err != nil {
		WriteGoogleError(c, http.StatusInternalServerError, "Failed to build request")
		return fmt.Errorf("build input_tokens request: %w", err)
	}

	proxyURL := ""
	if target.Record.Proxy != nil {
		proxyURL = target.Record.Proxy.URL()
	}
	return openai.CountInputTokens(upstreamReq, openai.InputTokensOptions{
		Enter: auxiliary.Enter,
		Do: func(req *http.Request) (*http.Response, error) {
			return auxiliary.Requests.Transport.Do(req, proxyURL, target.Record.ID, target.Record.Concurrency)
		},
		TransportError: func(err error) error {
			// Preserve raw client cancellation so outer attempt handling marks 499
			// instead of recording an upstream 502 error.
			if errors.Is(err, context.Canceled) {
				return err
			}
			safeErr := logredact.SanitizeUpstreamQueries(err.Error())
			SetOpsUpstreamError(c, 0, safeErr, "")
			AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{
				Platform:           target.Record.Platform,
				ProviderID:         target.Record.ID,
				ProviderName:       target.Record.Name,
				UpstreamStatusCode: 0,
				Kind:               "request_error",
				Message:            safeErr,
			})
			WriteGoogleError(c, http.StatusBadGateway, "Upstream request failed")
			return fmt.Errorf("openai input_tokens upstream request failed: %s", safeErr)
		},
		HTTPError: func(resp *http.Response, respBody []byte) error {
			upstreamMsg := logredact.SanitizeUpstreamQueries(strings.TrimSpace(upstream.ExtractErrorMessage(respBody)))
			// OAuth Codex tokens lacking responses input_tokens scope fall back to
			// local estimation before provider health can penalize the account.
			if target.Record.Type == capability.ProviderTypeOAuth && isOpenAIOAuthInputTokensUnsupported(resp.StatusCode, respBody) {
				writeGeminiOpenAIOAuthInputTokensFallback(c, target, prepared, resp.StatusCode)
				return nil
			}
			if isOpenAIInputTokensUnsupported(resp.StatusCode, respBody) {
				WriteGoogleError(c, http.StatusNotFound, "Token counting is not supported by upstream")
				return nil
			}
			var health *provideradapter.OpenAIResponseHealth
			var logBody bool
			var logMaxBytes int
			if auxiliary.Output != nil {
				health = auxiliary.Output.Health
				logBody = auxiliary.Output.Options.LogUpstreamErrorBody
				logMaxBytes = auxiliary.Output.Options.LogUpstreamErrorBodyMaxBytes
			}
			decision := gatewayadapter.ApplyOpenAIResponseHealth(ctx, health, target, resp.StatusCode, resp.Header, respBody, false, prepared.UpstreamModel)
			if decision.ShouldReturnGenericError() {
				WriteGoogleError(c, http.StatusInternalServerError, "Upstream gateway error")
				return fmt.Errorf("input_tokens upstream error: %d (not in custom error codes)", resp.StatusCode)
			}
			defaultFailover := gatewayadapter.ShouldFailoverOpenAIResponse(resp.StatusCode, upstreamMsg, respBody)
			if decision.ShouldFailover(gatewayadapter.ExecutionErrorPolicy(target), resp.StatusCode, defaultFailover) {
				return &protocolforward.UpstreamFailoverError{
					StatusCode:              resp.StatusCode,
					ResponseBody:            respBody,
					ResponseHeaders:         resp.Header.Clone(),
					RetryableOnSameProvider: decision.RetryableOnSameProvider(gatewayadapter.ExecutionErrorPolicy(target), resp.StatusCode),
				}
			}

			upstreamDetail := ""
			if logBody {
				if logMaxBytes <= 0 {
					logMaxBytes = 2048
				}
				upstreamDetail = logredact.TruncateUTF8(string(respBody), logMaxBytes)
			}
			SetOpsUpstreamError(c, resp.StatusCode, upstreamMsg, upstreamDetail)
			AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{
				Platform:           target.Record.Platform,
				ProviderID:         target.Record.ID,
				ProviderName:       target.Record.Name,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  resp.Header.Get("x-request-id"),
				Kind:               "request_error",
				Message:            upstreamMsg,
				Detail:             upstreamDetail,
			})

			errMsg := "Upstream request failed"
			switch resp.StatusCode {
			case http.StatusTooManyRequests:
				errMsg = "Rate limit exceeded"
			case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 529:
				errMsg = "Upstream service temporarily unavailable"
			}
			WriteGoogleError(c, resp.StatusCode, errMsg)
			if upstreamMsg == "" {
				return fmt.Errorf("input_tokens upstream error: %d", resp.StatusCode)
			}
			return fmt.Errorf("input_tokens upstream error: %d message=%s", resp.StatusCode, upstreamMsg)
		},
		WriteError: func(status int, _, message string) {
			WriteGoogleError(c, status, message)
		},
	}, &geminiOpenAICountSink{c: c})
}

// writeGeminiOpenAIOAuthInputTokensFallback computes a local token estimate
// from prepared after an OpenAI OAuth scope or endpoint rejection and writes
// HTTP 200 {"totalTokens": N}.
func writeGeminiOpenAIOAuthInputTokensFallback(
	c *gin.Context,
	provider *gatewayadapter.ExecutionProvider,
	prepared *gatewayadapter.InputTokensPrepared,
	statusCode int,
) {
	estimated := openAIInputTokensFallbackMinimum
	if got, err := prepared.EstimateLocal(); err == nil {
		if got > 0 {
			estimated = got
		}
		logging.L().Info("gemini countTokens: openai oauth fallback to local tiktoken estimate",
			zap.Int64("provider_id", provider.Record.ID),
			zap.Int("upstream_status", statusCode),
			zap.Int("estimated_total_tokens", estimated),
			zap.String("upstream_model", prepared.UpstreamModel),
		)
	} else {
		logging.L().Warn("gemini countTokens: openai oauth local tiktoken fallback failed, using minimum estimate",
			zap.Int64("provider_id", provider.Record.ID),
			zap.Int("upstream_status", statusCode),
			zap.Int("estimated_total_tokens", estimated),
			zap.String("upstream_model", prepared.UpstreamModel),
			zap.Error(err),
		)
	}
	c.JSON(http.StatusOK, gin.H{"totalTokens": estimated})
}

// forwardGeminiCountViaAnthropic converts unwrappedBody into an Anthropic
// Messages request with ReplayScheme cleared and executes counting through
// messages.runtime.Count, translating {"input_tokens": N} into {"totalTokens": N}.
func forwardGeminiCountViaAnthropic(
	ctx context.Context,
	c *gin.Context,
	target *gatewayadapter.ExecutionProvider,
	unwrappedBody []byte,
	effectiveModel string,
	messages *MessagesExecutor,
	auxiliary *OpenAIAuxiliary,
) error {
	var attrService *routing.ModelAttributeService
	if auxiliary != nil && auxiliary.Requests != nil && auxiliary.Requests.Readers != nil {
		attrService = auxiliary.Requests.Readers.Attributes
	}
	upstreamModel := gatewayadapter.ExecutionModelPolicy(target).UpstreamModel(ctx, effectiveModel)
	attributes, err := gatewayadapter.ResolveModelAttributes(
		ctx,
		target,
		upstreamModel,
		attrService,
		"anthropic_messages",
	)
	if err != nil {
		WriteGoogleError(c, http.StatusBadRequest, err.Error())
		return err
	}
	adjusted := attributes.ForRequest(gatewayadapter.ModelRequestState(unwrappedBody))
	dialect := gatewayadapter.ConversionDialect(ctx, target, adjusted, protocol.ProtocolAnthropicMessages)
	// Clear ReplayScheme and PlaceholderToken on countTokens preflight payloads
	// so historical signatures never inflate token counts or trigger 400 retries.
	dialect.ReplayScheme = ""
	dialect.PlaceholderToken = ""
	if !dialect.StripEffort && gatewayadapter.ExecutionModelPolicy(target).ShouldStripWireEffort(ctx, effectiveModel) {
		dialect.StripEffort = true
	}

	exchange, err := convert.NewExchange(unwrappedBody, convert.Options{
		Route: convert.Route{
			Client:   protocol.ProtocolGeminiGenerateContent,
			Upstream: protocol.ProtocolAnthropicMessages,
			Dialect:  dialect,
		},
		ClientModel: effectiveModel,
		Runtime:     convert.DefaultRuntime(),
	})
	if err != nil {
		WriteGoogleError(c, http.StatusBadRequest, "Failed to parse request body")
		return err
	}
	anthropicBody, err := exchange.UpstreamRequest()
	if err != nil {
		WriteGoogleError(c, http.StatusBadRequest, err.Error())
		return err
	}
	upstream.ObserveExchangeConversion(ctx, exchange)

	parsedReq, err := requeststate.ParseGatewayRequest(
		requeststate.NewRequestBodyRefWithContext(ctx, anthropicBody),
		capability.PlatformAnthropic,
	)
	if err != nil {
		WriteGoogleError(c, http.StatusBadRequest, "Failed to build countTokens request")
		return err
	}
	if apiKey, ok := EffectiveAPIKey(c); ok && apiKey != nil {
		parsedReq.GroupID = apiKey.GroupID
		parsedReq.SessionContext = &requeststate.SessionContext{
			ClientIP:  clientip.GetClientIP(c),
			UserAgent: c.GetHeader("User-Agent"),
			APIKeyID:  apiKey.ID,
		}
	}

	boundary := &geminiMessagesCountBoundary{
		MessageForwardBoundary: NewMessageForwardBoundary(c, messages.filter),
	}
	return messages.runtime.Count(ctx, boundary, target, parsedReq)
}

// ReadResponseBody reads bounded upstream counting bytes and emits a Google
// 502 size-limit envelope when the response exceeds limit.
func (b *geminiMessagesCountBoundary) ReadResponseBody(reader io.Reader, limit int64, _ messageforward.BodyKind) ([]byte, error) {
	return ReadUpstreamResponseBody(reader, limit, b.context, GoogleResponseTooLarge)
}

// CountError presents a Messages counting failure in the Google Gemini error
// envelope.
func (b *geminiMessagesCountBoundary) CountError(status int, _, message string) {
	WriteGoogleError(b.context, status, message)
}

// CountSuccess translates an Anthropic {"input_tokens": N} counting payload
// into Google {"totalTokens": N} JSON, or writes a Google 502 error when the
// upstream body lacks a non-negative numeric input_tokens field.
func (b *geminiMessagesCountBoundary) CountSuccess(status int, _ map[string][]string, body []byte, _ bool) {
	tokens := gjson.GetBytes(body, "input_tokens")
	if status >= http.StatusBadRequest || !tokens.Exists() || tokens.Type != gjson.Number || tokens.Int() < 0 {
		WriteGoogleError(b.context, http.StatusBadGateway, "Invalid token count response")
		return
	}
	b.context.JSON(http.StatusOK, gin.H{"totalTokens": tokens.Int()})
}

// Begin records the HTTP status code emitted by openai.CountInputTokens.
func (s *geminiOpenAICountSink) Begin(head upstream.OutputHead) error {
	s.status = head.Status
	return nil
}

// Emit translates openai.CountInputTokens compatibility JSON into Google
// {"totalTokens": N} output on s.c.
func (s *geminiOpenAICountSink) Emit(event upstream.OutputEvent) error {
	if len(event.Data) == 0 || s.c == nil {
		return nil
	}
	tokens := gjson.GetBytes(event.Data, "input_tokens")
	if s.status >= http.StatusBadRequest || !tokens.Exists() || tokens.Type != gjson.Number || tokens.Int() < 0 {
		WriteGoogleError(s.c, http.StatusBadGateway, "Invalid token count response")
		return nil
	}
	s.c.JSON(http.StatusOK, gin.H{"totalTokens": tokens.Int()})
	return nil
}
