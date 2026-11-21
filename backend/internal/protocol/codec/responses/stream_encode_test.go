package responses

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestStreamEncoderHasPrefixSuffixGuardAndSemanticFlags exercises StreamEncoder
// on mismatched versus extending EventPartEnd tool-argument snapshots. Non-prefix
// final snapshots must not emit corrupted suffix deltas, argument deltas must
// omit name fields, and Semantic/Terminal flags must match frame roles.
func TestStreamEncoderHasPrefixSuffixGuardAndSemanticFlags(t *testing.T) {
	events := []ir.Event{
		{Kind: ir.EventResponseStart, Response: &ir.ResponseMeta{ID: "resp_guard", Model: "gpt-5", CreatedAt: 1760000000}},
		{
			Kind:  ir.EventPartStart,
			Index: 0,
			Part:  &ir.Part{Kind: ir.PartToolCall, ID: "fc_1", Call: &ir.ToolCall{CallID: "call_1", Tool: ir.ToolRef{Kind: ir.ToolFunction, Name: "lookup"}}},
		},
		{Kind: ir.EventPartDelta, Index: 0, Delta: &ir.Delta{Arguments: `{ "a" : 1 }`}},
		{
			Kind:  ir.EventPartEnd,
			Index: 0,
			// Compacted final snapshot has a different prefix than the spaced delta;
			// strings.HasPrefix must prevent appending a corrupted suffix delta.
			Part: &ir.Part{Kind: ir.PartToolCall, ID: "fc_1", Call: &ir.ToolCall{CallID: "call_1", Tool: ir.ToolRef{Kind: ir.ToolFunction, Name: "lookup"}, Arguments: `{"a":1}`}},
		},
		{
			Kind:  ir.EventPartStart,
			Index: 1,
			Part:  &ir.Part{Kind: ir.PartToolCall, ID: "fc_2", Call: &ir.ToolCall{CallID: "call_2", Tool: ir.ToolRef{Kind: ir.ToolFunction, Name: "one_shot"}}},
		},
		{
			Kind:  ir.EventPartEnd,
			Index: 1,
			// One-shot final arguments extend the empty emitted prefix and must flush as a delta.
			Part: &ir.Part{Kind: ir.PartToolCall, ID: "fc_2", Call: &ir.ToolCall{CallID: "call_2", Tool: ir.ToolRef{Kind: ir.ToolFunction, Name: "one_shot"}, Arguments: `{"ok":true}`}},
		},
		{Kind: ir.EventResponseEnd, Finish: &ir.Finish{Reason: ir.FinishToolCalls}},
	}

	frames, losses := encodeFullEventStream(t, ir.ClientView{
		Model:   "gpt-5",
		Runtime: newDeterministicRuntime(),
	}, events)
	require.Empty(t, losses)
	require.Empty(t, testkit.ValidateResponsesStream(frames, testkit.GrammarOptions{}))

	deltaCountFC1 := 0
	deltaCountFC2 := 0
	terminalCount := 0
	for i, f := range frames {
		if f.Terminal {
			terminalCount++
			require.Equal(t, len(frames)-1, i, "only final lifecycle frame may be Terminal")
		}
		if f.Event == "response.created" || f.Event == "response.in_progress" {
			require.False(t, f.Semantic, "initial lifecycle frames must not set Semantic=true")
		}
		if f.Event == "response.function_call_arguments.delta" {
			require.True(t, f.Semantic)
			require.False(t, strings.Contains(string(f.Data), `"name"`), "argument delta must omit name field")
			if bytes.Contains(f.Data, []byte(`"fc_1"`)) {
				deltaCountFC1++
			}
			if bytes.Contains(f.Data, []byte(`"fc_2"`)) {
				deltaCountFC2++
			}
		}
	}
	require.Equal(t, 1, deltaCountFC1, "non-prefix finalArgs on fc_1 must not emit a second suffix delta")
	require.Equal(t, 1, deltaCountFC2, "one-shot finalArgs on fc_2 must flush one suffix delta")
	require.Equal(t, 1, terminalCount)
}

// TestStreamEncoderEchoesAllNineClientRequestFields streams a text reply through
// StreamEncoder with all nine section 3.6 ClientView.Request fields populated.
// Every response.created, response.in_progress, and response.completed envelope
// must carry all nine echoed fields and pass strict grammar validation.
func TestStreamEncoderEchoesAllNineClientRequestFields(t *testing.T) {
	parallel := false
	store := true
	maxOut := int64(512)
	clientReq := &ir.Request{
		System:             []ir.Part{{Kind: ir.PartText, Text: "System echo."}},
		MaxOutputTokens:    &maxOut,
		ParallelToolCalls:  &parallel,
		PreviousResponseID: "resp_prev_stream",
		Store:              &store,
		Reasoning:          &ir.ReasoningConfig{Effort: "medium", Summary: "auto"},
		Output:             &ir.OutputFormat{Kind: "text", Verbosity: "high"},
		Tools: []ir.Tool{{
			Kind:        ir.ToolFunction,
			Name:        "ping_host",
			InputSchema: jsontext.Value(`{"type":"object"}`),
		}},
		ToolChoice: &ir.ToolChoice{Mode: ir.ToolChoiceAuto},
	}

	events := []ir.Event{
		{Kind: ir.EventResponseStart, Response: &ir.ResponseMeta{ID: "resp_stream_echo", Model: "gpt-5", CreatedAt: 1760000000}},
		{Kind: ir.EventPartStart, Index: 0, Part: &ir.Part{Kind: ir.PartText, ID: "msg_1"}},
		{Kind: ir.EventPartDelta, Index: 0, Delta: &ir.Delta{Text: "ok"}},
		{Kind: ir.EventPartEnd, Index: 0, Part: &ir.Part{Kind: ir.PartText, ID: "msg_1", Text: "ok"}},
		{Kind: ir.EventResponseEnd, Finish: &ir.Finish{Reason: ir.FinishStop}},
	}

	frames, losses := encodeFullEventStream(t, ir.ClientView{
		Model:   "gpt-5",
		Request: clientReq,
		Runtime: newDeterministicRuntime(),
	}, events)
	require.Empty(t, losses)
	require.Empty(t, testkit.ValidateResponsesStream(frames, testkit.GrammarOptions{}))

	checkedLifecycles := 0
	for _, f := range frames {
		if f.Event != "response.created" && f.Event != "response.in_progress" && f.Event != "response.completed" {
			continue
		}
		checkedLifecycles++
		var outer struct {
			Response map[string]jsontext.Value `json:"response"` // nested response envelope map
		}
		require.NoError(t, json.Unmarshal(f.Data, &outer))
		for _, key := range []string{
			"tools",
			"tool_choice",
			"parallel_tool_calls",
			"reasoning",
			"text",
			"store",
			"instructions",
			"max_output_tokens",
			"previous_response_id",
		} {
			require.Contains(t, outer.Response, key, "%s envelope must echo %s", f.Event, key)
		}
	}
	require.Equal(t, 3, checkedLifecycles)
}
