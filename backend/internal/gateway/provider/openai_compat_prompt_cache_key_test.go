package provider

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

type chatCompletionsRequestFixture struct {
	Model    string               `json:"model"`
	Messages []chatMessageFixture `json:"messages"`
}

type chatMessageFixture struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content,omitempty"`
}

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

// TestDeriveCompatPromptCacheKey_ChatPrefix checks byte derivation against
// the same opening messages, including histories that start before the first user.
func TestDeriveCompatPromptCacheKey_ChatPrefix(t *testing.T) {
	key := func(messages ...chatMessageFixture) string {
		t.Helper()
		req := &chatCompletionsRequestFixture{Model: "gpt-5.4", Messages: messages}
		body, err := json.Marshal(req)
		require.NoError(t, err)
		got := DeriveCompatPromptCacheKeyBytes(body, "")
		require.NotEmpty(t, got)
		return got
	}
	system := chatMessageFixture{Role: "system", Content: mustRawJSON(t, `"You are helpful."`)}
	developer := chatMessageFixture{Role: "developer", Content: mustRawJSON(t, `[{"type":"text","text":"Keep it short."}]`)}
	user := chatMessageFixture{Role: "user", Content: mustRawJSON(t, `"Hello"`)}
	reply := chatMessageFixture{Role: "assistant", Content: mustRawJSON(t, `"Hi"`)}
	next := chatMessageFixture{Role: "user", Content: mustRawJSON(t, `"Continue"`)}
	reminder := chatMessageFixture{Role: "system", Content: mustRawJSON(t, `"This turn only."`)}
	revision := chatMessageFixture{Role: "developer", Content: mustRawJSON(t, `"Use JSON."`)}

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
		other := chatMessageFixture{Role: role}
		require.Equal(t, key(system, user), key(system, other, reminder, revision, user))
		require.NotEqual(t, key(system, other, user), key(system, other, next))
		require.Equal(t, key(other, user), key(other, reminder, revision, user))
	}
}

// TestDeriveCompatPromptCacheKey_DiffersAcrossSessions creates two requests
// differing in first user content under the same model. The derived
// compatibility keys differ for those opening messages.
func TestDeriveCompatPromptCacheKey_DiffersAcrossSessions(t *testing.T) {
	b1, err := json.Marshal(&chatCompletionsRequestFixture{
		Model:    "gpt-5.4",
		Messages: []chatMessageFixture{{Role: "user", Content: mustRawJSON(t, `"Question A"`)}},
	})
	require.NoError(t, err)
	b2, err := json.Marshal(&chatCompletionsRequestFixture{
		Model:    "gpt-5.4",
		Messages: []chatMessageFixture{{Role: "user", Content: mustRawJSON(t, `"Question B"`)}},
	})
	require.NoError(t, err)

	k1 := DeriveCompatPromptCacheKeyBytes(b1, "gpt-5.4")
	k2 := DeriveCompatPromptCacheKeyBytes(b2, "gpt-5.4")
	require.NotEqual(t, k1, k2, "different first user messages should yield different keys")
}

// TestDeriveCompatPromptCacheKey_UsesResolvedSparkFamily derives keys for a
// plain Spark model and its padded vendor-prefixed identity. Both produce
// usable keys, and the different full mapped names produce different
// identities.
func TestDeriveCompatPromptCacheKey_UsesResolvedSparkFamily(t *testing.T) {
	b, err := json.Marshal(&chatCompletionsRequestFixture{
		Model:    "gpt-5.3-codex-spark",
		Messages: []chatMessageFixture{{Role: "user", Content: mustRawJSON(t, `"Question A"`)}},
	})
	require.NoError(t, err)

	k1 := DeriveCompatPromptCacheKeyBytes(b, "gpt-5.3-codex-spark")
	k2 := DeriveCompatPromptCacheKeyBytes(b, " openai/gpt-5.3-codex-spark ")
	require.NotEmpty(t, k1)
	require.NotEqual(t, k1, k2, "不同完整型号不能共享模型缓存身份")
}

// TestDerivePromptCacheKeyBytes_MatchesTypedHelpersAndPreservesStability checks
// raw JSON byte derivation stability across multi-turn conversations and parity
// with Anthropic cache-control anchor hashing.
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

	expectedChatKey := DeriveCompatPromptCacheKeyBytes(chatTurn1, "gpt-5.4")
	require.NotEmpty(t, expectedChatKey)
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
	anthropicAnchoredTurn1 := []byte(`{` +
		`"model":"claude-sonnet-4-5",` +
		`"system":[{"type":"text","text":"project instructions","cache_control":{"type":"ephemeral"},"extra":9007199254740993}],` +
		`"messages":[` +
		`{"role":"user","content":[{"type":"text","text":"repo anchor","cache_control":{"type":"ephemeral"}}]},` +
		`{"role":"assistant","content":[{"type":"text","text":"cached reply","cache_control":{"type":"ephemeral"}}]}` +
		`]` +
		`}`)
	sum := sha256.Sum256([]byte("anthropic-cache:system:project instructions\nassistant:cached reply\nuser_anchor:repo anchor"))
	expectedAnchorKey := fmt.Sprintf("anthropic-cache-%x", sum[:16])
	require.Equal(t, expectedAnchorKey, DeriveAnthropicCacheControlPromptCacheKeyBytes(anthropicAnchoredTurn1))
	require.Equal(t, expectedAnchorKey, DeriveAnthropicCacheControlPromptCacheKeyBytes(anthropicAnchored))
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
