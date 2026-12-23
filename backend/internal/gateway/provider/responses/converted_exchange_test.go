package responses

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// converted_exchange_test.go checks request identity across source protocols
// and verifies that explicit client headers outrank stored continuation data.

// TestConvertedSessionOwnership exercises the common request preparation with
// both raw cache keys and already-isolated keys from a credential retry.
func TestConvertedSessionOwnership(t *testing.T) {
	const key = "client-key"
	plan := ConversionPlan{APIKeyID: 7, IdentityNamespace: "account"}
	isolated := upstream.GenerateSessionUUID(openai.IsolateOpenAIUpstreamSessionID(plan.APIKeyID, plan.IdentityNamespace, key))
	for _, tc := range []struct {
		name                                    string
		source                                  protocol.ProtocolID
		platform                                string
		isolated, conversation                  bool
		wantSession, wantConversation, wantTurn string
	}{
		{"messages with conversation", protocol.ProtocolAnthropicMessages, "openai", false, true, isolated, isolated, "pinned"},
		{"messages without conversation", protocol.ProtocolAnthropicMessages, "openai", false, false, isolated, "", "pinned"},
		{"grok owns both headers", protocol.ProtocolAnthropicMessages, "grok", false, true, "grok-session", "original", "pinned"},
		{"chat", protocol.ProtocolOpenAIChatCompletions, "openai", false, false, isolated, "original", "pinned"},
		{"gemini isolated", protocol.ProtocolGeminiGenerateContent, "openai", true, false, upstream.GenerateSessionUUID(key), "original", "pinned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := convertedAttempt{cacheKey: key, plan: plan, turnState: "stored"}
			a.input.Source = tc.source
			a.input.CacheIsolated = tc.isolated
			a.input.Profile.Platform = tc.platform
			a.input.Profile.UsesCodex = tc.platform == "openai"
			a.plan.HasConversationID = tc.conversation
			req := &http.Request{Header: make(http.Header)}
			req.Header.Set("session_id", "grok-session")
			req.Header.Set("conversation_id", "original")
			req.Header.Set("x-codex-turn-state", "pinned")
			a.applySession(req)
			require.Equal(t, tc.wantSession, req.Header.Get("session_id"))
			require.Equal(t, tc.wantConversation, req.Header.Get("conversation_id"))
			require.Equal(t, tc.wantTurn, req.Header.Get("x-codex-turn-state"))
		})
	}
}
