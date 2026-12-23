package exchange

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewaychat "github.com/TokenFlux/TokenRouter/internal/gateway/provider/chat"
	gatewaymessages "github.com/TokenFlux/TokenRouter/internal/gateway/provider/messages"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// openai_text_raw.go dispatches native and converted requests to Chat-only
// upstream runners.
// Chat-only upstream routes can serve native Chat input or converted Messages,
// Responses, and Gemini GenerateContent requests. The client protocol selects
// the runner and error writer, while returned observations are captured in HTTP
// request state before the result and any failure are handed back.

// RawChat executes native Chat Completions against the selected provider's
// resolved Chat URL. The runner maps models, applies provider compatibility,
// observes SSE or JSON usage and owns response closure; callers retain request
// state until model capture finishes.
func (s *OpenAITextExecutor) RawChat(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	defaultMappedModel string,
	tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult,
) (*gatewayexecution.Observation, error) {
	adapter := &openAIRawChatAdapter{openAIRawFallbackAdapter: &openAIRawFallbackAdapter{openAIMessagesExecutionAdapter: &openAIMessagesExecutionAdapter{s: s, c: c, provider: provider, tls: tlsRouterMatch}, kind: gatewaymessages.NativeChat}}
	result, err := gatewaychat.RunRawChat(ctx, body, defaultMappedModel, adapter)
	out := result.DetachUsage()
	gatewayhttp.CaptureResponseModel(c, out)
	return out, err
}

// MessagesViaRawChat converts Messages input for a selected Chat endpoint via
// newConvertedRawChatAdapter and returns Anthropic output. A fresh adapter
// keeps this call's provider and TLS selection; the runner owns upstream
// cleanup, and result observations can accompany an error.
func (s *OpenAITextExecutor) MessagesViaRawChat(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	defaultMappedModel string,
	tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult,
) (*gatewayexecution.Observation, error) {
	ports := s.newConvertedRawChatAdapter(c, provider, gatewaymessages.NativeMessages, tlsRouterMatch)
	result, err := gatewaychat.RunConvertedRawChat(ctx, protocol.ProtocolAnthropicMessages, body, defaultMappedModel, ports)
	out := result.DetachUsage()
	gatewayhttp.CaptureResponseModel(c, out)
	return out, err
}

// ResponsesViaRawChat converts Responses input for a selected Chat-only
// upstream route via newConvertedRawChatAdapter. Callers retain c during
// synchronous output and inspect the returned result alongside its error.
func (s *OpenAITextExecutor) ResponsesViaRawChat(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult,
) (*gatewayexecution.Observation, error) {
	return s.ConvertedRawChat(ctx, c, provider, protocol.ProtocolOpenAIResponses, body, "", tlsRouterMatch...)
}

// ConvertedRawChat converts source client input for a selected Chat-only
// upstream route via RunConvertedRawChat and records observed upstream response
// models onto c before returning.
func (s *OpenAITextExecutor) ConvertedRawChat(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	source protocol.ProtocolID,
	body []byte,
	defaultMappedModel string,
	tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult,
) (*gatewayexecution.Observation, error) {
	kind := gatewaymessages.NativeChat
	switch source {
	case protocol.ProtocolAnthropicMessages:
		kind = gatewaymessages.NativeMessages
	case protocol.ProtocolOpenAIResponses:
		kind = gatewaymessages.NativeResponses
	}
	ports := s.newConvertedRawChatAdapter(c, provider, kind, tlsRouterMatch)
	result, err := gatewaychat.RunConvertedRawChat(ctx, source, body, defaultMappedModel, ports)
	out := result.DetachUsage()
	gatewayhttp.CaptureResponseModel(c, out)
	return out, err
}
