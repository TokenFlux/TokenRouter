package exchange

import (
	"context"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/compat"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// openai_chat_execution_ports.go binds selected Chat and converted Gemini
// GenerateContent attempts to protocol dispatch, client policy, and request
// preparation callbacks.
// Chat and Gemini requests can execute as native Chat, converted Responses,
// Anthropic, or Grok depending on the selected attempt profile. The adapter
// keeps that attempt's provider, source protocol, and request state together
// while the shared runner chooses a route and owns the network-response lifetime.

// effectiveSource returns p.source when non-empty, defaulting to
// protocol.ProtocolOpenAIChatCompletions for Chat execution adapters.
func (p *openAIConvertedResponsesAdapter) effectiveSource() protocol.ProtocolID {
	if p != nil && p.source != "" {
		return p.source
	}
	return protocol.ProtocolOpenAIChatCompletions
}

// PrepareChat resolves the attempt provider and resets model, endpoint and
// tool observations before preparing Codex identity. The resolved provider
// replaces adapter state even if later identity preparation fails; callers use
// the returned profile for dispatch.
func (p *openAIConvertedResponsesAdapter) PrepareChat(ctx context.Context) (compat.ChatProfile, error) {
	provider, err := gatewayprovider.TextDispatchTarget(ctx, p.provider)
	if err != nil {
		return compat.ChatProfile{}, err
	}
	p.provider = provider
	gatewayhttp.BeginUpstreamResponseModelObservation(p.c)
	gatewayhttp.ClearActualOpenAIUpstreamEndpoint(p.c)
	if gatewayprovider.ExecutionModelPolicy(provider).RawChat() {
		gatewayhttp.SetActualOpenAIUpstreamEndpoint(p.c, "/v1/chat/completions")
	}
	gatewayhttp.SetCodexToolNameReverse(p.c, nil)
	gatewayhttp.PrepareCodexIdentity(p.c, provider)
	return compat.ChatProfile{MessagesProfile: gatewayprovider.MessagesProfile{Profile: openAIForwardProfile(provider), ID: provider.Record.ID, GrokOAuth: provider.View().IsGrokOAuth()}, Protocol: provider.Route.Protocol(), Adaptive: gatewayprovider.ExecutionProtocolTarget(provider).IsAdaptiveAPIProtocol(), NativeResponsesSupported: provider.View().SupportsAPIKeyResponses(), ProtocolSlotDefaults: provider.View().HasProtocolEndpointDefaults(), OpenAIAPIKey: provider.View().IsOpenAIApiKey()}, nil
}

// DispatchChat delegates the selected route and converts its forward result
// for RunConvertedResponses. An unhandled Grok conversion with no error falls back to
// RawChat using the same body, model, key and TLS selection.
func (p *openAIConvertedResponsesAdapter) DispatchChat(ctx context.Context, route protocol.ProtocolID, body []byte, key, model string) (*gatewayexecution.Observation, error) {
	var r *gatewayexecution.Observation
	var err error
	source := p.effectiveSource()
	switch route {
	case protocol.ProtocolAnthropicMessages:
		if source == protocol.ProtocolGeminiGenerateContent {
			r, err = p.s.ConvertedAnthropic(ctx, p.c, p.provider, source, body, model)
		} else {
			r, err = p.s.NativeChat(ctx, p.c, p.provider, body, model)
		}
	case protocol.ProtocolOpenAIChatCompletions:
		if source == protocol.ProtocolGeminiGenerateContent {
			r, err = p.s.ConvertedRawChat(ctx, p.c, p.provider, source, body, model, p.tls...)
		} else {
			r, err = p.s.RawChat(ctx, p.c, p.provider, body, model, p.tls...)
		}
	case protocol.ProtocolOpenAIResponses:
		var handled bool
		if source == protocol.ProtocolGeminiGenerateContent {
			r, handled, err = p.s.Grok.ConvertedResponses(ctx, p.c, p.provider, source, body, key, model, p.tls...)
			if !handled && err == nil {
				r, err = p.s.ConvertedRawChat(ctx, p.c, p.provider, source, body, model, p.tls...)
			}
		} else {
			r, handled, err = p.s.Grok.ChatResponses(ctx, p.c, p.provider, body, key, model, p.tls...)
			// An unhandled Grok bridge leaves the same attempt eligible for native Chat;
			// a bridge error is returned instead of opening another response.
			if !handled && err == nil {
				r, err = p.s.RawChat(ctx, p.c, p.provider, body, model, p.tls...)
			}
		}
	}
	return r.DetachUsage(), err
}

// ClientAllowed evaluates and logs client admission using the first supplied
// TLS match or a newly matched route. A disabled restriction admits the
// request; callers handle rejection when an enabled restriction does not
// match.
func (p *openAIConvertedResponsesAdapter) ClientAllowed(ctx context.Context, body []byte) bool {
	var match egress.TLSFingerprintRouterMatchResult
	if len(p.tls) > 0 {
		match = p.tls[0]
	} else {
		match = p.s.Requests.MatchTLS(p.c, p.provider)
	}
	restriction := p.s.Requests.DetectClient(p.c, p.provider, match)
	LogCodexCLIOnlyDetection(ctx, p.c, p.provider, gatewayhttp.APIKeyIDFromContext(p.c), restriction, body)
	return !restriction.Enabled || restriction.Matched
}

// PolicyDenied marks this request as locally limited for Ops reporting.
func (p *openAIConvertedResponsesAdapter) PolicyDenied() {
	gatewayhttp.MarkOpsClientBusinessLimited(p.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
}

// Reject writes a protocol rejection using this attempt's HTTP context and
// configured client source envelope.
func (p *openAIConvertedResponsesAdapter) Reject(status int, kind, message string) {
	if p.effectiveSource() == protocol.ProtocolGeminiGenerateContent {
		gatewayhttp.WriteGoogleError(p.c, status, message)
		return
	}
	gatewayhttp.WriteOpenAIForwardRejection(p.c, status, kind, message, "")
}

// ChatError commits response state before writing a rejection in the inbound
// client protocol envelope. Callers terminate the failed preparation path
// afterward so the outer attempt handler does not replace this dedicated error.
func (p *openAIConvertedResponsesAdapter) ChatError(status int, kind, message string) {
	if p.effectiveSource() == protocol.ProtocolGeminiGenerateContent {
		gatewayhttp.WriteGoogleError(p.c, status, message)
		return
	}
	gatewayhttp.MarkResponseCommitted(p.c)
	gatewayhttp.WriteOpenAIForwardRejection(p.c, status, kind, message, "")
}

// DefaultChat reports whether attempt protocol policy resolves to Chat
// Completions.
func (p *openAIConvertedResponsesAdapter) DefaultChat() bool {
	return gatewayhttp.ResolveOpenAITextProtocolForAttempt(p.c, p.provider, protocolopenai.TextProtocolChatCompletions) == protocolopenai.TextProtocolChatCompletions
}

// ChatErrorResponse applies Chat HTTP-error handling to the supplied response
// and model. It returns the handler error with no result; RunConvertedResponses has already
// installed the captured error body for this handler to read.
func (p *openAIConvertedResponsesAdapter) ChatErrorResponse(r *http.Response, model string) (*gatewayexecution.Observation, error) {
	_, err := p.s.chatError(r, p.c, p.provider, model)
	return nil, err
}
