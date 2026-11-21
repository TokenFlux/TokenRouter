package messages

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestLegalizeRequestMessagesPairingSystemAndThinkingOrdering verifies mid-turn
// developer relocation, consecutive turn merging, orphan and unanswered tool
// pairing repair, thinking-before-tool_use reordering, tool_result image
// retention, and active tool-loop thinking downgrade with Essence reconciliation.
func TestLegalizeRequestMessagesPairingSystemAndThinkingOrdering(t *testing.T) {
	budget := int64(2048)
	maxOut := int64(8192)
	req := &ir.Request{
		Model:           "claude-sonnet-4-5",
		MaxOutputTokens: &maxOut,
		Reasoning:       &ir.ReasoningConfig{Mode: "enabled", BudgetTokens: &budget},
		System:          []ir.Part{{Kind: ir.PartText, Text: "Lead rule."}},
		Tools: []ir.Tool{{
			Kind:        ir.ToolFunction,
			Name:        "fetch_chart",
			InputSchema: jsontext.Value(`{"type":"object","properties":{"id":{"type":"string"}}}`),
		}},
		Messages: []ir.Message{
			{
				Role:  ir.RoleUser,
				ID:    "msg_u_0",
				Parts: []ir.Part{{Kind: ir.PartText, Text: "Start check."}},
			},
			{
				Role:  ir.RoleDeveloper,
				Parts: []ir.Part{{Kind: ir.PartText, Text: "Mid-turn guardrail."}},
			},
			{
				Role:  ir.RoleUser,
				Parts: []ir.Part{{Kind: ir.PartMedia, Media: &ir.Media{Type: ir.MediaAudio, Source: ir.MediaSourceBase64, MIME: "audio/wav", Data: "UklGRg=="}}},
			},
			{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{
					{
						Kind: ir.PartToolCall,
						Call: &ir.ToolCall{
							CallID:    "call_good",
							Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: "fetch_chart"},
							Arguments: `{"id":"c1"}`,
						},
					},
					{
						Kind: ir.PartToolCall,
						Call: &ir.ToolCall{
							CallID:    "call_unanswered",
							Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: "fetch_chart"},
							Arguments: `{"id":"c2"}`,
						},
					},
					{
						Kind: ir.PartToolCall,
						Call: &ir.ToolCall{
							CallID:    "call_bad_json",
							Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: "fetch_chart"},
							Arguments: `not_json`,
						},
					},
					{
						Kind: ir.PartReasoning,
						Reasoning: &ir.Reasoning{
							Segments: []string{"Late signed thought moved ahead of tool_use."},
							Token:    &ir.ReplayToken{Data: "EqQSignedTurn1"},
						},
					},
				},
			},
			{
				Role: ir.RoleTool,
				Parts: []ir.Part{
					{
						Kind: ir.PartToolResult,
						Result: &ir.ToolResult{
							CallID: "call_good",
							Content: []ir.Part{
								{Kind: ir.PartText, Text: "final chart ready"},
								{Kind: ir.PartMedia, Media: &ir.Media{Type: ir.MediaImage, Source: ir.MediaSourceBase64, MIME: "image/png", Data: testkit.SyntheticPNGDataBase64}},
							},
						},
					},
					{
						Kind:   ir.PartToolResult,
						Result: &ir.ToolResult{CallID: "call_bad_json", Content: []ir.Part{{Kind: ir.PartText, Text: "dropped with bad call"}}},
					},
					{
						Kind:   ir.PartToolResult,
						Result: &ir.ToolResult{CallID: "call_orphan", Content: []ir.Part{{Kind: ir.PartText, Text: "orphan result"}}},
					},
				},
			},
			{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{
					{
						Kind: ir.PartReasoning,
						Reasoning: &ir.Reasoning{
							Segments: []string{"Unsigned active tool-loop thought."},
						},
					},
					{
						Kind: ir.PartToolCall,
						Call: &ir.ToolCall{
							CallID:    "call_loop_final",
							Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: "fetch_chart"},
							Arguments: `{"id":"c3"}`,
						},
					},
				},
			},
			{
				Role: ir.RoleTool,
				Parts: []ir.Part{{
					Kind:   ir.PartToolResult,
					Result: &ir.ToolResult{CallID: "call_loop_final", Content: []ir.Part{{Kind: ir.PartText, Text: "done"}}},
				}},
			},
		},
		Extra: ir.Extra{
			Origin:  protocol.ProtocolOpenAIResponses,
			Members: map[string]jsontext.Value{"store": jsontext.Value("false")},
		},
	}

	// 1. Strict Anthropic dialect drops unsigned thinking, omits top-level thinking
	// for the active unsigned tool loop, passes strict validation, and passes VerifyEssence.
	strictBytes, strictLosses, err := EncodeRequest(req, ir.Dialect{})
	require.NoError(t, err)
	require.Empty(t, testkit.ValidateMessagesRequest(strictBytes, testkit.RequestValidationOptions{StrictTopLevel: true}))
	require.NotContains(t, string(strictBytes), `"thinking":{"type":"enabled"`)
	require.Contains(t, string(strictBytes), `"final chart ready"`)

	strictDecoded, err := DecodeRequest(strictBytes)
	require.NoError(t, err)
	diffs, err := testkit.VerifyEssence(ir.Essence(req), ir.Essence(strictDecoded), strictLosses)
	require.NoError(t, err)
	require.Empty(t, diffs, testkit.FormatJSONDiff(diffs))

	// 2. Passback dialect retains unsigned thinking on the final tool-calling assistant turn.
	passBytes, passLosses, err := EncodeRequest(req, ir.Dialect{ReasoningHistory: ir.HistoryToolTurns})
	require.NoError(t, err)
	require.Empty(t, testkit.ValidateMessagesRequest(passBytes, testkit.RequestValidationOptions{
		StrictTopLevel: true,
		DialectRules:   []string{"passback"},
	}))
	require.Contains(t, string(passBytes), `"Unsigned active tool-loop thought."`)

	passDecoded, err := DecodeRequest(passBytes)
	require.NoError(t, err)
	passDiffs, err := testkit.VerifyEssence(ir.Essence(req), ir.Essence(passDecoded), passLosses)
	require.NoError(t, err)
	require.Empty(t, passDiffs, testkit.FormatJSONDiff(passDiffs))
}

// TestLegalizeDuplicateToolResultLastWins verifies that when multiple tool_result
// items target the same assistant CallID, the final result wins while earlier
// duplicates are pruned with LossToolPairingRepaired so MSG-TOOL-PAIR passes.
func TestLegalizeDuplicateToolResultLastWins(t *testing.T) {
	req := &ir.Request{
		Model: "claude-sonnet-4-5",
		Tools: []ir.Tool{{
			Kind:        ir.ToolFunction,
			Name:        "fetch_chart",
			InputSchema: jsontext.Value(`{"type":"object"}`),
		}},
		Messages: []ir.Message{
			{
				Role:  ir.RoleUser,
				Parts: []ir.Part{{Kind: ir.PartText, Text: "Fetch chart."}},
			},
			{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{{
					Kind: ir.PartToolCall,
					Call: &ir.ToolCall{
						CallID:    "call_dup_res",
						Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: "fetch_chart"},
						Arguments: `{}`,
					},
				}},
			},
			{
				Role: ir.RoleTool,
				Parts: []ir.Part{
					{
						Kind:   ir.PartToolResult,
						Result: &ir.ToolResult{CallID: "call_dup_res", Content: []ir.Part{{Kind: ir.PartText, Text: "stale first duplicate"}}},
					},
					{
						Kind:   ir.PartToolResult,
						Result: &ir.ToolResult{CallID: "call_dup_res", Content: []ir.Part{{Kind: ir.PartText, Text: "authoritative final result"}}},
					},
				},
			},
		},
	}

	encoded, losses, err := EncodeRequest(req, ir.Dialect{})
	require.NoError(t, err)
	require.Empty(t, testkit.ValidateMessagesRequest(encoded, testkit.RequestValidationOptions{StrictTopLevel: true}))
	require.Contains(t, string(encoded), `"authoritative final result"`)
	require.NotContains(t, string(encoded), `"stale first duplicate"`)
	require.Equal(t, []ir.Loss{{
		Kind:   ir.LossToolPairingRepaired,
		Path:   "messages[2].parts[0]",
		Detail: "duplicate_tool_result",
	}}, losses)
}
