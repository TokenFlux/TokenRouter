package httpapi

import (
	"context"

	"github.com/gin-gonic/gin"

	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	openaiexecution "github.com/TokenFlux/TokenRouter/internal/gateway/provider/openaiforward"
)

// openai_text_anthropic.go dispatches Messages, Chat and Responses requests to
// native Anthropic execution.
// A selected Anthropic-compatible upstream can serve Messages directly or
// receive requests converted from Chat or Responses. These HTTP entry facades
// create adapters with the corresponding client protocol kind so the shared
// native runner chooses the right conversion and error output.

// NativeMessages executes one selected provider through its native Anthropic
// endpoint. When UseIRConversion is enabled on s, the adapter unpacks or
// removes trc1 continuity envelopes via PrepareNativeReplay before model
// preparation; otherwise legacy native Messages forwarding runs unchanged.
func (s *OpenAITextExecutor) NativeMessages(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	defaultMappedModel string,
) (*forwardcore.OpenAIResult, error) {
	adapter := &openAINativeAnthropicAdapter{
		openAIMessagesExecutionAdapter: &openAIMessagesExecutionAdapter{s: s, c: c, provider: provider},
		kind:                           openaiexecution.NativeMessages,
		enabled:                        s != nil && s.UseIRConversion,
	}
	result, err := openaiexecution.ForwardNativeMessages(ctx, body, defaultMappedModel, adapter)
	return openaiexecution.ToForwardResult(result), err
}

// NativeChat executes Chat input through the selected native Anthropic
// endpoint. When UseIRConversion is enabled on s, the adapter activates
// ForwardConvertedAnthropic and records raw UpstreamResponseModel observations;
// otherwise legacy Chat->Responses->Anthropic conversion runs unchanged.
func (s *OpenAITextExecutor) NativeChat(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	defaultMappedModel string,
) (*forwardcore.OpenAIResult, error) {
	useIR := s != nil && s.UseIRConversion
	adapter := &openAINativeAnthropicAdapter{
		openAIMessagesExecutionAdapter: &openAIMessagesExecutionAdapter{s: s, c: c, provider: provider},
		kind:                           openaiexecution.NativeChat,
		enabled:                        useIR,
	}
	result, err := openaiexecution.ForwardNativeChat(ctx, body, defaultMappedModel, adapter)
	out := openaiexecution.ToForwardResult(result)
	if useIR {
		captureResponseModel(c, out)
	}
	return out, err
}

// NativeResponses executes Responses input through the selected native
// Anthropic endpoint. When UseIRConversion is enabled on s, the adapter
// activates ForwardConvertedAnthropic and records raw UpstreamResponseModel
// observations; otherwise legacy Responses->Anthropic conversion runs unchanged.
func (s *OpenAITextExecutor) NativeResponses(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	defaultMappedModel string,
) (*forwardcore.OpenAIResult, error) {
	useIR := s != nil && s.UseIRConversion
	adapter := &openAINativeAnthropicAdapter{
		openAIMessagesExecutionAdapter: &openAIMessagesExecutionAdapter{s: s, c: c, provider: provider},
		kind:                           openaiexecution.NativeResponses,
		enabled:                        useIR,
	}
	result, err := openaiexecution.ForwardNativeResponses(ctx, body, defaultMappedModel, adapter)
	out := openaiexecution.ToForwardResult(result)
	if useIR {
		captureResponseModel(c, out)
	}
	return out, err
}
