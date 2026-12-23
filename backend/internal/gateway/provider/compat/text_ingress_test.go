package compat

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// text_ingress_test.go guards the point where source-specific preparation
// hands the original request to a single compatible target.

type ingressProbe struct {
	TextIngress
	target       protocol.ProtocolID
	destinations []protocol.ProtocolID
	body         []byte
	prepared     ResponsesInput
	denyClient   bool
	policyDenied int
	rejected     int
	sourceErrors int
}

func (p *ingressProbe) PrepareMessages(context.Context) (gatewayprovider.MessagesProfile, error) {
	return gatewayprovider.MessagesProfile{Profile: gatewayprovider.Profile{Upstream: p.target}}, nil
}

func (p *ingressProbe) PrepareChat(context.Context) (ChatProfile, error) {
	return ChatProfile{MessagesProfile: gatewayprovider.MessagesProfile{Profile: gatewayprovider.Profile{Upstream: p.target}}, Protocol: p.target}, nil
}

func (p *ingressProbe) ClientAllowed(context.Context, []byte) bool { return !p.denyClient }
func (p *ingressProbe) PolicyDenied()                              { p.policyDenied++ }
func (p *ingressProbe) Reject(int, string, string)                 { p.rejected++ }
func (p *ingressProbe) SourceError(protocol.ProtocolID, int, string, string) {
	p.sourceErrors++
}

func (p *ingressProbe) DispatchMessages(_ context.Context, route protocol.ProtocolID, body []byte, _ string) (*execution.Observation, error) {
	p.destinations = append(p.destinations, route)
	p.body = body
	return nil, nil
}

func (p *ingressProbe) DispatchChat(ctx context.Context, route protocol.ProtocolID, body []byte, _, model string) (*execution.Observation, error) {
	return p.DispatchMessages(ctx, route, body, model)
}

func (p *ingressProbe) SendResponses(_ context.Context, in ResponsesInput) (*execution.Observation, error) {
	p.destinations = append(p.destinations, protocol.ProtocolOpenAIResponses)
	p.prepared = in
	p.body = in.Body
	return nil, nil
}

func TestTextIngressUsesBoundTargetOnce(t *testing.T) {
	for _, tc := range []struct {
		name           string
		source, target protocol.ProtocolID
		payload        string
	}{
		{"native_messages", protocol.ProtocolAnthropicMessages, protocol.ProtocolAnthropicMessages, `{"model":"m","messages":[]}`},
		{"messages_to_chat", protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIChatCompletions, `{"model":"m","messages":[]}`},
		{"messages_to_responses", protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, `{"model":"m","messages":[]}`},
		{"cursor_direct_to_messages", protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolAnthropicMessages, `{"model":"m","input":"hello"}`},
		{"native_chat", protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolOpenAIChatCompletions, `{"model":"m","messages":[]}`},
		{"gemini_to_responses", protocol.ProtocolGeminiGenerateContent, protocol.ProtocolOpenAIResponses, `{"contents":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &ingressProbe{target: tc.target}
			input := TextInput{Source: tc.source, Body: []byte(tc.payload), CacheKey: "seed", MappedModel: "mapped"}
			ctx := requeststate.WithClientStream(requeststate.WithClientModel(t.Context(), "url-model"), true)
			_, err := RunCompatibleText(ctx, input, p)
			require.NoError(t, err)
			require.Equal(t, []protocol.ProtocolID{tc.target}, p.destinations)
			require.Equal(t, input.Body, p.body)
			if tc.target == protocol.ProtocolOpenAIResponses {
				require.Equal(t, input, p.prepared.TextInput)
			}
			if tc.source == protocol.ProtocolGeminiGenerateContent {
				require.Equal(t, "url-model", p.prepared.Model)
				require.True(t, p.prepared.Stream)
				require.NotNil(t, p.prepared.StreamHint)
				require.True(t, *p.prepared.StreamHint)
			}
		})
	}
}

// TestRunCompatibleTextCodexCLIOnlyIsNonProviderFault ensures codex_cli_only
// rejections return ErrCodexCLIOnly and are excluded from provider-fault
// scheduling feedback.
func TestRunCompatibleTextCodexCLIOnlyIsNonProviderFault(t *testing.T) {
	for _, source := range []protocol.ProtocolID{protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolGeminiGenerateContent} {
		t.Run(string(source), func(t *testing.T) {
			p := &ingressProbe{target: protocol.ProtocolOpenAIResponses, denyClient: true}
			_, err := RunCompatibleText(t.Context(), TextInput{Source: source, Body: []byte(`{"model":"gpt-5"}`)}, p)
			require.ErrorIs(t, err, ErrCodexCLIOnly)
			_, ok := errors.AsType[*CodexCLIOnlyError](err)
			require.True(t, ok)
			require.False(t, failover.IsProviderFault(err, 403))
			require.Equal(t, 1, p.policyDenied)
			if source == protocol.ProtocolGeminiGenerateContent {
				require.Equal(t, 1, p.sourceErrors)
			} else {
				require.Equal(t, 1, p.rejected)
			}
		})
	}
}
