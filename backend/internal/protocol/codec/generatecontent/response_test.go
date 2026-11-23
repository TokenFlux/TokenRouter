package generatecontent

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestDecodeAndEncodeResponseGroundingMediaAndRejections verifies buffered
// Gemini response decoding and re-encoding across grounding citations, inline
// media output, unnamed functionCalls, and duplicate-key/error rejections.
func TestDecodeAndEncodeResponseGroundingMediaAndRejections(t *testing.T) {
	raw := []byte(`{
		"responseId": "gem_resp_1",
		"modelVersion": "gemini-2.5-pro",
		"candidates": [
			{
				"index": 0,
				"content": {
					"role": "model",
					"parts": [
						{"inlineData": {"mimeType": "image/png", "data": "iVBORw0KGgo="}},
						{"text": "Generated diagram."}
					]
				},
				"groundingMetadata": {
					"webSearchQueries": ["diagram spec"],
					"groundingChunks": [{"web": {"uri": "https://example.com/spec", "title": "Spec Doc"}}]
				},
				"finishReason": "STOP"
			}
		],
		"usageMetadata": {
			"promptTokenCount": 40,
			"candidatesTokenCount": 15,
			"totalTokenCount": 55
		}
	}`)

	resp, err := DecodeResponse(raw)
	require.NoError(t, err)
	require.NoError(t, ir.ValidateResponse(resp))
	require.Len(t, resp.Parts, 2)
	require.Equal(t, ir.PartMedia, resp.Parts[0].Kind)
	require.Contains(t, resp.Parts[1].Text, "Sources:\n[1] [Spec Doc](https://example.com/spec)")
	require.Equal(t, []ir.Annotation{{
		Kind:  "url_citation",
		URL:   "https://example.com/spec",
		Title: "Spec Doc",
	}}, resp.Parts[1].Annotations)

	encoded, losses, err := EncodeResponse(resp, ir.ClientView{
		Model:   "gemini-2.5-pro",
		Runtime: newDeterministicRuntime(),
	})
	require.NoError(t, err)
	require.Equal(t, []ir.Loss{{
		Kind: ir.LossAnnotationDropped,
		Path: "parts[1].annotations",
	}}, losses)

	redecoded, err := DecodeResponse(encoded)
	require.NoError(t, err)
	diffs, err := testkit.VerifyEssence(ir.ResponseEssence(resp), ir.ResponseEssence(redecoded), losses)
	require.NoError(t, err)
	require.Empty(t, diffs, testkit.FormatJSONDiff(diffs))

	// Reject inline error envelopes, duplicate tool argument keys, and non-object args.
	for _, bad := range [][]byte{
		[]byte(`{"error":{"code":500,"message":"boom","status":"INTERNAL"}}`),
		[]byte(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"fn","args":{"a":1,"a":2}}}]},"finishReason":"STOP"}]}`),
		[]byte(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"fn","args":[1,2]}}]},"finishReason":"STOP"}]}`),
	} {
		_, decErr := DecodeResponse(bad)
		require.Error(t, decErr)
	}
}

// FuzzResponseDecode feeds arbitrary byte slices into DecodeResponse across all
// Gemini wire response seeds and boundary cases. Every successfully decoded
// response must pass ir.ValidateResponse, carry valid JSON object tool arguments,
// and re-encode deterministically.
func FuzzResponseDecode(f *testing.F) {
	respFixes, err := testkit.WireFixtures(protocol.ProtocolGeminiGenerateContent, testkit.FixtureResponse)
	require.NoError(f, err)
	for _, fix := range respFixes {
		f.Add(fix.Data)
	}
	f.Add([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"fn","args":{"a":1,"a":2}}}]},"finishReason":"STOP"}]}`))
	f.Add([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"":1}]}],"finishReason":"STOP"}`))
	f.Add([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"hi","thought":true}]},"groundingMetadata":{"groundingChunks":[{"web":{"uri":"https://go.dev"}}]},"finishReason":"STOP"}]}`))

	f.Fuzz(func(t *testing.T, data []byte) {
		resp, err := DecodeResponse(data)
		if err != nil {
			return
		}
		if err := ir.ValidateResponse(resp); err != nil {
			t.Fatalf("DecodeResponse succeeded but ir.ValidateResponse failed: %v", err)
		}
		for _, p := range resp.Parts {
			if p.Kind == ir.PartToolCall && p.Call != nil && strings.TrimSpace(p.Call.Arguments) != "" {
				if !isValidSingleJSONObject([]byte(p.Call.Arguments)) {
					t.Fatalf("DecodeResponse accepted invalid functionCall.args %q", p.Call.Arguments)
				}
			}
		}
		enc1, _, err := EncodeResponse(resp, ir.ClientView{Model: "gemini-2.5-pro", Runtime: newDeterministicRuntime()})
		if err != nil {
			t.Fatalf("EncodeResponse failed: %v", err)
		}
		enc2, _, err := EncodeResponse(resp, ir.ClientView{Model: "gemini-2.5-pro", Runtime: newDeterministicRuntime()})
		if err != nil {
			t.Fatalf("second EncodeResponse failed: %v", err)
		}
		if !bytesEqual(enc1, enc2) {
			t.Fatalf("non-deterministic EncodeResponse output")
		}
	})
}
