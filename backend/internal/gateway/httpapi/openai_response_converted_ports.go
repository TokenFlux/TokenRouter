package httpapi

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	openaiexecution "github.com/TokenFlux/TokenRouter/internal/gateway/provider/openaiforward"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_response_converted_ports.go adapts OpenAITextExecutor attempt state to
// openaiforward.ConvertedResponsesPorts when UseIRConversion is enabled.
// Sharing openAIChatExecutionAdapter's transport, credential, session, and
// policy methods keeps provider selection and error handling identical while
// replacing typed bridge conversions with raw-byte model resolution and
// convert.Exchange dialect construction.

// openAIConvertedResponsesAdapter implements ConvertedResponsesPorts,
// MessagesPorts, and ChatPorts for one IR-enabled text execution attempt.
type openAIConvertedResponsesAdapter struct {
	*openAIChatExecutionAdapter      // shared Messages and Chat attempt services
	enabled                     bool // whether UseIRConversion is active on the executor
}

// newConvertedResponsesAdapter constructs an attempt-scoped adapter that routes
// RunMessages and RunChat into RunConvertedResponses when s.UseIRConversion is true.
func (s *OpenAITextExecutor) newConvertedResponsesAdapter(
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	tls []egress.TLSFingerprintRouterMatchResult,
) *openAIConvertedResponsesAdapter {
	return &openAIConvertedResponsesAdapter{
		openAIChatExecutionAdapter: &openAIChatExecutionAdapter{
			openAIMessagesExecutionAdapter: &openAIMessagesExecutionAdapter{
				s:        s,
				c:        c,
				provider: provider,
				tls:      tls,
			},
		},
		enabled: s != nil && s.UseIRConversion,
	}
}

// IRConvertedPorts returns p and true when UseIRConversion is active on the executor.
func (p *openAIConvertedResponsesAdapter) IRConvertedPorts() (openaiexecution.ConvertedResponsesPorts, bool) {
	if p == nil || !p.enabled {
		return nil, false
	}
	return p, true
}

// PrepareMessages resolves the selected provider and route for Messages attempts.
func (p *openAIConvertedResponsesAdapter) PrepareMessages(ctx context.Context) (openaiexecution.MessagesProfile, openaiexecution.Dispatch, error) {
	return p.Prepare(ctx)
}

// DispatchMessages delegates non-Responses Messages routes to NativeMessages or MessagesViaRawChat.
func (p *openAIConvertedResponsesAdapter) DispatchMessages(ctx context.Context, route openaiexecution.Dispatch, body []byte, key, model string) (*openaiexecution.Result, error) {
	return p.Dispatch(ctx, route, body, key, model)
}

// SourceError commits response state and writes a local error in source's wire format.
func (p *openAIConvertedResponsesAdapter) SourceError(source protocol.ProtocolID, status int, kind, message string) {
	if source == protocol.ProtocolAnthropicMessages {
		p.Error(status, kind, message)
		return
	}
	p.ChatError(status, kind, message)
}

// ResolveResponsesDialect resolves model attributes from raw request bytes and
// builds the target convert.Dialect for OpenAI Responses execution.
func (p *openAIConvertedResponsesAdapter) ResolveResponsesDialect(model string, body []byte) (convert.Dialect, error) {
	ctx := context.Background()
	if p.c != nil && p.c.Request != nil {
		ctx = p.c.Request.Context()
	}
	res, err := p.modelResolutionFromBytes(ctx, model, body, "openai_responses")
	if err != nil {
		return convert.Dialect{}, err
	}
	return gatewayprovider.ConversionDialect(ctx, p.provider, res, protocol.ProtocolOpenAIResponses), nil
}

// ConversionRuntime returns the default wall-clock and crypto/rand ID runtime.
func (p *openAIConvertedResponsesAdapter) ConversionRuntime() convert.Runtime {
	return convert.DefaultRuntime()
}

// ConvertCursorResponsesToChat converts an input-shaped Cursor Chat request
// into Chat Completions JSON bytes via convert.NewExchange without legacy bridges.
func (p *openAIConvertedResponsesAdapter) ConvertCursorResponsesToChat(body []byte) ([]byte, error) {
	ctx := context.Background()
	if p.c != nil && p.c.Request != nil {
		ctx = p.c.Request.Context()
	}
	dialect := gatewayprovider.ConversionDialect(ctx, p.provider, modelrules.Resolution{}, protocol.ProtocolOpenAIChatCompletions)
	ex, err := convert.NewExchange(body, convert.Options{
		Route: convert.Route{
			Client:   protocol.ProtocolOpenAIChatCompletions,
			Upstream: protocol.ProtocolOpenAIChatCompletions,
			Dialect:  dialect,
		},
		Runtime: p.ConversionRuntime(),
	})
	if err != nil {
		return nil, err
	}
	return ex.UpstreamRequest()
}

// MessagesEffortValue reconciles explicit Anthropic max effort against resolved catalog support.
func (p *openAIConvertedResponsesAdapter) MessagesEffortValue(clientEffort, model, convertedEffort string) string {
	return gatewayprovider.OpenAICompatAnthropicReasoningEffortValue(
		clientEffort,
		model,
		convertedEffort,
		gatewayprovider.ExecutionModelAttributes(p.provider, model),
	)
}

// SourceErrorResponse formats upstream HTTP >= 400 errors in source's client envelope.
func (p *openAIConvertedResponsesAdapter) SourceErrorResponse(source protocol.ProtocolID, r *http.Response, model string) (*openaiexecution.Result, error) {
	if source == protocol.ProtocolAnthropicMessages {
		return p.ErrorResponse(r, model)
	}
	return p.ChatErrorResponse(r, model)
}

// ConvertedResponseOptions builds merged reader callbacks for ReadConvertedStreaming and ReadConvertedBuffered.
func (p *openAIConvertedResponsesAdapter) ConvertedResponseOptions(
	r *http.Response,
	source protocol.ProtocolID,
	original, billing, model string,
	requestBodyLen int,
) openai.ConvertedResponseOptions {
	return p.s.Output.ConvertedOptions(p.c, p.provider, r, source, original, billing, model, requestBodyLen)
}

// modelResolutionFromBytes resolves model catalog attributes for model and
// adjusts them directly against raw request bytes without struct re-marshaling.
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
	return result.ForRequest(gatewayprovider.ModelRequestState(body)), nil
}
