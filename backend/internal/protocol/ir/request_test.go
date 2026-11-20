package ir

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// TestRequestJSONRoundTripAndExtraIsZero marshals and unmarshals a populated
// Request containing Extra fields, raw schema bytes, and empty Extra values
// carrying an Origin tag. It verifies that Extra.IsZero suppresses empty Extra
// objects under omitzero while preserving populated raw JSON members verbatim.
func TestRequestJSONRoundTripAndExtraIsZero(t *testing.T) {
	temp := 0.25
	maxOut := int64(2048)
	strict := true
	rawSchema := jsontext.Value(`{"type":"object","properties":{"limit":{"type":"integer","default":9007199254740993}}}`)

	req := Request{
		Model: "claude-sonnet-4-5",
		System: []Part{
			{
				Kind:  PartText,
				Text:  "Follow system policy.",
				Cache: &CacheMark{TTL: "5m"},
				Extra: Extra{Origin: protocol.ProtocolAnthropicMessages},
			},
		},
		Messages: []Message{
			{
				Role: RoleUser,
				Parts: []Part{
					{
						Kind: PartText,
						Text: "Check status",
						Extra: Extra{
							Origin: protocol.ProtocolAnthropicMessages,
							Members: map[string]jsontext.Value{
								"custom_id": jsontext.Value(`9007199254740993`),
							},
						},
					},
				},
				Extra: Extra{Origin: protocol.ProtocolAnthropicMessages},
			},
			{
				Role: RoleAssistant,
				Parts: []Part{
					{
						Kind: PartReasoning,
						Reasoning: &Reasoning{
							Segments: []string{"Inspecting cluster"},
							Token: &ReplayToken{
								Scheme: SchemeAnthropic,
								Data:   "sig_abc",
							},
						},
					},
					{
						Kind: PartToolCall,
						Call: &ToolCall{
							CallID:    "call_1",
							Tool:      ToolRef{Kind: ToolFunction, Name: "check_cluster"},
							Arguments: `{"limit":9007199254740993}`,
						},
					},
				},
			},
			{
				Role: RoleTool,
				Parts: []Part{
					{
						Kind: PartToolResult,
						Result: &ToolResult{
							CallID:  "call_1",
							Tool:    ToolRef{Kind: ToolFunction, Name: "check_cluster"},
							Content: []Part{{Kind: PartText, Text: "healthy"}},
						},
					},
				},
			},
		},
		Tools: []Tool{
			{
				Kind:        ToolFunction,
				Name:        "check_cluster",
				InputSchema: rawSchema,
				Strict:      &strict,
			},
		},
		Sampling:        Sampling{Temperature: &temp},
		MaxOutputTokens: &maxOut,
		Extra:           Extra{Origin: protocol.ProtocolAnthropicMessages},
	}

	require.True(t, req.Extra.IsZero())
	require.False(t, req.Messages[0].Parts[0].Extra.IsZero())

	encoded, err := json.Marshal(req, json.Deterministic(true))
	require.NoError(t, err)
	require.NotContains(t, string(encoded), `"extra":{"origin":"anthropic_messages"}`)
	require.Contains(t, string(encoded), `"custom_id":9007199254740993`)

	var decoded Request
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	require.Equal(t, req.Model, decoded.Model)
	require.Equal(t, string(rawSchema), string(decoded.Tools[0].InputSchema))
	require.Equal(t, `9007199254740993`, string(decoded.Messages[0].Parts[0].Extra.Members["custom_id"]))
	require.True(t, decoded.Extra.IsZero())
}
