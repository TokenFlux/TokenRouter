package httpapi

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// TestAllowOpenAICompatibleMessagesDispatchUsesProtocolCollectionForTextAPIKeys
// checks nil input and group protocol collections in the listed Kimi, Zhipu,
// and DeepSeek cases. It checks Messages admission only for the nil or
// explicitly allowed group fixtures.
func TestAllowOpenAICompatibleMessagesDispatchUsesProtocolCollectionForTextAPIKeys(t *testing.T) {
	require.True(t, allowsMessages(nil))
	for _, platform := range []string{capability.PlatformKimi, capability.PlatformZhipu, capability.PlatformDeepseek} {
		disabled := &apikey.APIKey{Group: &routing.Group{}}
		require.False(t, allowsMessages(disabled), platform)

		enabled := &apikey.APIKey{Group: &routing.Group{
			AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages},
		}}
		require.True(t, allowsMessages(enabled), platform)
	}
}

// TestMessagesProviderModelKeepsGroupMapping passes three group-mapped model
// strings through Messages provider-layer resolution. It checks each exact
// value so this step does not remap the listed models.
func TestMessagesProviderModelKeepsGroupMapping(t *testing.T) {
	require.Equal(t, "group-model", ResolveOpenAIMessagesProviderLayerModel("group-model"))
	require.Equal(t, "claude-sonnet-4-6", ResolveOpenAIMessagesProviderLayerModel("claude-sonnet-4-6"))
	require.Equal(t, "gpt-5.4-high", ResolveOpenAIMessagesProviderLayerModel("gpt-5.4-high"))
}

// TestOpenAITextHTTPPreludeErrorOrder injects authentication, protocol,
// parsing, owner and image failures across text entries. It checks their
// status, output and observed ordering, including the different stream-field
// acceptance in Messages and Chat.
func TestOpenAITextHTTPPreludeErrorOrder(t *testing.T) {
	t.Run("credential rejection does not read body", func(t *testing.T) {
		_, h, c, w, r := newOpenAITextEntryProbe(t, `broken`)
		c.Set(string(keyhttp.ContextKeyAPIKey), nil)
		h.Responses(c)
		require.Equal(t, 401, w.Code)
		require.Zero(t, r.reads)
	})
	t.Run("messages policy precedes body and dependencies", func(t *testing.T) {
		p, h, c, w, r := newOpenAITextEntryProbe(t, `broken`)
		p.key.Group = &routing.Group{}
		h.bindings.Dependencies = gatewayhttp.OpenAIDependencies{}
		h.Messages(c)
		require.Equal(t, 403, w.Code)
		require.Zero(t, r.reads)
		require.Empty(t, p.events)
	})
	t.Run("responses keepalive begins before JSON validation", func(t *testing.T) {
		p, h, c, w, _ := newOpenAITextEntryProbe(t, `broken`)
		originalWriter := c.Writer
		gatewayhttp.MarkOpenAICompactClientStream(c)
		h.options.CompactKeepaliveInterval = time.Hour
		h.Responses(c)
		require.Equal(t, 400, w.Code)
		require.Contains(t, w.Body.String(), "Failed to parse request body")
		require.Contains(t, c.Keys, "openai_compact_sse_keepalive")
		require.Same(t, originalWriter, c.Writer)
		require.NotContains(t, p.events, "plan")
	})
	t.Run("owner denial precedes moderation and slot", func(t *testing.T) {
		p, h, c, w, _ := newOpenAITextEntryProbe(t, `{"model":"gpt-5","previous_response_id":"resp_private","input":"hi"}`)
		h.bindings.ResponseOwner = nil
		h.Responses(c)
		require.Equal(t, 400, w.Code)
		require.Contains(t, w.Body.String(), "not available for this user")
		require.NotContains(t, p.events, "moderate")
		require.NotContains(t, p.events, "user-slot")
	})
	t.Run("chat defers model capability until final route", func(t *testing.T) {
		p, h, c, w, _ := newOpenAITextEntryProbe(t, `{"model":"gpt-image-1","messages":[]}`)

		h.ChatCompletions(c)
		require.Equal(t, 200, w.Code)
		require.Contains(t, p.events, "moderate")
		require.Contains(t, p.events, "plan")
	})
	t.Run("messages keeps permissive stream while chat rejects", func(t *testing.T) {
		p, h, c, w, _ := newOpenAITextEntryProbe(t, `{"model":"gpt-5","stream":"true","messages":[]}`)
		h.Messages(c)
		require.Equal(t, 200, w.Code)
		require.NotNil(t, p.call)
		require.True(t, p.call.reqStream)
		_, h, c, w, _ = newOpenAITextEntryProbe(t, `{"model":"gpt-5","stream":"true","messages":[]}`)
		h.ChatCompletions(c)
		require.Equal(t, 400, w.Code)
		require.Contains(t, w.Body.String(), "invalid stream field type")
	})
}

// TestOpenAITextHTTPWaitAndSnapshot records entry callbacks around user-slot
// waiting and execution for all three protocols. It checks release and
// eligibility ordering, cancellation and failed rechecks, plus Responses
// hashing before reasoning rewriting.
func TestOpenAITextHTTPWaitAndSnapshot(t *testing.T) {
	for _, entry := range []string{"responses", "messages", "chat"} {
		t.Run(entry, func(t *testing.T) {
			p, h, c, w, _ := newOpenAITextEntryProbe(t, `{"model":"gpt-5","input":"hi","messages":[]}`)
			run := h.Responses
			if entry == "messages" {
				run = h.Messages
			}
			if entry == "chat" {
				run = h.ChatCompletions
			}
			run(c)
			require.Equal(t, 200, w.Code)
			require.NotNil(t, p.call)
			assertOpenAITextEventBefore(t, p.events, "user-slot", "eligibility")
			assertOpenAITextEventBefore(t, p.events, "eligibility", "cyber-check")
			assertOpenAITextEventBefore(t, p.events, "cyber-check", "execution")
			assertOpenAITextEventBefore(t, p.events, "execution", "user-release")
			if entry == "chat" {
				assertOpenAITextEventBefore(t, p.events, "plan", "moderate")
			} else {
				assertOpenAITextEventBefore(t, p.events, "moderate", "plan")
			}
		})
	}
	t.Run("failed recheck releases without session execution", func(t *testing.T) {
		p, h, c, _, _ := newOpenAITextEntryProbe(t, `{"model":"gpt-5","input":"hi"}`)
		p.eligibility = errors.New("unavailable")
		h.Responses(c)
		require.Contains(t, p.events, "user-release")
		require.NotContains(t, p.events, "execution")
		require.NotContains(t, p.events, "cyber-check")
	})
	t.Run("wait cancellation does not recheck or execute", func(t *testing.T) {
		p, h, c, _, _ := newOpenAITextEntryProbe(t, `{"model":"gpt-5","input":"hi"}`)
		p.canceled = true
		h.Responses(c)
		require.NotContains(t, p.events, "eligibility")
		require.NotContains(t, p.events, "execution")
	})
	t.Run("responses hashes prompt before reasoning rewrite", func(t *testing.T) {
		original := `{"model":"gpt-5","input":"hi","reasoning":{"effort":"high"}}`
		p, h, c, _, _ := newOpenAITextEntryProbe(t, original)
		p.key.Group = &routing.Group{MaxReasoningEffort: "low"}
		h.Responses(c)
		require.NotNil(t, p.call)
		require.Equal(t, []byte(original), p.call.sessionHashBody)
		require.Equal(t, []byte(original), p.call.body)
		require.Contains(t, string(p.call.forwardBody), `"effort":"low"`)
		require.False(t, p.call.responsesCodexClient)
		require.False(t, p.call.responsesImageIntent)
	})
}
