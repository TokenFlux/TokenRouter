package exchange

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/compat"
	gatewaygrok "github.com/TokenFlux/TokenRouter/internal/gateway/provider/grok"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	gatewayresponses "github.com/TokenFlux/TokenRouter/internal/gateway/provider/responses"
	"github.com/TokenFlux/TokenRouter/internal/gateway/tierpolicy"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	claude "github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_response_converted_ports.go adapts OpenAITextExecutor attempt state to
// responses.ConvertedResponsesPorts for merged IR Responses execution.
// Chat, Gemini and Messages share this adapter for ingress and conversion.
// The source determines error projection even after a local repair.

type openAIConvertedResponsesAdapter struct {
	*openAIMessagesExecutionAdapter
	source protocol.ProtocolID
}

func (s *OpenAITextExecutor) newConvertedResponsesAdapter(
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	source protocol.ProtocolID,
	tls []egress.TLSFingerprintRouterMatchResult,
) *openAIConvertedResponsesAdapter {
	return &openAIConvertedResponsesAdapter{
		openAIMessagesExecutionAdapter: &openAIMessagesExecutionAdapter{s: s, c: c, provider: provider, tls: tls},
		source:                         source,
	}
}

func (p *openAIConvertedResponsesAdapter) SendResponses(ctx context.Context, in compat.ResponsesInput) (*gatewayexecution.Observation, error) {
	return gatewayresponses.RunConvertedResponses(ctx, in, p)
}

func (p *openAIConvertedResponsesAdapter) Rebuild(ctx context.Context, in compat.TextInput) (*gatewayexecution.Observation, error) {
	return compat.RunCompatibleText(ctx, in, p)
}

// SourceError marks response commitment on p.c and writes a local error in
// source's client protocol envelope. Anthropic Messages sources emit Anthropic
// JSON or SSE errors, Gemini GenerateContent sources emit Google errors, and
// other sources emit OpenAI rejections.
func (p *openAIConvertedResponsesAdapter) SourceError(source protocol.ProtocolID, status int, kind, message string) {
	switch source {
	case protocol.ProtocolAnthropicMessages:
		p.Error(status, kind, message)
	case protocol.ProtocolGeminiGenerateContent:
		gatewayhttp.WriteGoogleError(p.c, status, message)
	default:
		p.ChatError(status, kind, message)
	}
}

// ResolveResponsesDialect resolves model catalog attributes from raw request
// bytes and builds the target convert.Dialect for OpenAI Responses execution.
// Successful attribute lookup updates p.provider.Capabilities on the attempt,
// and missing HTTP requests fall back to context.Background().
func (p *openAIConvertedResponsesAdapter) ResolveResponsesDialect(model string, body []byte) (ir.Dialect, error) {
	ctx := context.Background()
	if p.c != nil && p.c.Request != nil {
		ctx = p.c.Request.Context()
	}
	res, err := p.modelResolutionFromBytes(ctx, model, body, "openai_responses")
	if err != nil {
		return ir.Dialect{}, err
	}
	return modelinput.ConversionDialect(ctx, p.provider, res, protocol.ProtocolOpenAIResponses), nil
}

// ConvertCursorResponsesToChat resolves target Chat Completions model rules for
// body's mapped model and converts an input-shaped Cursor Chat request into
// Chat Completions JSON bytes via convert.NewExchange. Capability or syntax
// errors return before delegating to the target route.
func (p *openAIConvertedResponsesAdapter) ConvertCursorResponsesToChat(body []byte) ([]byte, error) {
	ctx := context.Background()
	if p.c != nil && p.c.Request != nil {
		ctx = p.c.Request.Context()
	}
	reqModel := extractCursorRequestModelBytes(body)
	targetModel := reqModel
	if p.provider != nil && reqModel != "" {
		if mapped := p.UpstreamModel(p.BillingModel(reqModel, "")); mapped != "" {
			targetModel = mapped
		}
	}
	res, err := p.modelResolutionFromBytes(ctx, targetModel, body, "openai_chat_completions")
	if err != nil {
		return nil, err
	}
	dialect := modelinput.ConversionDialect(ctx, p.provider, res, protocol.ProtocolOpenAIChatCompletions)
	ex, err := convert.NewExchange(body, convert.Options{
		Route: convert.Route{
			Client:   protocol.ProtocolOpenAIChatCompletions,
			Upstream: protocol.ProtocolOpenAIChatCompletions,
			Dialect:  dialect,
		},
		Runtime: ir.DefaultRuntime(),
	})
	if err != nil {
		return nil, err
	}
	converted, err := ex.UpstreamRequest()
	if err != nil {
		return nil, err
	}
	upstream.ObserveExchangeConversion(ctx, ex)
	return converted, nil
}

// MessagesEffortValue reconciles explicit Anthropic max effort against the
// resolved catalog attributes on p.provider.
func (p *openAIConvertedResponsesAdapter) MessagesEffortValue(clientEffort, model, convertedEffort string) string {
	return compat.OpenAICompatAnthropicReasoningEffortValue(
		clientEffort,
		model,
		convertedEffort,
		gatewayprovider.ExecutionModelAttributes(p.provider, model),
	)
}

// SourceErrorResponse formats upstream HTTP >= 400 rejections in source's
// client envelope using the replayable error body installed on r. Callers
// retain ownership of closing r.Body after handling returns.
func (p *openAIConvertedResponsesAdapter) SourceErrorResponse(source protocol.ProtocolID, r *http.Response, model string) (*gatewayexecution.Observation, error) {
	switch source {
	case protocol.ProtocolAnthropicMessages:
		return p.ErrorResponse(r, model)
	case protocol.ProtocolGeminiGenerateContent:
		_, err := p.s.googleError(r, p.c, p.provider, model)
		return nil, err
	default:
		return p.ChatErrorResponse(r, model)
	}
}

// ConvertedResponseOptions builds merged reader callbacks for
// ReadConvertedStreaming and ReadConvertedBuffered on the active HTTP attempt.
// Callers keep the HTTP context and response alive until reading finishes.
func (p *openAIConvertedResponsesAdapter) ConvertedResponseOptions(
	r *http.Response,
	source protocol.ProtocolID,
	original, billing, model string,
	requestBodyLen int,
) openai.ConvertedResponseOptions {
	return p.s.Output.ConvertedOptions(p.c, p.provider, r, source, original, billing, model, requestBodyLen)
}

// UpdateGrokUsage records parsed Grok OAuth quota-header snapshots on HTTP 2xx
// Responses exchanges and clears recoverable rate-limit state when quota
// headers are absent. Nil adapters, executors, providers, or Grok health
// services return safely without mutating provider state.
func (p *openAIConvertedResponsesAdapter) UpdateGrokUsage(ctx context.Context, model string, headers http.Header, status int) {
	if p == nil || p.openAIMessagesExecutionAdapter == nil ||
		p.s == nil || p.s.Grok == nil || p.s.Grok.Health == nil || p.provider == nil {
		return
	}
	p.s.Grok.Health.ObserveResponse(ctx, p.provider.View(), headers, status, model)
}

// modelResolutionFromBytes resolves model catalog attributes for model and
// adjusts them directly against raw request bytes without struct re-marshaling.
// When p.provider is non-nil, successful base resolution publishes the base
// Resolution pointer onto p.provider.Capabilities before request-state adjustment.
func (p *openAIMessagesExecutionAdapter) modelResolutionFromBytes(
	ctx context.Context,
	model string,
	body []byte,
	targetProtocol string,
) (modelrules.Resolution, error) {
	result, err := gatewayprovider.ResolveModelAttributes(ctx, p.provider, model, p.s.modelAttributes(), targetProtocol)
	if err != nil {
		return modelrules.Resolution{}, err
	}
	if p.provider != nil {
		p.provider.Capabilities = &result
	}
	return result.ForRequest(modelinput.ModelRequestState(body)), nil
}

// extractCursorRequestModelBytes reads the top-level string model field from
// raw JSON bytes via jsontext while permitting invalid UTF-8 in sibling fields.
// Empty slices, non-object payloads, or malformed tokens return an empty string.
func extractCursorRequestModelBytes(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	dec := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return ""
	}
	var model string
	for dec.PeekKind() != '}' {
		kTok, err := dec.ReadToken()
		if err != nil {
			return ""
		}
		k := kTok.String()
		val, err := dec.ReadValue()
		if err != nil {
			return ""
		}
		if k == "model" {
			_ = jsonv2.Unmarshal(val, &model, jsontext.AllowInvalidUTF8(true))
		}
	}
	return model
}

// ConversionPlan resolves request and billing identity together before
// conversion. A later credential repair obtains a new plan from the target.
func (p *openAIConvertedResponsesAdapter) ConversionPlan(model, fallback string) gatewayresponses.ConversionPlan {
	var headers http.Header
	if p.c != nil && p.c.Request != nil {
		headers = p.c.Request.Header
	}
	billing := p.BillingModel(model, fallback)
	return gatewayresponses.ConversionPlan{
		BillingModel: billing, UpstreamModel: p.UpstreamModel(billing),
		APIKeyID:          gatewayhttp.APIKeyIDFromContext(p.c),
		IdentityNamespace: provideradapter.CodexIdentityNamespace(gatewayhttp.CodexIdentityRecord(p.c, p.provider.View())),
		ForcedTemplate:    p.s.ForcedTemplate,
		BetaFast:          claude.ContainsBetaToken(headers.Get("anthropic-beta"), anthropic.BetaFastMode),
		HasConversationID: strings.TrimSpace(headers.Get("conversation_id")) != "",
	}
}

// ApplyConvertedTier retains the source-specific public error kind.
func (p *openAIConvertedResponsesAdapter) ApplyConvertedTier(ctx context.Context, source protocol.ProtocolID, model string, body []byte) ([]byte, error) {
	if source == protocol.ProtocolAnthropicMessages {
		return p.ApplyFast(ctx, model, body)
	}
	updated, err := tierpolicy.ApplyBody(body, p.s.FastPolicy.Input(ctx, p.provider, model))
	if blocked, ok := errors.AsType[*tierpolicy.BlockedError](err); ok {
		p.PolicyDenied()
		p.ChatError(403, "permission_error", blocked.Message)
	}
	return updated, err
}

// PrepareGrok retains the original request for tool and cache intent while
// model policy rewrites the outbound Responses body.
func (p *openAIConvertedResponsesAdapter) PrepareGrok(intent []byte, key, model string, oauth bool) ([]byte, string, error) {
	identity := ResolveGrokCacheIdentity(p.c, intent, key, model)
	body, err := modelinput.PrepareGrokResponses(p.c.Request.Context(), p.provider, model, intent, p.s.modelAttributes())
	if err != nil {
		return nil, "", err
	}
	body, err = grok.ApplyGrokResponsesCacheIdentity(body, intent, identity, oauth)
	if err != nil {
		return nil, "", fmt.Errorf("apply grok prompt cache identity: %w", err)
	}
	body, err = gatewaygrok.ApplyGrokFreeMessagesFunctionToolCacheRoute(body, intent, p.provider, identity)
	if err != nil {
		return nil, "", fmt.Errorf("apply grok Free function-tool cache route: %w", err)
	}
	return body, identity, nil
}

// ConvertedCredential shares the Messages credential budget and its observer.
// Chat and Gemini resolve the selected record directly.
func (p *openAIConvertedResponsesAdapter) ConvertedCredential(ctx context.Context, source protocol.ProtocolID, bridge bool) (string, error) {
	if source != protocol.ProtocolAnthropicMessages {
		token, _, err := p.s.Requests.Credentials.Resolve(ctx, gatewayprovider.ExecutionRecord(p.provider))
		return token, err
	}
	token, _, err := p.s.Credentials.Resolve(ctx, gatewayhttp.RequestCredentialBudget(p.c), gatewayhttp.CredentialObserver{Context: p.c}, p.provider)
	if err == nil && bridge {
		SetOpenAICompatMessagesBridgeContext(p.c, true)
	}
	return token, err
}

// BuildConverted always requests upstream streaming, independent of client delivery.
func (p *openAIConvertedResponsesAdapter) BuildConverted(ctx context.Context, body []byte, token, key, grokIdentity string, grokMessages bool) (*http.Request, error) {
	if grokMessages {
		return p.s.Grok.BuildResponsesRequest(ctx, p.c, p.provider, body, token, grokIdentity, true)
	}
	return p.s.Requests.Build(ctx, p.c, p.provider, body, token, true, key, false, p.tls...)
}
