package openai

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// server_tool_use_scenario_test.go verifies extraction and accumulation of DeepSeek
// server_tool_use counters across Responses, Chat Completions, and streaming
// usage observations.

// TestOpenAIServerToolUseExtraction checks gjson parsing, non-zero merging, and
// UsageAccumulator retention of tool_search, tool_fetch, and tool_image_search.
func TestOpenAIServerToolUseExtraction(t *testing.T) {
	raw := gjson.Parse(`{
		"input_tokens": 120,
		"output_tokens": 45,
		"server_tool_use": {
			"tool_search": 2,
			"tool_fetch": 3,
			"tool_image_search": 1
		}
	}`)
	parsed, ok := OpenAIUsageFromGJSON(raw)
	require.True(t, ok)
	require.Equal(t, protocol.ServerToolUse{Search: 2, Fetch: 3, ImageSearch: 1}, parsed.ServerToolUse)

	// MergeOpenAIUsageNonZero retains positive counts without overwriting with zeros.
	var merged ForwardUsage
	MergeOpenAIUsageNonZero(&merged, parsed)
	MergeOpenAIUsageNonZero(&merged, ForwardUsage{InputTokens: 120, OutputTokens: 45})
	require.Equal(t, protocol.ServerToolUse{Search: 2, Fetch: 3, ImageSearch: 1}, merged.ServerToolUse)

	// UsageAccumulator preserves server_tool_use from terminal Responses usage events.
	var acc UsageAccumulator
	acc.Observe([]byte(raw.Raw))
	got := acc.ForwardUsage()
	require.Equal(t, protocol.ServerToolUse{Search: 2, Fetch: 3, ImageSearch: 1}, got.ServerToolUse)
}

// TestOpenAIServerToolUseStreamingEdgeCases exercises terminal SSE usage frames
// that omit server_tool_use or report zero tokens alongside positive tool calls.
// It verifies that ParseSSEUsageBytes, ParseSSEUsageBytesWithType,
// IsExplicitZeroOpenAIUsage, and UsageAccumulator preserve server_tool_use counts.
func TestOpenAIServerToolUseStreamingEdgeCases(t *testing.T) {
	t.Run("ParseSSEUsageBytes preserves server_tool_use when terminal frame omits it", func(t *testing.T) {
		var usage ForwardUsage
		ParseSSEUsageBytes([]byte(`{"type":"response.in_progress","response":{"usage":{"input_tokens":10,"output_tokens":5,"server_tool_use":{"tool_search":2,"tool_fetch":1}}}}`), &usage)
		ParseSSEUsageBytes([]byte(`{"type":"response.completed","response":{"usage":{"input_tokens":100,"output_tokens":40}}}`), &usage)
		require.Equal(t, 100, usage.InputTokens)
		require.Equal(t, 40, usage.OutputTokens)
		require.Equal(t, protocol.ServerToolUse{Search: 2, Fetch: 1}, usage.ServerToolUse)
	})

	t.Run("ParseSSEUsageBytesWithType preserves and merges server_tool_use on terminal frames", func(t *testing.T) {
		var usage ForwardUsage
		require.True(t, ParseSSEUsageBytesWithType([]byte(`{"type":"response.in_progress","response":{"usage":{"input_tokens":10,"output_tokens":5,"server_tool_use":{"tool_search":3}}}}`), "", &usage))
		require.True(t, ParseSSEUsageBytesWithType([]byte(`{"type":"response.completed","response":{"usage":{"input_tokens":80,"output_tokens":20}}}`), "", &usage))
		require.Equal(t, 80, usage.InputTokens)
		require.Equal(t, 20, usage.OutputTokens)
		require.Equal(t, protocol.ServerToolUse{Search: 3}, usage.ServerToolUse)

		var zeroTokenTerminal ForwardUsage
		require.True(t, ParseSSEUsageBytesWithType([]byte(`{"type":"response.in_progress","response":{"usage":{"input_tokens":50,"output_tokens":10}}}`), "", &zeroTokenTerminal))
		require.True(t, ParseSSEUsageBytesWithType([]byte(`{"type":"response.completed","response":{"usage":{"input_tokens":0,"output_tokens":0,"server_tool_use":{"tool_fetch":2}}}}`), "", &zeroTokenTerminal))
		require.Equal(t, 50, zeroTokenTerminal.InputTokens)
		require.Equal(t, 10, zeroTokenTerminal.OutputTokens)
		require.Equal(t, protocol.ServerToolUse{Fetch: 2}, zeroTokenTerminal.ServerToolUse)
	})

	t.Run("UsageAccumulator and IsExplicitZeroOpenAIUsage do not treat tool calls as zero reset", func(t *testing.T) {
		zeroTokenWithTool := `{"input_tokens":0,"output_tokens":0,"total_tokens":0,"server_tool_use":{"tool_search":1,"tool_image_search":2}}`
		raw := gjson.Parse(zeroTokenWithTool)
		parsed, ok := OpenAIUsageFromGJSON(raw)
		require.True(t, ok)
		require.False(t, IsExplicitZeroOpenAIUsage(raw, parsed))

		var acc UsageAccumulator
		acc.Observe([]byte(zeroTokenWithTool))
		require.Equal(t, protocol.ServerToolUse{Search: 1, ImageSearch: 2}, acc.ForwardUsage().ServerToolUse)
	})
}
