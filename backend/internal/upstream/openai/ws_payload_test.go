package openai

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// buildReplayTurnPayload creates turn user-history items containing itemBytes
// of filler each. Callers supply nonnegative sizes; the serialized full-history
// payload models store-disabled replay and can be allocated before memory
// measurements.
func buildReplayTurnPayload(turn, itemBytes int) []byte {
	var b strings.Builder
	_, _ = b.WriteString(`{"type":"response.create","model":"gpt-5.5","stream":true,"input":[`)
	filler := strings.Repeat("x", itemBytes)
	for i := 1; i <= turn; i++ {
		if i > 1 {
			_, _ = b.WriteString(",")
		}
		_, _ = fmt.Fprintf(&b, `{"type":"input_text","text":"turn-%d-%s"}`, i, filler)
	}
	_, _ = b.WriteString(`]}`)
	return []byte(b.String())
}

// TestOpenAIWSReplayStateBuildAllocationBounded checks replay processing across 128 growing turns.
// Payloads are allocated before measurement, so the bound covers parsing and history retention.
// Copying the full history per turn would add quadratic allocation.
func TestOpenAIWSReplayStateBuildAllocationBounded(t *testing.T) {
	const (
		turns     = 128
		itemBytes = 10 * 1024
	)

	payloads := make([][]byte, 0, turns)
	for turn := 1; turn <= turns; turn++ {
		payloads = append(payloads, buildReplayTurnPayload(turn, itemBytes))
	}

	var history []json.RawMessage
	historyExists := false
	delta := []json.RawMessage{json.RawMessage(`{"type":"function_call","id":"item_1","call_id":"call_1","name":"exec","arguments":"{}"}`)}

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	for turn := 1; turn <= turns; turn++ {
		items, exists, err := BuildOpenAIWSReplayInputSequence(history, historyExists, payloads[turn-1], turn > 1)
		require.NoError(t, err)
		require.True(t, exists)
		require.Len(t, items, turn)
		// Retain history with the collector delta as the ingress and bridge paths do.
		history = CombineOpenAIWSReplayItems(items, delta)
		historyExists = true
		// The next payload contains all user items but omits the collector item,
		// exercising the common prefix-comparison path on the next iteration.
		history = history[:len(history)-1]
	}

	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc

	// Sharing item bytes leaves room for slice and parser allocations. Copying each turn's
	// full history would allocate over 80 MiB (the sum of turn * 10 KiB),
	// which exceeds this limit.
	const maxAllocatedBytes = 32 * 1024 * 1024
	require.Lessf(
		t,
		allocated,
		uint64(maxAllocatedBytes),
		"replay 状态构建累计分配 %d bytes 超出上界，疑似回归为逐轮深拷贝",
		allocated,
	)
}

// TestApplyOpenAIWSRetryPayloadStrategy_KeepPromptCacheKey applies the
// optional-field strategy to a third retry attempt. It checks include removal
// while prompt_cache_key and text survive in the caller-owned payload.
func TestApplyOpenAIWSRetryPayloadStrategy_KeepPromptCacheKey(t *testing.T) {
	payload := map[string]any{
		"model":            "gpt-5.3-codex",
		"prompt_cache_key": "pcache_123",
		"include":          []any{"reasoning.encrypted_content"},
		"text": map[string]any{
			"verbosity": "low",
		},
		"tools": []any{map[string]any{"type": "function"}},
	}

	strategy, removed := ApplyWSRetryPayloadStrategy(payload, 3)
	require.Equal(t, "trim_optional_fields", strategy)
	require.Contains(t, removed, "include")
	require.NotContains(t, removed, "prompt_cache_key")
	require.Equal(t, "pcache_123", payload["prompt_cache_key"])
	require.NotContains(t, payload, "include")
	require.Contains(t, payload, "text")
}

// TestApplyOpenAIWSRetryPayloadStrategy_AttemptSixKeepsSemanticFields supplies
// history-relevant request fields on a sixth attempt. It checks include removal
// while cache identity, instructions, tools, tool choice, parallel tool calls,
// and text remain.
func TestApplyOpenAIWSRetryPayloadStrategy_AttemptSixKeepsSemanticFields(t *testing.T) {
	payload := map[string]any{
		"prompt_cache_key":    "pcache_456",
		"instructions":        "long instructions",
		"tools":               []any{map[string]any{"type": "function"}},
		"parallel_tool_calls": true,
		"tool_choice":         "auto",
		"include":             []any{"reasoning.encrypted_content"},
		"text":                map[string]any{"verbosity": "high"},
	}

	strategy, removed := ApplyWSRetryPayloadStrategy(payload, 6)
	require.Equal(t, "trim_optional_fields", strategy)
	require.Contains(t, removed, "include")
	require.NotContains(t, removed, "prompt_cache_key")
	require.Equal(t, "pcache_456", payload["prompt_cache_key"])
	require.Contains(t, payload, "instructions")
	require.Contains(t, payload, "tools")
	require.Contains(t, payload, "tool_choice")
	require.Contains(t, payload, "parallel_tool_calls")
	require.Contains(t, payload, "text")
}

// TestOpenAIWSRawPayloadVideoToolContinuation exercises raw WebSocket payload
// continuation checks on client video tool outputs. Uncovered video outputs
// must trigger continuation requirements while matching call items satisfy
// coverage and survive historical replay sanitization.
func TestOpenAIWSRawPayloadVideoToolContinuation(t *testing.T) {
	uncovered := []byte(`{"type":"response.create","model":"gpt-6.3-astra","store":false,"input":[{"type":"video_read_call_output","call_id":"call_vid_1","output":{"frames":[]}}]}`)
	require.True(t, OpenAIWSRawPayloadHasToolCallOutput(uncovered))
	items, exists, err := BuildOpenAIWSReplayInputSequence(nil, false, uncovered, false)
	require.NoError(t, err)
	require.True(t, exists)
	require.True(t, OpenAIWSRawItemsHasFunctionCallOutput(items))
	require.False(t, OpenAIWSRawItemsHaveToolCallContextForOutputs(items))

	history := []json.RawMessage{
		json.RawMessage(`{"type":"video_read_call","call_id":"call_vid_1","video_id":"vid_1"}`),
		json.RawMessage(`{"type":"video_metadata_call","call_id":"call_vid_unpaired","video_id":"vid_2"}`),
	}
	sanitized := SanitizeOpenAIWSHistoricalReplayToolCalls(history, items)
	require.Len(t, sanitized, 1)
	combined := CombineOpenAIWSReplayItems(sanitized, items)
	require.True(t, OpenAIWSRawItemsHaveToolCallContextForOutputs(combined))
}
