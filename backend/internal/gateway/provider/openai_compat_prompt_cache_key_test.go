package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// openai_compat_prompt_cache_key_test.go checks compatibility cache identity across turns and request representations.

// mustRawJSON wraps the supplied fixture bytes as json.RawMessage and marks
// the caller helper. It does not validate JSON, so tests supply the intended
// encoded content directly.
func mustRawJSON(t *testing.T, s string) json.RawMessage {
	t.Helper()
	return json.RawMessage(s)
}

// TestShouldAutoInjectPromptCacheKeyForCompat checks listed GPT-5 and Codex
// model identities against an ordinary GPT-4o name. Selected compatibility
// families qualify for automatic cache identity while that ordinary model is
// excluded.
func TestShouldAutoInjectPromptCacheKeyForCompat(t *testing.T) {
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.5"))
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.5-pro"))
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.4"))
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.4-mini"))
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.2"))
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.3"))
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.3-codex"))
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.3-codex-spark"))
	require.False(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-4o"))
}

// TestShouldAutoInjectPromptCacheKeyForCompat_GPT6AstraForms compares bare
// GPT-6 and GPT-6.x minor releases against vendor-prefixed names, multi-digit
// major numbers, and other families. Bare GPT-6 family models qualify while
// vendor-qualified or unrelated models remain excluded.
func TestShouldAutoInjectPromptCacheKeyForCompat_GPT6AstraForms(t *testing.T) {
	for _, model := range []string{
		"gpt-6",
		"gpt-6-astra",
		"gpt-6-terra",
		"gpt-6.1",
		"gpt-6.1-sol",
		"gpt-6.2-astra",
		"gpt-6.2-sol",
		"gpt-6.3-astra",
		"gpt-6-astra-2026-09-01",
		"gpt-6.8-luna",
	} {
		require.True(t, ShouldAutoInjectPromptCacheKeyForCompat(model), model)
	}

	for _, model := range []string{
		"openai/gpt-6-astra",
		"OPENAI/GPT-6_ASTRA",
		"provider/gpt-6-astra",
		"openai/gpt-6.3-astra",
		"gpt-60",
		"gpt-6.",
		"gpt-6.x-astra",
		"claude-sonnet-4-5",
		"gpt-4o",
	} {
		require.False(t, ShouldAutoInjectPromptCacheKeyForCompat(model), model)
	}
}

// TestDeriveCompatPromptCacheKey_ChatPrefix checks both derivation paths against
// the same opening messages, including histories that start before the first user.
func TestDeriveCompatPromptCacheKey_ChatPrefix(t *testing.T) {
	key := func(messages ...protocolopenai.ChatMessage) string {
		t.Helper()
		req := &protocolopenai.ChatCompletionsRequest{Model: "gpt-5.4", Messages: messages}
		body, err := json.Marshal(req)
		require.NoError(t, err)
		typed := DeriveCompatPromptCacheKey(req, "")
		require.NotEmpty(t, typed)
		require.Equal(t, typed, DeriveCompatPromptCacheKeyBytes(body, ""))
		return typed
	}
	system := protocolopenai.ChatMessage{Role: "system", Content: mustRawJSON(t, `"You are helpful."`)}
	developer := protocolopenai.ChatMessage{Role: "developer", Content: mustRawJSON(t, `[{"type":"text","text":"Keep it short."}]`)}
	user := protocolopenai.ChatMessage{Role: "user", Content: mustRawJSON(t, `"Hello"`)}
	reply := protocolopenai.ChatMessage{Role: "assistant", Content: mustRawJSON(t, `"Hi"`)}
	next := protocolopenai.ChatMessage{Role: "user", Content: mustRawJSON(t, `"Continue"`)}
	reminder := protocolopenai.ChatMessage{Role: "system", Content: mustRawJSON(t, `"This turn only."`)}
	revision := protocolopenai.ChatMessage{Role: "developer", Content: mustRawJSON(t, `"Use JSON."`)}

	// Preserve the existing wire identity for a plain system/user opening.
	require.Equal(t, "compat_cc_59bfe5151a3ff8c3", key(system, user))
	base := key(system, developer, user)
	require.Equal(t, base, key(system, developer, user, reply, reminder, revision, next))
	require.NotEqual(t, base, key(system, revision, user))
	require.NotEqual(t, base, key(reminder, developer, user))
	require.NotEqual(t, base, key(system, developer, next))
	require.NotEqual(t, key(developer, system, user), key(system, user))

	// Any non-instruction role ends the prefix, even before the first user.
	for _, role := range []string{"assistant", "tool"} {
		other := protocolopenai.ChatMessage{Role: role}
		require.Equal(t, key(system, user), key(system, other, reminder, revision, user))
		require.NotEqual(t, key(system, other, user), key(system, other, next))
		require.Equal(t, key(other, user), key(other, reminder, revision, user))
	}
}

// TestDeriveCompatPromptCacheKey_DiffersAcrossSessions creates two requests
// differing in first user content under the same model. The derived
// compatibility keys differ for those opening messages.
func TestDeriveCompatPromptCacheKey_DiffersAcrossSessions(t *testing.T) {
	req1 := &protocolopenai.ChatCompletionsRequest{
		Model: "gpt-5.4",
		Messages: []protocolopenai.ChatMessage{
			{Role: "user", Content: mustRawJSON(t, `"Question A"`)},
		},
	}
	req2 := &protocolopenai.ChatCompletionsRequest{
		Model: "gpt-5.4",
		Messages: []protocolopenai.ChatMessage{
			{Role: "user", Content: mustRawJSON(t, `"Question B"`)},
		},
	}

	k1 := DeriveCompatPromptCacheKey(req1, "gpt-5.4")
	k2 := DeriveCompatPromptCacheKey(req2, "gpt-5.4")
	require.NotEqual(t, k1, k2, "different first user messages should yield different keys")
}

// TestDeriveCompatPromptCacheKey_UsesResolvedSparkFamily derives keys for a
// plain Spark model and its padded vendor-prefixed identity. Both produce
// usable keys, and the different full mapped names produce different
// identities.
func TestDeriveCompatPromptCacheKey_UsesResolvedSparkFamily(t *testing.T) {
	req := &protocolopenai.ChatCompletionsRequest{
		Model: "gpt-5.3-codex-spark",
		Messages: []protocolopenai.ChatMessage{
			{Role: "user", Content: mustRawJSON(t, `"Question A"`)},
		},
	}

	k1 := DeriveCompatPromptCacheKey(req, "gpt-5.3-codex-spark")
	k2 := DeriveCompatPromptCacheKey(req, " openai/gpt-5.3-codex-spark ")
	require.NotEmpty(t, k1)
	require.NotEqual(t, k1, k2, "不同完整型号不能共享模型缓存身份")
}

// TestDeriveAnthropicCompatPromptCacheKey_StableAcrossLaterTurns extends an
// Anthropic request after fixed system and first user content. Ordinary
// compatibility derivation retains the same nonempty key despite appended
// later conversation turns.
func TestDeriveAnthropicCompatPromptCacheKey_StableAcrossLaterTurns(t *testing.T) {
	base := &protocolanthropic.AnthropicRequest{
		Model:  "claude-sonnet-4-5",
		System: mustRawJSON(t, `"You are helpful."`),
		Messages: []protocolanthropic.AnthropicMessage{
			{Role: "user", Content: mustRawJSON(t, `"Open repo"`)},
		},
	}
	extended := &protocolanthropic.AnthropicRequest{
		Model:  "claude-sonnet-4-5",
		System: mustRawJSON(t, `"You are helpful."`),
		Messages: []protocolanthropic.AnthropicMessage{
			{Role: "user", Content: mustRawJSON(t, `"Open repo"`)},
			{Role: "assistant", Content: mustRawJSON(t, `"Opened."`)},
			{Role: "user", Content: mustRawJSON(t, `"Run tests"`)},
		},
	}

	k1 := DeriveAnthropicCompatPromptCacheKey(base, "gpt-5.3-codex")
	k2 := DeriveAnthropicCompatPromptCacheKey(extended, "gpt-5.3-codex")
	require.NotEmpty(t, k1)
	require.Equal(t, k1, k2, "cache key should stay stable as later Claude Code turns append history")
}

// TestDeriveAnthropicCompatPromptCacheKey_UsesCacheControlAnchors uses
// ephemeral system/user text anchors and appends unanchored history. The key
// stays stable under anthropic-cache and differs from the ordinary
// compatibility prefix.
func TestDeriveAnthropicCompatPromptCacheKey_UsesCacheControlAnchors(t *testing.T) {
	base := &protocolanthropic.AnthropicRequest{
		Model: "claude-sonnet-4-5",
		System: mustRawJSON(t, `[
			{"type":"text","text":"project instructions","cache_control":{"type":"ephemeral"}}
		]`),
		Messages: []protocolanthropic.AnthropicMessage{
			{Role: "user", Content: mustRawJSON(t, `[
				{"type":"text","text":"repo anchor","cache_control":{"type":"ephemeral"}}
			]`)},
		},
	}
	extended := &protocolanthropic.AnthropicRequest{
		Model:  base.Model,
		System: base.System,
		Messages: []protocolanthropic.AnthropicMessage{
			base.Messages[0],
			{Role: "assistant", Content: mustRawJSON(t, `[{"type":"text","text":"Opened."}]`)},
			{Role: "user", Content: mustRawJSON(t, `[{"type":"text","text":"Run tests"}]`)},
		},
	}

	k1 := DeriveAnthropicCompatPromptCacheKey(base, "gpt-5.4")
	k2 := DeriveAnthropicCompatPromptCacheKey(extended, "gpt-5.4")
	require.NotEmpty(t, k1)
	require.Equal(t, k1, k2)
	require.True(t, strings.HasPrefix(k1, "anthropic-cache-"))
	require.False(t, strings.HasPrefix(k1, compatPromptCacheKeyPrefix))
}

// TestDerivePromptCacheKeyBytes_MatchesTypedHelpersAndPreservesStability checks
// raw JSON byte derivation against typed Chat and Anthropic helpers across multi-
// turn conversations. Both ordinary seeds and ephemeral cache-control anchors
// produce identical keys and stay invariant as later turns append history.
func TestDerivePromptCacheKeyBytes_MatchesTypedHelpersAndPreservesStability(t *testing.T) {
	chatTurn1 := []byte(`{` +
		`"model":"gpt-5.4",` +
		`"reasoning_effort":"high",` +
		`"tool_choice":"auto",` +
		`"tools":[{"type":"function","function":{"name":"bash","parameters":{"type":"object"}}}],` +
		`"messages":[{"role":"system","content":"You are helpful."},{"role":"user","content":"Hello"}]` +
		`}`)
	chatTurn2 := []byte(`{` +
		`"model":"gpt-5.4",` +
		`"reasoning_effort":"high",` +
		`"tool_choice":"auto",` +
		`"tools":[{"type":"function","function":{"name":"bash","parameters":{"type":"object"}}}],` +
		`"messages":[{"role":"system","content":"You are helpful."},{"role":"user","content":"Hello"},{"role":"assistant","content":"Hi"},{"role":"user","content":"Next"}]` +
		`}`)

	var typedChat protocolopenai.ChatCompletionsRequest
	require.NoError(t, json.Unmarshal(chatTurn1, &typedChat))
	expectedChatKey := DeriveCompatPromptCacheKey(&typedChat, "gpt-5.4")
	require.Equal(t, expectedChatKey, DeriveCompatPromptCacheKeyBytes(chatTurn1, "gpt-5.4"))
	require.Equal(t, expectedChatKey, DeriveCompatPromptCacheKeyBytes(chatTurn2, "gpt-5.4"))

	anthropicAnchored := []byte(`{` +
		`"model":"claude-sonnet-4-5",` +
		`"system":[{"type":"text","text":"project instructions","cache_control":{"type":"ephemeral"},"extra":9007199254740993}],` +
		`"messages":[` +
		`{"role":"user","content":[{"type":"text","text":"repo anchor","cache_control":{"type":"ephemeral"}}]},` +
		`{"role":"assistant","content":[{"type":"text","text":"cached reply","cache_control":{"type":"ephemeral"}}]},` +
		`{"role":"user","content":[{"type":"text","text":"ignored second user","cache_control":{"type":"ephemeral"}}]}` +
		`]` +
		`}`)
	var typedAnthropic protocolanthropic.AnthropicRequest
	require.NoError(t, json.Unmarshal(anthropicAnchored, &typedAnthropic))
	expectedAnchorKey := DeriveAnthropicCacheControlPromptCacheKey(&typedAnthropic)
	require.NotEmpty(t, expectedAnchorKey)
	require.Equal(t, expectedAnchorKey, DeriveAnthropicCacheControlPromptCacheKeyBytes(anthropicAnchored))
	require.Equal(t, expectedAnchorKey, DeriveAnthropicCompatPromptCacheKeyBytes(anthropicAnchored, "gpt-5.4"))
}

// TestDeriveGeminiCompatPromptCacheKeyBytes_StabilityAndEmptyGuards exercises
// multi-turn Gemini cache-key stability across text and media turns along with
// null systemInstruction and empty parts guards. Distinct non-text attachments
// must produce distinct keys, while empty or null anchors must return "".
func TestDeriveGeminiCompatPromptCacheKeyBytes_StabilityAndEmptyGuards(t *testing.T) {
	imgTurn1 := []byte(`{"contents":[{"role":"user","parts":[{"inline_data":{"mime_type":"image/png","data":"aGVsbG8="}}]}]}`)
	imgTurn2 := []byte(`{"contents":[{"role":"user","parts":[{"inline_data":{"mime_type":"image/png","data":"aGVsbG8="}}]},{"role":"model","parts":[{"text":"seen"}]},{"role":"user","parts":[{"text":"follow up"}]}]}`)
	otherImg := []byte(`{"contents":[{"role":"user","parts":[{"inline_data":{"mime_type":"image/png","data":"d29ybGQ="}}]}]}`)

	key1 := DeriveGeminiCompatPromptCacheKeyBytes(imgTurn1, "gpt-5.4")
	require.NotEmpty(t, key1)
	require.LessOrEqual(t, len(key1), 64)
	require.Equal(t, key1, DeriveGeminiCompatPromptCacheKeyBytes(imgTurn2, "gpt-5.4"))
	require.NotEqual(t, key1, DeriveGeminiCompatPromptCacheKeyBytes(otherImg, "gpt-5.4"))

	// Null systemInstruction and empty text/array parts must not produce a model-only collision key.
	emptyAnchor := []byte(`{"systemInstruction":null,"contents":[{"role":"user","parts":[{"text":""}]}]}`)
	require.Empty(t, DeriveGeminiCompatPromptCacheKeyBytes(emptyAnchor, "gpt-5.4"))

	// Empty leading parts skip forward to the first user turn carrying real content.
	skipEmptyTurn1 := []byte(`{"contents":[{"role":"user","parts":[]},{"role":"user","parts":[{"text":"real prompt"}]}]}`)
	skipEmptyTurn2 := []byte(`{"contents":[{"role":"user","parts":[]},{"role":"user","parts":[{"text":"real prompt"}]},{"role":"model","parts":[{"text":"ok"}]}]}`)
	keySkipped := DeriveGeminiCompatPromptCacheKeyBytes(skipEmptyTurn1, "gpt-5.4")
	require.NotEmpty(t, keySkipped)
	require.Equal(t, keySkipped, DeriveGeminiCompatPromptCacheKeyBytes(skipEmptyTurn2, "gpt-5.4"))
}
