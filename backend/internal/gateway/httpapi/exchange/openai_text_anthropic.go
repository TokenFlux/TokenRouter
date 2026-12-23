package exchange

import (
	"context"

	"github.com/gin-gonic/gin"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewaymessages "github.com/TokenFlux/TokenRouter/internal/gateway/provider/messages"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// openai_text_anthropic.go dispatches Messages, Chat, Responses, and Gemini
// GenerateContent requests to compatible Anthropic execution.
// A selected Anthropic-compatible upstream serves Messages directly or receives
// requests converted from Chat, Responses, or Gemini GenerateContent. Direct
// Messages unpacks or strips trc1 continuity envelopes via PrepareNativeReplay,
// while converted flows record raw UpstreamResponseModel observations before
// returning.

// NativeMessages executes one selected provider through its native Anthropic
// endpoint, unpacking or stripping trc1 continuity envelopes before model
// preparation.
func (s *OpenAITextExecutor) NativeMessages(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	defaultMappedModel string,
) (*gatewayexecution.Observation, error) {
	adapter := &openAINativeAnthropicAdapter{
		openAIMessagesExecutionAdapter: &openAIMessagesExecutionAdapter{s: s, c: c, provider: provider},
		kind:                           gatewaymessages.NativeMessages,
	}
	result, err := gatewaymessages.ForwardNativeMessages(ctx, body, defaultMappedModel, adapter)
	return result.DetachUsage(), err
}

// NativeChat executes Chat input through the selected compatible Anthropic
// endpoint via ForwardConvertedAnthropic and records raw UpstreamResponseModel
// observations.
func (s *OpenAITextExecutor) NativeChat(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	defaultMappedModel string,
) (*gatewayexecution.Observation, error) {
	adapter := &openAINativeAnthropicAdapter{
		openAIMessagesExecutionAdapter: &openAIMessagesExecutionAdapter{s: s, c: c, provider: provider},
		kind:                           gatewaymessages.NativeChat,
	}
	result, err := gatewaymessages.ForwardConvertedAnthropic(ctx, protocol.ProtocolOpenAIChatCompletions, body, defaultMappedModel, adapter)
	out := result.DetachUsage()
	gatewayhttp.CaptureResponseModel(c, out)
	return out, err
}

// NativeResponses executes Responses input through the selected compatible
// Anthropic endpoint via ForwardConvertedAnthropic and records raw
// UpstreamResponseModel observations.
func (s *OpenAITextExecutor) NativeResponses(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	defaultMappedModel string,
) (*gatewayexecution.Observation, error) {
	return s.ConvertedAnthropic(ctx, c, provider, protocol.ProtocolOpenAIResponses, body, defaultMappedModel)
}

// ConvertedAnthropic executes source client input through the selected
// compatible Anthropic endpoint via ForwardConvertedAnthropic and records raw
// UpstreamResponseModel observations.
func (s *OpenAITextExecutor) ConvertedAnthropic(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	source protocol.ProtocolID,
	body []byte,
	defaultMappedModel string,
) (*gatewayexecution.Observation, error) {
	kind := gatewaymessages.NativeChat
	if source == protocol.ProtocolOpenAIResponses {
		kind = gatewaymessages.NativeResponses
	}
	adapter := &openAINativeAnthropicAdapter{
		openAIMessagesExecutionAdapter: &openAIMessagesExecutionAdapter{s: s, c: c, provider: provider},
		kind:                           kind,
	}
	result, err := gatewaymessages.ForwardConvertedAnthropic(ctx, source, body, defaultMappedModel, adapter)
	out := result.DetachUsage()
	gatewayhttp.CaptureResponseModel(c, out)
	return out, err
}
