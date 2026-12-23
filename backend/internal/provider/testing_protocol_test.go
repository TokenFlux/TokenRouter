package provider

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// testing_protocol_test.go checks routed test admission and operation selection.
// Provider snapshots distinguish gateway routes from the endpoints implemented
// by test executors, while a recording target observes the validated route.

// TestGroupProbeProtocolRoutes covers native and converted entries across test platforms.
// Unsupported endpoints and disabled native protocols fail before target execution can occur.
func TestGroupProbeProtocolRoutes(t *testing.T) {
	for _, tc := range []struct {
		name     string              // route scenario name
		platform string              // provider platform identity
		kind     string              // provider credential type
		client   protocol.ProtocolID // selected client entry
		upstream protocol.ProtocolID // resolved upstream endpoint
		allowed  bool                // expected executor admission
	}{
		{"messages native", capability.PlatformAnthropic, capability.ProviderTypeAPIKey, protocol.ProtocolAnthropicMessages, protocol.ProtocolAnthropicMessages, true},
		{"messages converted", capability.PlatformOpenAI, capability.ProviderTypeAPIKey, protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIChatCompletions, true},
		{"responses", capability.PlatformOpenAI, capability.ProviderTypeOAuth, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIResponses, true},
		{"chat to gemini", capability.PlatformGemini, capability.ProviderTypeAPIKey, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolGeminiGenerateContent, true},
		{"gemini", capability.PlatformGemini, capability.ProviderTypeAPIKey, protocol.ProtocolGeminiGenerateContent, protocol.ProtocolGeminiGenerateContent, true},
		{"images", capability.PlatformOpenAI, capability.ProviderTypeAPIKey, protocol.ProtocolImagesGenerations, protocol.ProtocolImagesGenerations, true},
		{"oauth images", capability.PlatformOpenAI, capability.ProviderTypeOAuth, protocol.ProtocolImagesGenerations, protocol.ProtocolOpenAIResponses, true},
		{"systemone", capability.PlatformJev, capability.ProviderTypeAPIKey, protocol.ProtocolSystemOne, protocol.ProtocolSystemOne, true},
		{"qoder conversion", capability.PlatformQoder, capability.ProviderTypeCosy, protocol.ProtocolOpenAIResponses, protocol.ProtocolQoderChat, true},
		{"grok chat lacks tester", capability.PlatformGrok, capability.ProviderTypeAPIKey, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolOpenAIChatCompletions, false},
		{"compact", capability.PlatformOpenAI, capability.ProviderTypeAPIKey, protocol.ProtocolResponsesCompact, protocol.ProtocolResponsesCompact, false},
		{"embeddings", capability.PlatformOpenAI, capability.ProviderTypeAPIKey, protocol.ProtocolEmbeddings, protocol.ProtocolEmbeddings, false},
		{"unknown", capability.PlatformOpenAI, capability.ProviderTypeAPIKey, "unknown", protocol.ProtocolOpenAIResponses, false},
		{"partial route", capability.PlatformOpenAI, capability.ProviderTypeAPIKey, protocol.ProtocolOpenAIResponses, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := ProviderSnapshot{Platform: tc.platform, Type: tc.kind, EnabledProtocols: []protocol.ProtocolID{tc.upstream}}
			route := TestProtocolRoute{ClientProtocol: tc.client, UpstreamProtocol: tc.upstream}
			require.Equal(t, tc.allowed, route.SupportsProvider(snapshot, ""))
			executed := false
			loader := &testLoaderStub{target: testTargetStub{info: TestTargetInfo{ProviderSnapshot: snapshot}, run: func(ctx context.Context, request PreparedTestRequest, sink TestEventSink) error {
				executed = true
				require.Equal(t, route, TestProtocolRouteFromContext(ctx))
				require.Equal(t, route, request.ProtocolRoute)
				return sink.Emit(ctx, TestEvent{Type: "test_complete", Success: true})
			}}}
			err := NewTestService(loader, TestOptions{}).Test(t.Context(), TestRequest{Model: "chosen", ProtocolRoute: route}, &testSinkStub{})
			require.Equal(t, tc.allowed, err == nil)
			require.Equal(t, tc.allowed, executed)
			snapshot.EnabledProtocols = nil
			require.False(t, route.SupportsProvider(snapshot, ""))
		})
	}
}

// TestGroupProbeOpenCodeRoutesFollowModelProtocol routes Chat and Gemini
// entries to an OpenCode provider whose aliased model declares Gemini. Only the
// declared protocol is testable, including through conversion, while unknown
// models and other enabled protocols fail before target execution.
func TestGroupProbeOpenCodeRoutesFollowModelProtocol(t *testing.T) {
	record := &Record{Platform: capability.PlatformOpenCode, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{
		"model_mapping":           map[string]any{"alias": "flash"},
		OpenCodeModelProtocolsKey: map[string]any{"payg": map[string]any{"flash": "gemini_generate_content"}},
	}}
	snapshot := record.RoutingSnapshot()
	for _, tc := range []struct {
		name     string              // route scenario name
		model    string              // model sent before provider mapping
		client   protocol.ProtocolID // selected client entry
		upstream protocol.ProtocolID // resolved upstream endpoint
		allowed  bool                // expected executor admission
	}{
		{"native gemini", "alias", protocol.ProtocolGeminiGenerateContent, protocol.ProtocolGeminiGenerateContent, true},
		{"chat to gemini", "alias", protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolGeminiGenerateContent, true},
		{"chat endpoint", "alias", protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolOpenAIChatCompletions, false},
		{"unknown model", "missing", protocol.ProtocolGeminiGenerateContent, protocol.ProtocolGeminiGenerateContent, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := TestProtocolRoute{ClientProtocol: tc.client, UpstreamProtocol: tc.upstream}
			require.Equal(t, tc.allowed, route.SupportsProvider(snapshot, tc.model))
			executed := false
			loader := &testLoaderStub{target: testTargetStub{info: TestTargetInfo{ProviderSnapshot: snapshot}, run: func(ctx context.Context, request PreparedTestRequest, sink TestEventSink) error {
				executed = true
				require.Equal(t, TestRouteDefault, request.Route)
				return sink.Emit(ctx, TestEvent{Type: "test_complete", Success: true})
			}}}
			err := NewTestService(loader, TestOptions{}).Test(t.Context(), TestRequest{Model: tc.model, ProtocolRoute: route}, &testSinkStub{})
			require.Equal(t, tc.allowed, err == nil)
			require.Equal(t, tc.allowed, executed)
		})
	}
}
