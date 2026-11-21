package responses

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestDecodeRequestShorthandsAdditionalToolsAndSelectors exercises string and
// role-only message shorthands, additional_tools lifting, conversation bindings,
// fast service_tier normalization, and allowed_tools selectors. Malformed
// service_tier labels, duplicate object keys, and missing input fields must return errors.
func TestDecodeRequestShorthandsAdditionalToolsAndSelectors(t *testing.T) {
	raw := []byte(`{
		"model": "gpt-5",
		"instructions": "System header",
		"service_tier": "fast",
		"previous_response_id": "resp_prev_1",
		"store": true,
		"conversation": "conv_abc",
		"prompt_cache_key": "pck_1",
		"session_id": "sess_1",
		"user": "u_direct",
		"tool_choice": {
			"type": "allowed_tools",
			"mode": "required",
			"tools": [
				{"type": "function", "namespace": "ns1", "name": "fn1"},
				{"type": "custom", "name": "apply_patch"},
				{"type": "tool_search"}
			]
		},
		"input": [
			{"role": "user", "content": "shorthand user text"},
			{
				"type": "additional_tools",
				"tools": [
					{
						"type": "namespace",
						"name": "ns1",
						"tools": [{"type": "function", "name": "fn1", "parameters": {"type": "object"}}]
					}
				]
			}
		]
	}`)

	req, err := DecodeRequest(raw)
	require.NoError(t, err)
	require.NoError(t, ir.Validate(req))
	require.Equal(t, "priority", req.ServiceTier)
	require.Equal(t, "resp_prev_1", req.PreviousResponseID)
	require.NotNil(t, req.Store)
	require.True(t, *req.Store)
	require.True(t, req.ConversationSet)
	require.Equal(t, "conv_abc", req.ConversationID)
	require.Equal(t, "pck_1", req.CacheKey)
	require.Equal(t, "sess_1", req.SessionID)
	require.Equal(t, "u_direct", req.UserID)
	require.Len(t, req.Namespaces, 1)
	require.Equal(t, "ns1", req.Namespaces[0].Name)
	require.Len(t, req.Tools, 1)
	require.Equal(t, "ns1", req.Tools[0].Namespace)
	require.Equal(t, "fn1", req.Tools[0].Name)
	require.NotNil(t, req.ToolChoice)
	require.Equal(t, ir.ToolChoiceRequired, req.ToolChoice.Mode)
	require.Len(t, req.ToolChoice.AllowedTools, 3)

	// Invalid service_tier values, duplicate keys, or missing input must fail DecodeRequest.
	_, err = DecodeRequest([]byte(`{"model":"gpt-5","service_tier":"bogus","input":"hi"}`))
	require.Error(t, err)
	_, err = DecodeRequest([]byte(`{"model":"gpt-5","model":"gpt-4","input":"hi"}`))
	require.Error(t, err)
	_, err = DecodeRequest([]byte(`{"model":"gpt-5"}`))
	require.Error(t, err)
}

// FuzzRequestDecode feeds arbitrary and corpus-seeded JSON bytes into
// DecodeRequest without panicking. Accepted requests must pass ir.Validate,
// encode into valid Responses JSON, reconcile under VerifyEssence, and satisfy
// Law Q2 fixed-point equality whenever Loss is empty.
func FuzzRequestDecode(f *testing.F) {
	wireReqs, err := testkit.WireFixtures(protocol.ProtocolOpenAIResponses, testkit.FixtureRequest)
	require.NoError(f, err)
	for _, fix := range wireReqs {
		f.Add(fix.Data)
	}
	corpusReqs, err := testkit.CorpusRequests(protocol.ProtocolOpenAIResponses)
	require.NoError(f, err)
	for _, fix := range corpusReqs {
		f.Add(fix.Data)
	}
	f.Add([]byte(`{"model":"gpt-5","input":"short string input"}`))
	f.Add([]byte(`{"model":"gpt-5","conversation":{},"reasoning":{},"include":[],"text":{},"metadata":{},"input":[]}`))
	f.Add([]byte(`{"model":"0","input":[{"type":"\b"},{"type":"function_call_output"},{"type":"0"}]}`))

	f.Fuzz(func(t *testing.T, data []byte) {
		dec1, err := DecodeRequest(data)
		if err != nil {
			return
		}
		require.NoError(t, ir.Validate(dec1))

		enc1, losses, encErr := EncodeRequest(dec1, ir.Dialect{})
		if encErr != nil {
			return
		}
		violations := testkit.ValidateResponsesRequest(enc1, testkit.RequestValidationOptions{})
		require.Empty(t, violations, "ValidateResponsesRequest failed: %v", violations)

		dec2, err := DecodeRequest(enc1)
		require.NoError(t, err)
		require.NoError(t, ir.Validate(dec2))

		diffs, vErr := testkit.VerifyEssence(ir.Essence(dec1), ir.Essence(dec2), losses)
		require.NoError(t, vErr)
		require.Empty(t, diffs, testkit.FormatJSONDiff(diffs))

		if len(losses) == 0 {
			require.Equal(t, dec1, dec2, "zero-Loss request must satisfy Dec(Enc(Dec(x))) == Dec(x)")
			enc2, losses2, err := EncodeRequest(dec2, ir.Dialect{})
			require.NoError(t, err)
			require.Empty(t, losses2)
			require.True(t, bytes.Equal(enc1, enc2), "zero-Loss request must satisfy Enc(Dec(enc1)) == enc1")
		}
	})
}
