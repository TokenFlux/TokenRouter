package chat

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestDecodeRequestLegacyAndMultimodalShapes verifies Chat request decoding
// across legacy functions, function_call pairing, allowed_tools selectors, and
// nested reasoning.effort precedence. Multimodal input_audio, file_id documents,
// unknown content blocks, and 64-bit vendor Extra members must all decode intact.
func TestDecodeRequestLegacyAndMultimodalShapes(t *testing.T) {
	body := []byte(`{
		"model": "gpt-4o",
		"max_tokens": 100,
		"max_completion_tokens": 512,
		"stop": "<END>",
		"reasoning_effort": "low",
		"reasoning": {"effort": "high", "summary": "concise"},
		"response_format": {"type": "json_object"},
		"user": "u_top",
		"metadata": {"user_id": "u_meta"},
		"session_id": "sess_1",
		"conversation_id": "conv_1",
		"custom_vendor_flag": 9007199254740993,
		"functions": [
			{
				"name": "legacy_calc",
				"description": "Evaluate an expression",
				"parameters": {"type": "object", "properties": {"expr": {"type": "string"}}}
			}
		],
		"tools": [
			{"type": "web_search", "search_context_size": "medium"}
		],
		"tool_choice": {
			"type": "allowed_tools",
			"allowed_tools": {
				"mode": "required",
				"tools": [{"type": "function", "function": {"name": "legacy_calc"}}]
			}
		},
		"messages": [
			{
				"role": "user",
				"content": [
					{"type": "input_audio", "input_audio": {"data": "UklGRg==", "format": "wav"}},
					{"type": "file", "file": {"file_id": "file_abc", "filename": "doc.pdf"}},
					{"type": "vendor_widget", "widget_id": "w_1"}
				]
			},
			{
				"role": "assistant",
				"reasoning": "Fallback reasoning text.",
				"function_call": {"name": "legacy_calc", "arguments": "{\"expr\":\"2+2\"}"}
			},
			{
				"role": "function",
				"name": "legacy_calc",
				"content": "4"
			}
		]
	}`)

	req, err := DecodeRequest(body)
	require.NoError(t, err)
	require.NotNil(t, req.MaxOutputTokens)
	require.Equal(t, int64(512), *req.MaxOutputTokens)
	require.Equal(t, []string{"<END>"}, req.Stop)
	require.NotNil(t, req.Reasoning)
	require.Equal(t, "high", req.Reasoning.Effort)
	require.Equal(t, "concise", req.Reasoning.Summary)
	require.NotNil(t, req.Output)
	require.Equal(t, "json_object", req.Output.Kind)
	require.Equal(t, "u_top", req.UserID)
	require.Equal(t, "u_meta", req.MetadataUserID)
	require.Equal(t, "sess_1", req.SessionID)
	require.Equal(t, "conv_1", req.ConversationID)
	require.Equal(t, protocol.ProtocolOpenAIChatCompletions, req.Extra.Origin)
	require.False(t, req.Extra.IsZero())

	require.Len(t, req.Tools, 2)
	require.Equal(t, ir.ToolHosted, req.Tools[0].Kind)
	require.Equal(t, "web_search", req.Tools[0].Hosted.Type)
	require.Equal(t, ir.ToolFunction, req.Tools[1].Kind)
	require.Equal(t, "legacy_calc", req.Tools[1].Name)

	require.NotNil(t, req.ToolChoice)
	require.Equal(t, ir.ToolChoiceRequired, req.ToolChoice.Mode)
	require.Equal(t, []ir.ToolRef{{Kind: ir.ToolFunction, Name: "legacy_calc"}}, req.ToolChoice.AllowedTools)

	// Audio, file_id document, and unknown content block -> OpaqueItem.
	require.Len(t, req.Messages[0].Parts, 3)
	require.Equal(t, ir.MediaAudio, req.Messages[0].Parts[0].Media.Type)
	require.Equal(t, "audio/wav", req.Messages[0].Parts[0].Media.MIME)
	require.Equal(t, ir.MediaDocument, req.Messages[0].Parts[1].Media.Type)
	require.Equal(t, ir.MediaSourceFileID, req.Messages[0].Parts[1].Media.Source)
	require.Equal(t, ir.PartOpaque, req.Messages[0].Parts[2].Kind)
	require.Equal(t, "vendor_widget", req.Messages[0].Parts[2].Opaque.Type)

	// Legacy function_call and role="function" share a deterministic CallID.
	callID := req.Messages[1].Parts[1].Call.CallID
	require.NotEmpty(t, callID)
	require.Equal(t, callID, req.Messages[2].Parts[0].Result.CallID)
	require.Equal(t, []string{"Fallback reasoning text."}, req.Messages[1].Parts[0].Reasoning.Segments)
}

// TestDecodeRequestUTF8ToleranceAndRejections checks invalid-UTF-8 string
// acceptance on incoming JSON payloads. Duplicate object keys, non-object roots,
// non-positive candidate counts, and negative token caps must fail decoding.
func TestDecodeRequestUTF8ToleranceAndRejections(t *testing.T) {
	invalidUTF8 := append([]byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"bad-byte-`), 0xff)
	invalidUTF8 = append(invalidUTF8, []byte(`"}]}`)...)
	req, err := DecodeRequest(invalidUTF8)
	require.NoError(t, err)
	require.NoError(t, ir.Validate(req))

	// Duplicate keys must fail decoding.
	_, err = DecodeRequest([]byte(`{"model":"gpt-4o","model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}`))
	require.Error(t, err)

	// Non-object JSON values including literal null must fail decoding.
	_, err = DecodeRequest([]byte(`null`))
	require.Error(t, err)
	_, err = DecodeRequest([]byte(`[]`))
	require.Error(t, err)

	// Invalid candidate count and negative max_tokens must fail decoding.
	_, err = DecodeRequest([]byte(`{"model":"gpt-4o","n":0,"messages":[{"role":"user","content":"hi"}]}`))
	require.Error(t, err)
	_, err = DecodeRequest([]byte(`{"model":"gpt-4o","max_tokens":-5,"messages":[{"role":"user","content":"hi"}]}`))
	require.Error(t, err)
	_, err = DecodeRequest([]byte(`{"model":"gpt-4o","messages":[{"role":"bogus","content":"hi"}]}`))
	require.Error(t, err)
}

// FuzzRequestDecode feeds arbitrary byte slices into DecodeRequest across wire
// and corpus seeds. Every successfully decoded request must pass ir.Validate
// and re-encode deterministically without panicking.
func FuzzRequestDecode(f *testing.F) {
	wireFixes, err := testkit.WireFixtures(protocol.ProtocolOpenAIChatCompletions, testkit.FixtureRequest)
	require.NoError(f, err)
	for _, fix := range wireFixes {
		f.Add(fix.Data)
	}
	corpusFixes, err := testkit.CorpusRequests(protocol.ProtocolOpenAIChatCompletions)
	require.NoError(f, err)
	for _, fix := range corpusFixes {
		f.Add(fix.Data)
	}
	f.Add([]byte(`{"model":"gpt-4o","messages":[{"role":"assistant","function_call":{"name":"f","arguments":{"a":1}}},{"role":"function","name":"f","content":"ok"}]}`))
	f.Add([]byte(`{"model":"gpt-4o","tool_choice":{"name":"f"},"functions":[{"name":"f"}],"messages":[{"role":"user","content":"hi"}]}`))

	f.Fuzz(func(t *testing.T, data []byte) {
		req, err := DecodeRequest(data)
		if err != nil {
			return
		}
		if err := ir.Validate(req); err != nil {
			t.Fatalf("DecodeRequest succeeded but ir.Validate failed: %v", err)
		}
		enc1, _, err := EncodeRequest(req, ir.Dialect{})
		if err != nil {
			return
		}
		enc2, _, err := EncodeRequest(req, ir.Dialect{})
		if err != nil {
			t.Fatalf("second EncodeRequest failed: %v", err)
		}
		if !bytesEqual(enc1, enc2) {
			t.Fatalf("non-deterministic EncodeRequest output")
		}
	})
}

// bytesEqual compares two byte slices without allocating diagnostic diffs on the hot fuzz path.
func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
