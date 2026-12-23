package exchange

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

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewayhealth "github.com/TokenFlux/TokenRouter/internal/gateway/provider/health"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/messages"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/transport"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/tokenestimate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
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
// Bedrock return handled HTTP 404 NOT_FOUND responses, Grok, OpenCode, and
// non-OpenAI compatible providers estimate tokens locally via
// tokenestimate.Gemini, OpenAI queries /v1/responses/input_tokens with
// custom-relay and OAuth scope local-estimate fallbacks, and non-Bedrock
// Anthropic converts to Messages and reuses the shared Messages counting runtime.

// geminiMessagesCountBoundary adapts messages.Runtime.Count output from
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
// candidates return *failover.UpstreamFailoverError unwritten so the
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
		gatewayhttp.WriteGoogleError(c, http.StatusServiceUnavailable, "Token count target is unavailable")
		return errors.New("gemini countTokens target is unavailable")
	}

	effectiveModel := strings.TrimSpace(mappedModel)
	if effectiveModel == "" {
		effectiveModel = strings.TrimSpace(clientModel)
	}
	if effectiveModel == "" {
		gatewayhttp.WriteGoogleError(c, http.StatusBadRequest, "Invalid model in URL")
		return errors.New("gemini countTokens model is required")
	}

	unwrappedBody, err := tokenestimate.UnwrapGeminiCountTokensBody(body)
	if err != nil {
		gatewayhttp.WriteGoogleError(c, http.StatusBadRequest, "Failed to parse request body")
		return err
	}

	platform := target.Record.Platform
	switch {
	case platform == capability.PlatformQoder || target.View().IsBedrock():
		gatewayhttp.WriteGoogleError(c, http.StatusNotFound, "countTokens endpoint is not supported for this provider")
		return nil

	case platform == capability.PlatformGrok ||
		platform == capability.PlatformOpenCode ||
		(target.View().IsOpenAICompatible() && !target.View().IsOpenAI()):
		estimated, estErr := tokenestimate.Gemini(unwrappedBody, effectiveModel)
		if estErr != nil {
			gatewayhttp.WriteGoogleError(c, http.StatusBadRequest, "Failed to parse request body")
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

	gatewayhttp.WriteGoogleError(c, http.StatusServiceUnavailable, "Token count service is unavailable")
	return errors.New("gemini countTokens executor is unavailable")
}

// forwardGeminiCountViaOpenAI converts unwrappedBody into a projected OpenAI
// /v1/responses/input_tokens request, executes CountInputTokens, and translates
// successful counts or local fallbacks into HTTP 200 {"totalTokens": N}.
// Non-official custom base_url relays and OAuth scope rejections estimate
// tokens locally, whereas credential or transport failures return an unwritten
// UpstreamFailoverError so outer scheduling can switch providers.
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
	prepared, err := modelinput.PrepareGeminiInputTokensWithAttributes(
		ctx,
		unwrappedBody,
		origModel,
		target,
		effectiveModel,
		attrService,
	)
	if err != nil {
		gatewayhttp.WriteGoogleError(c, http.StatusBadRequest, "Failed to parse request body")
		return err
	}
	// Estimate locally on custom non-official OpenAI relays that often omit the
	// /v1/responses/input_tokens endpoint while retaining official API accuracy.
	if modelinput.EstimateInputTokensLocally(target) {
		writeGeminiOpenAIOAuthInputTokensFallback(c, target, prepared, 0)
		return nil
	}

	upstreamBody, err := prepared.MarshalBody()
	if err != nil {
		gatewayhttp.WriteGoogleError(c, http.StatusInternalServerError, "Failed to build request")
		return fmt.Errorf("marshal openai input_tokens body: %w", err)
	}

	if auxiliary.Requests == nil || auxiliary.Requests.Credentials == nil || auxiliary.Requests.Transport == nil {
		gatewayhttp.WriteGoogleError(c, http.StatusServiceUnavailable, "Token count service is unavailable")
		return errors.New("openai auxiliary count dependencies are unavailable")
	}
	token, _, err := auxiliary.Requests.Credentials.Resolve(ctx, gatewayadapter.ExecutionRecord(target))
	if err != nil {
		// Return a switchable failover signal without writing an HTTP response so
		// multi-provider groups can try another candidate when token lookup fails.
		return &failover.UpstreamFailoverError{
			StatusCode:   http.StatusBadGateway,
			ResponseBody: []byte(`{"error":{"message":"Failed to get access token"}}`),
			Platform:     target.Record.Platform,
		}
	}

	ctx = transport.WithClientModelIfAbsent(ctx, prepared.OriginalModel)
	upstreamReq, err := auxiliary.buildInputTokensUpstreamRequest(ctx, c, target, upstreamBody, token)
	if err != nil {
		gatewayhttp.WriteGoogleError(c, http.StatusInternalServerError, "Failed to build request")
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
			gatewayhttp.SetOpsUpstreamError(c, 0, safeErr, "")
			gatewayhttp.AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{
				Platform:           target.Record.Platform,
				ProviderID:         target.Record.ID,
				ProviderName:       target.Record.Name,
				UpstreamStatusCode: 0,
				Kind:               "failover",
				Message:            safeErr,
			})
			// Defer client presentation to Exhausted so sibling providers in the
			// group can serve the count request after a transport failure.
			return &failover.UpstreamFailoverError{
				StatusCode: http.StatusBadGateway,
				Platform:   target.Record.Platform,
			}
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
				gatewayhttp.WriteGoogleError(c, http.StatusNotFound, "Token counting is not supported by upstream")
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
			upstreamDetail := ""
			if logBody {
				if logMaxBytes <= 0 {
					// Cap diagnostic upstream error bodies at 2048 UTF-8 bytes when unset.
					logMaxBytes = 2048
				}
				upstreamDetail = logredact.TruncateUTF8(string(respBody), logMaxBytes)
			}
			gatewayhttp.SetOpsUpstreamError(c, resp.StatusCode, upstreamMsg, upstreamDetail)
			gatewayhttp.AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{
				RuleBody:           respBody,
				Platform:           target.Record.Platform,
				ProviderID:         target.Record.ID,
				ProviderName:       target.Record.Name,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  resp.Header.Get("x-request-id"),
				Kind:               "request_error",
				Message:            upstreamMsg,
				Detail:             upstreamDetail,
			})

			decision := gatewayhealth.ApplyOpenAIResponseHealth(ctx, health, target, resp.StatusCode, resp.Header, respBody, false, prepared.UpstreamModel)
			if decision.ShouldReturnGenericError() {
				gatewayhttp.WriteGoogleError(c, http.StatusInternalServerError, "Upstream gateway error")
				return fmt.Errorf("input_tokens upstream error: %d (not in custom error codes)", resp.StatusCode)
			}
			if failure := (gatewayhealth.OpenAIFailoverPolicy{Health: health}).ResponseFailure(target, resp, respBody, upstreamMsg, decision); failure != nil {
				return failure
			}

			errMsg := "Upstream request failed"
			switch resp.StatusCode {
			case http.StatusTooManyRequests:
				errMsg = "Rate limit exceeded"
			case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 529:
				errMsg = "Upstream service temporarily unavailable"
			}
			out := gatewayhttp.ResolveUpstreamResponse(c, target.Record.Platform, resp.StatusCode, respBody, errorpolicy.Response{Status: resp.StatusCode, Type: errorpolicy.ClientType(resp.StatusCode), Message: errMsg})
			gatewayhttp.WriteGoogleError(c, out.Status, out.Message)
			if upstreamMsg == "" {
				return fmt.Errorf("input_tokens upstream error: %d", resp.StatusCode)
			}
			return fmt.Errorf("input_tokens upstream error: %d message=%s", resp.StatusCode, upstreamMsg)
		},
		WriteError: func(status int, _, message string) {
			gatewayhttp.WriteGoogleError(c, status, message)
		},
	}, &geminiOpenAICountSink{c: c})
}

// writeGeminiOpenAIOAuthInputTokensFallback computes a local token estimate
// from prepared after an OpenAI OAuth scope rejection or custom-relay bypass
// and writes HTTP 200 {"totalTokens": N}. Estimation failures fall back to
// openAIInputTokensFallbackMinimum and log a warning without failing preflight.
func writeGeminiOpenAIOAuthInputTokensFallback(
	c *gin.Context,
	provider *gatewayadapter.ExecutionProvider,
	prepared *modelinput.InputTokensPrepared,
	statusCode int,
) {
	estimated := openAIInputTokensFallbackMinimum
	// Suppress local tokenizer errors to a positive minimum floor so advisory
	// preflight counting never aborts an otherwise healthy generation session.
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
// messages.runtime.Count. Invalid input attributes or schema conversion errors
// write a Google 400 envelope immediately, while upstream counts map to {"totalTokens": N}.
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
		gatewayhttp.WriteGoogleError(c, http.StatusBadRequest, err.Error())
		return err
	}
	adjusted := attributes.ForRequest(modelinput.ModelRequestState(unwrappedBody))
	dialect := modelinput.ConversionDialect(ctx, target, adjusted, protocol.ProtocolAnthropicMessages)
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
		Runtime:     ir.DefaultRuntime(),
	})
	if err != nil {
		gatewayhttp.WriteGoogleError(c, http.StatusBadRequest, "Failed to parse request body")
		return err
	}
	anthropicBody, err := exchange.UpstreamRequest()
	if err != nil {
		gatewayhttp.WriteGoogleError(c, http.StatusBadRequest, err.Error())
		return err
	}
	upstream.ObserveExchangeConversion(ctx, exchange)

	parsedReq, err := requeststate.ParseGatewayRequest(
		requeststate.NewRequestBodyRefWithContext(ctx, anthropicBody),
		capability.PlatformAnthropic,
	)
	if err != nil {
		gatewayhttp.WriteGoogleError(c, http.StatusBadRequest, "Failed to build countTokens request")
		return err
	}
	if apiKey, ok := gatewayhttp.EffectiveAPIKey(c); ok && apiKey != nil {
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

// ReadResponseBody reads bounded upstream counting bytes from reader up to
// limit bytes. Oversized upstream payloads emit a Google 502 size-limit
// response on b.context and return the underlying read limit error.
func (b *geminiMessagesCountBoundary) ReadResponseBody(reader io.Reader, limit int64, _ messages.BodyKind) ([]byte, error) {
	return gatewayhttp.ReadUpstreamResponseBody(reader, limit, b.context, gatewayhttp.GoogleResponseTooLarge)
}

// CountError presents a Messages counting failure in the Google Gemini error
// envelope on b.context.
func (b *geminiMessagesCountBoundary) CountError(status int, _, message string) {
	gatewayhttp.WriteGoogleError(b.context, status, message)
}

// CountSuccess translates an Anthropic {"input_tokens": N} counting payload
// into HTTP 200 Google {"totalTokens": N} JSON on b.context. Error statuses or
// payloads missing a non-negative numeric input_tokens field emit a Google 502 error.
func (b *geminiMessagesCountBoundary) CountSuccess(status int, _ map[string][]string, body []byte, _ bool) {
	tokens := gjson.GetBytes(body, "input_tokens")
	if status >= http.StatusBadRequest || !tokens.Exists() || tokens.Type != gjson.Number || tokens.Int() < 0 {
		gatewayhttp.WriteGoogleError(b.context, http.StatusBadGateway, "Invalid token count response")
		return
	}
	b.context.JSON(http.StatusOK, gin.H{"totalTokens": tokens.Int()})
}

// Begin records the HTTP status code emitted by openai.CountInputTokens so
// Emit can reject unexpected error statuses before writing client JSON.
func (s *geminiOpenAICountSink) Begin(head upstream.OutputHead) error {
	s.status = head.Status
	return nil
}

// Emit translates openai.CountInputTokens compatibility JSON into HTTP 200
// Google {"totalTokens": N} output on s.c. Empty frames or nil Gin contexts
// return nil without writing, while malformed token counts emit a Google 502 error.
func (s *geminiOpenAICountSink) Emit(event upstream.OutputEvent) error {
	if len(event.Data) == 0 || s.c == nil {
		return nil
	}
	tokens := gjson.GetBytes(event.Data, "input_tokens")
	if s.status >= http.StatusBadRequest || !tokens.Exists() || tokens.Type != gjson.Number || tokens.Int() < 0 {
		gatewayhttp.WriteGoogleError(s.c, http.StatusBadGateway, "Invalid token count response")
		return nil
	}
	s.c.JSON(http.StatusOK, gin.H{"totalTokens": tokens.Int()})
	return nil
}
