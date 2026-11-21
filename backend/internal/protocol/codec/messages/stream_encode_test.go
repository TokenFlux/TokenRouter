package messages

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestStreamEncoderSemanticTerminalFlagsContiguousIndicesAndAbort verifies
// Semantic and Terminal SSE flags, deferred message_start usage embedding,
// contiguous zero-based block numbering across dropped parts, and mid-block error closure.
// Truncated streams ending with EventError must close any active block before
// emitting event: error so ValidateMessagesStream AllowAbnormal checks pass.
func TestStreamEncoderSemanticTerminalFlagsContiguousIndicesAndAbort(t *testing.T) {
	fiveMin := int64(30)
	oneHour := int64(20)
	events := []ir.Event{
		{
			Kind: ir.EventResponseStart,
			Response: &ir.ResponseMeta{
				ID:    "msg_stream_flags",
				Model: "gemini-2.5-pro",
			},
		},
		{
			Kind: ir.EventUsage,
			Usage: &ir.Usage{
				Input:        40,
				CacheRead:    10,
				CacheWrite:   50,
				CacheWrite5m: &fiveMin,
				CacheWrite1h: &oneHour,
				Output:       1,
				Speed:        "fast",
			},
		},
		// Empty PartText opens no wire block and consumes no index.
		{
			Kind:  ir.EventPartStart,
			Index: 0,
			Part:  &ir.Part{Kind: ir.PartText},
		},
		{
			Kind:  ir.EventPartEnd,
			Index: 0,
			Part:  &ir.Part{Kind: ir.PartText},
		},
		// One-shot PartReasoning opens wire index 0 and flushes signature_delta before stop.
		{
			Kind:  ir.EventPartStart,
			Index: 1,
			Part: &ir.Part{
				Kind:      ir.PartReasoning,
				Reasoning: &ir.Reasoning{},
			},
		},
		{
			Kind:  ir.EventPartEnd,
			Index: 1,
			Part: &ir.Part{
				Kind: ir.PartReasoning,
				Reasoning: &ir.Reasoning{
					Segments: []string{"Verify policy."},
					Token:    &ir.ReplayToken{Data: "EqQPolicySig"},
				},
			},
		},
		// Hosted PartToolCall is skipped without advancing wire block index.
		{
			Kind:  ir.EventPartStart,
			Index: 2,
			Part: &ir.Part{
				Kind: ir.PartToolCall,
				Call: &ir.ToolCall{
					CallID: "ws_1",
					Tool:   ir.ToolRef{Kind: ir.ToolHosted, Name: "web_search"},
				},
			},
		},
		{
			Kind:  ir.EventPartEnd,
			Index: 2,
			Part: &ir.Part{
				Kind: ir.PartToolCall,
				Call: &ir.ToolCall{
					CallID: "ws_1",
					Tool:   ir.ToolRef{Kind: ir.ToolHosted, Name: "web_search"},
				},
			},
		},
		// Custom PartToolCall opens wire index 1 and wraps free-form input as {"input":...}.
		{
			Kind:  ir.EventPartStart,
			Index: 3,
			Part: &ir.Part{
				Kind: ir.PartToolCall,
				Call: &ir.ToolCall{
					CallID: "",
					Tool:   ir.ToolRef{Kind: ir.ToolCustom, Name: "apply_patch"},
				},
			},
		},
		{
			Kind:  ir.EventPartEnd,
			Index: 3,
			Part: &ir.Part{
				Kind: ir.PartToolCall,
				Call: &ir.ToolCall{
					CallID:    "",
					Tool:      ir.ToolRef{Kind: ir.ToolCustom, Name: "apply_patch"},
					Arguments: "*** Begin Patch",
				},
			},
		},
		// PartRefusal opens wire index 2 lazily on first delta.
		{
			Kind:  ir.EventPartStart,
			Index: 4,
			Part:  &ir.Part{Kind: ir.PartRefusal},
		},
		{
			Kind:  ir.EventPartDelta,
			Index: 4,
			Delta: &ir.Delta{Text: "Cannot apply destructive patch."},
		},
		{
			Kind:  ir.EventPartEnd,
			Index: 4,
			Part:  &ir.Part{Kind: ir.PartRefusal, Text: "Cannot apply destructive patch."},
		},
		{
			Kind: ir.EventUsage,
			Usage: &ir.Usage{
				Input:        40,
				CacheRead:    10,
				CacheWrite:   50,
				CacheWrite5m: &fiveMin,
				CacheWrite1h: &oneHour,
				Output:       24,
				Speed:        "fast",
			},
		},
		{
			Kind:   ir.EventResponseEnd,
			Finish: &ir.Finish{Reason: ir.FinishContentFilter},
		},
	}

	view := ir.ClientView{
		Model:   "claude-sonnet-4-5",
		Runtime: newDeterministicRuntime(),
	}
	enc := NewStreamEncoder(view)
	var frames []sse.Frame
	var losses []ir.Loss
	for _, ev := range events {
		fBatch, lBatch, err := enc.Encode(ev)
		require.NoError(t, err)
		frames = append(frames, fBatch...)
		losses = append(losses, lBatch...)
	}

	// Trailing events after message_stop must be ignored cleanly.
	extraFrames, extraLosses, err := enc.Encode(ir.Event{
		Kind:  ir.EventPartDelta,
		Index: 4,
		Delta: &ir.Delta{Text: "late"},
	})
	require.NoError(t, err)
	require.Empty(t, extraFrames)
	require.Empty(t, extraLosses)

	require.Empty(t, testkit.ValidateMessagesStream(frames, testkit.GrammarOptions{}))
	require.Equal(t, "message_start", frames[0].Event)
	require.False(t, frames[0].Semantic)
	require.False(t, frames[0].Terminal)
	require.Contains(t, string(frames[0].Data), `"speed":"fast"`)
	require.Contains(t, string(frames[0].Data), `"ephemeral_5m_input_tokens":30`)

	// Check contiguous wire block indices 0 (thinking), 1 (tool_use), 2 (text refusal).
	rawSSE := string(formatSSEFrames(frames))
	require.Contains(t, rawSSE, `"index":0,"content_block":{"type":"thinking"`)
	require.Contains(t, rawSSE, `"index":1,"content_block":{"type":"tool_use"`)
	require.Contains(t, rawSSE, `"index":2,"content_block":{"type":"text"`)
	require.NotContains(t, rawSSE, `"index":3`)
	require.Contains(t, rawSSE, `"stop_reason":"refusal"`)
	require.Equal(t, "message_stop", frames[len(frames)-1].Event)
	require.False(t, frames[len(frames)-1].Semantic)
	require.True(t, frames[len(frames)-1].Terminal)
	require.Len(t, losses, 3)

	// Mid-block EventError closes open text block before emitting terminal event: error.
	errFrames, _ := encodeFullEventStream(t, view, []ir.Event{
		{Kind: ir.EventResponseStart, Response: &ir.ResponseMeta{ID: "msg_abort", Model: "claude-sonnet-4-5"}},
		{Kind: ir.EventPartStart, Index: 0, Part: &ir.Part{Kind: ir.PartText}},
		{Kind: ir.EventPartDelta, Index: 0, Delta: &ir.Delta{Text: "Streaming partial..."}},
		{Kind: ir.EventError, Err: &ir.StreamError{Type: "overloaded_error", Code: "overloaded", Message: "upstream overloaded"}},
	})
	require.Empty(t, testkit.ValidateMessagesStream(errFrames, testkit.GrammarOptions{AllowAbnormal: true}))
	require.Equal(t, "content_block_stop", errFrames[len(errFrames)-2].Event)
	require.Equal(t, "error", errFrames[len(errFrames)-1].Event)
	require.False(t, errFrames[len(errFrames)-1].Semantic)
	require.True(t, errFrames[len(errFrames)-1].Terminal)
}
