package protocol

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDisableMessagesThinkingBytes exercises top-level thinking deletion and
// dependent clear_thinking_20251015 cleanup across absent, empty, mixed,
// sibling-key, reordered, escaped, invalid-UTF-8, and malformed inputs.
func TestDisableMessagesThinkingBytes(t *testing.T) {
	t.Run("no top-level thinking leaves context_management untouched", func(t *testing.T) {
		input := []byte(`{"context_management":{"edits":[{"type":"clear_thinking_20251015"}]},"messages":[{"role":"user","content":"thinking"}]}`)
		out, changed := DisableMessagesThinkingBytes(input)
		assert.False(t, changed)
		assert.Equal(t, input, out)
	})

	t.Run("no context_management deletes only thinking and preserves 64-bit integers and invalid UTF-8", func(t *testing.T) {
		input := []byte("{\"thinking\":{\"type\":\"enabled\",\"budget_tokens\":1024},\"seq\":9007199254740993,\"messages\":[{\"role\":\"user\",\"content\":\"hi \xff\"}]}")
		out, changed := DisableMessagesThinkingBytes(input)
		require.True(t, changed)
		assert.NotContains(t, string(out), `"thinking"`)
		assert.Contains(t, string(out), `"seq":9007199254740993`)
		assert.Contains(t, string(out), `"messages"`)
	})

	t.Run("empty edits and unrelated edits remain intact when thinking is removed", func(t *testing.T) {
		emptyEdits := []byte(`{"thinking":{"type":"adaptive"},"context_management":{"edits":[]},"messages":[]}`)
		out, changed := DisableMessagesThinkingBytes(emptyEdits)
		require.True(t, changed)
		assert.Equal(t, `{"context_management":{"edits":[]},"messages":[]}`, string(out))

		otherEdit := []byte(`{"thinking":{"type":"adaptive"},"context_management":{"edits":[{"type":"other_strategy","id":9007199254740995}]},"messages":[]}`)
		out, changed = DisableMessagesThinkingBytes(otherEdit)
		require.True(t, changed)
		assert.Equal(t, `{"context_management":{"edits":[{"type":"other_strategy","id":9007199254740995}]},"messages":[]}`, string(out))
	})

	t.Run("sole clear_thinking edit removes context_management even before thinking", func(t *testing.T) {
		input := []byte(`{"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},"messages":[],"thinking":{"type":"enabled"}}`)
		out, changed := DisableMessagesThinkingBytes(input)
		require.True(t, changed)
		assert.Equal(t, `{"messages":[]}`, string(out))
	})

	t.Run("sibling context_management key stays when edits becomes empty", func(t *testing.T) {
		input := []byte(`{"thinking":{"type":"enabled"},"context_management":{"edits":[{"type":"clear_thinking_20251015"}],"keep_flag":true},"messages":[]}`)
		out, changed := DisableMessagesThinkingBytes(input)
		require.True(t, changed)
		assert.Equal(t, `{"context_management":{"keep_flag":true},"messages":[]}`, string(out))
	})

	t.Run("mixed edits drop only clear_thinking_20251015 and preserve raw sibling order", func(t *testing.T) {
		input := []byte(`{"thinking":{"type":"enabled"},"context_management":{"edits":[{"type":"clear_thinking_20251015"},{"type":"other_strategy","param":1}]},"messages":[]}`)
		out, changed := DisableMessagesThinkingBytes(input)
		require.True(t, changed)
		assert.Equal(t, `{"context_management":{"edits":[{"type":"other_strategy","param":1}]},"messages":[]}`, string(out))
	})

	t.Run("escaped thinking key is removed with dependent edit", func(t *testing.T) {
		input := []byte(`{"\u0074hinking":{"type":"enabled"},"context_management":{"edits":[{"type":"clear_thinking_20251015"}]},"messages":[]}`)
		out, changed := DisableMessagesThinkingBytes(input)
		require.True(t, changed)
		assert.Equal(t, `{"messages":[]}`, string(out))
	})

	t.Run("duplicate keys and malformed payloads return unchanged", func(t *testing.T) {
		for _, bad := range [][]byte{
			nil,
			[]byte(`[]`),
			[]byte(`{"thinking":1,"thinking":2}`),
			[]byte(`{"thinking":1} trailing`),
			[]byte(`{"thinking":`),
		} {
			out, changed := DisableMessagesThinkingBytes(bad)
			assert.False(t, changed)
			assert.Equal(t, bad, out)
		}
	})
}

// TestStripResponsesReasoningReplayStateAndFollower checks the shared Responses
// reasoning stripping rules for follower detection, null content cleanup, empty
// summary/content rejection, string content retention, and store:false id drop.
func TestStripResponsesReasoningReplayStateAndFollower(t *testing.T) {
	items := []jsontext.Value{
		jsontext.Value(`{"type":"reasoning","id":"r0"}`),
		jsontext.Value(`{"type":"reasoning","id":"r1"}`),
		jsontext.Value(`{"role":"assistant","content":"ok"}`),
		jsontext.Value(`{"type":"reasoning","id":"r3"}`),
		jsontext.Value(`{"type":"user","role":"user","content":"next"}`),
		jsontext.Value(`{"type":"reasoning","id":"r5"}`),
		jsontext.Value(`{"type":"custom_tool_call","call_id":"c1","name":"apply_patch"}`),
		jsontext.Value(`{"type":"reasoning","id":"r7"}`),
	}
	assert.True(t, ResponsesReasoningHasFollower(items, 0))
	assert.True(t, ResponsesReasoningHasFollower(items, 1))
	assert.False(t, ResponsesReasoningHasFollower(items, 3))
	assert.True(t, ResponsesReasoningHasFollower(items, 5))
	assert.False(t, ResponsesReasoningHasFollower(items, 7))

	// Unchanged reasoning item without encrypted_content or null content stays verbatim.
	plain := jsontext.Value(`{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"ok"}],"content":"body"}`)
	rebuilt, changed, keep, err := StripResponsesReasoningReplayState(plain, true, true)
	require.NoError(t, err)
	assert.False(t, changed)
	assert.True(t, keep)
	assert.Equal(t, plain, rebuilt)

	// Stripping ciphertext removes null content and id under store:false while preserving non-empty summary.
	withNull := jsontext.Value(`{"type":"reasoning","id":"rs_2","summary":[{"type":"summary_text","text":"kept"}],"content":null,"encrypted_content":"enc"}`)
	rebuilt, changed, keep, err = StripResponsesReasoningReplayState(withNull, true, true)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.True(t, keep)
	assert.Equal(t, `{"type":"reasoning","summary":[{"type":"summary_text","text":"kept"}]}`, string(rebuilt))

	// Without a follower, or with only blank text / whitespace string, the reasoning item is dropped.
	rebuilt, changed, keep, err = StripResponsesReasoningReplayState(withNull, false, false)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.False(t, keep)
	assert.Nil(t, rebuilt)

	blankSummary := jsontext.Value(`{"type":"reasoning","summary":[{"type":"summary_text","text":""}],"content":"   ","encrypted_content":"enc"}`)
	_, changed, keep, err = StripResponsesReasoningReplayState(blankSummary, false, true)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.False(t, keep)
}
