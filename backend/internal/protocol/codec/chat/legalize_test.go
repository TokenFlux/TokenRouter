package chat

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestLegalizeToolPairingMediaRelocationAndEssence verifies System relocation,
// malformed JSON tool call pruning, orphan removal, reused CallIDs across turns,
// and tool_result image relocation. Encoded output must pass ValidateChatRequest
// and reconcile every semantic difference under Law Q4 VerifyEssence.
func TestLegalizeToolPairingMediaRelocationAndEssence(t *testing.T) {
	src := &ir.Request{
		Model: "gpt-4o",
		System: []ir.Part{
			{Kind: ir.PartText, Text: "Follow safety invariants.", Cache: &ir.CacheMark{TTL: "5m"}},
		},
		Messages: []ir.Message{
			{
				Role:  ir.RoleUser,
				ID:    "msg_u1",
				Parts: []ir.Part{{Kind: ir.PartText, Text: "Inspect charts and logs."}},
			},
			// Turn 1: reused short CallID "c1" with IsError=true result, plus an invalid-JSON call "c_bad".
			{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{
					{
						Kind: ir.PartToolCall,
						Call: &ir.ToolCall{
							CallID:    "c1",
							Tool:      ir.ToolRef{Kind: ir.ToolCustom, Name: "apply_patch"},
							Arguments: "*** Begin Patch\n*** End Patch",
						},
					},
					{
						Kind: ir.PartToolCall,
						Call: &ir.ToolCall{
							CallID:    "c_bad",
							Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: "broken"},
							Arguments: "{not valid json",
						},
					},
					{
						Kind: ir.PartText,
						Text: "Running first batch.",
					},
				},
			},
			{
				Role: ir.RoleTool,
				Parts: []ir.Part{
					{
						Kind: ir.PartToolResult,
						Result: &ir.ToolResult{
							CallID:  "c1",
							Tool:    ir.ToolRef{Kind: ir.ToolCustom, Name: "apply_patch"},
							IsError: true,
							Content: []ir.Part{{Kind: ir.PartText, Text: "patch target missing"}},
						},
					},
					{
						Kind: ir.PartToolResult,
						Result: &ir.ToolResult{
							CallID:  "c_bad",
							Content: []ir.Part{{Kind: ir.PartText, Text: "ignored"}},
						},
					},
					{
						Kind: ir.PartToolResult,
						Result: &ir.ToolResult{
							CallID:  "c_orphan",
							Content: []ir.Part{{Kind: ir.PartText, Text: "stale orphan"}},
						},
					},
				},
			},
			// Turn 2: reuses short CallID "c1" and returns an image inside tool_result!
			{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{{
					Kind: ir.PartToolCall,
					Call: &ir.ToolCall{
						CallID:    "c1",
						Tool:      ir.ToolRef{Kind: ir.ToolFunction, Namespace: "enterprise_observability_telemetry_connector", Name: "capture_dashboard_panel_high_resolution_png"},
						Arguments: `{"panel":"p99"}`,
					},
				}},
			},
			{
				Role: ir.RoleTool,
				Parts: []ir.Part{{
					Kind: ir.PartToolResult,
					Result: &ir.ToolResult{
						CallID: "c1",
						Tool:   ir.ToolRef{Kind: ir.ToolFunction, Namespace: "enterprise_observability_telemetry_connector", Name: "capture_dashboard_panel_high_resolution_png"},
						Content: []ir.Part{
							{Kind: ir.PartText, Text: "Captured p99."},
							{
								Kind: ir.PartMedia,
								Media: &ir.Media{
									Type:   ir.MediaImage,
									MIME:   "image/png",
									Source: ir.MediaSourceBase64,
									Data:   testkit.SyntheticPNGDataBase64,
								},
							},
						},
					},
				}},
			},
			// Assistant turn containing only a foreign OpaqueItem -> pruned cleanly!
			{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{{
					Kind: ir.PartOpaque,
					Opaque: &ir.OpaqueItem{
						Origin: protocol.ProtocolOpenAIResponses,
						Type:   "compaction",
						Raw:    jsontext.Value(`{"type":"compaction"}`),
					},
				}},
			},
			{
				Role:  ir.RoleUser,
				Parts: []ir.Part{{Kind: ir.PartText, Text: "Summarize both results."}},
			},
			// Turn 3: tool_result containing ONLY an image without accompanying text!
			{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{{
					Kind: ir.PartToolCall,
					Call: &ir.ToolCall{
						CallID:    "c_img_only",
						Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: "snap_raw"},
						Arguments: `{}`,
					},
				}},
			},
			{
				Role: ir.RoleTool,
				Parts: []ir.Part{{
					Kind: ir.PartToolResult,
					Result: &ir.ToolResult{
						CallID: "c_img_only",
						Tool:   ir.ToolRef{Kind: ir.ToolFunction, Name: "snap_raw"},
						Content: []ir.Part{{
							Kind: ir.PartMedia,
							Media: &ir.Media{
								Type:   ir.MediaImage,
								MIME:   "image/png",
								Source: ir.MediaSourceBase64,
								Data:   testkit.SyntheticPNGDataBase64,
							},
						}},
					},
				}},
			},
		},
		Tools: []ir.Tool{
			{
				Kind:   ir.ToolHosted,
				Name:   "web_search",
				Hosted: &ir.OpaqueItem{Origin: protocol.ProtocolOpenAIResponses, Type: "web_search", Raw: jsontext.Value(`{"type":"web_search"}`)},
			},
			{
				Kind:        ir.ToolCustom,
				Name:        "apply_patch",
				Description: "Patch workspace files.",
				Format:      jsontext.Value(`{"type":"grammar"}`),
			},
			{
				Kind:        ir.ToolFunction,
				Namespace:   "enterprise_observability_telemetry_connector",
				Name:        "capture_dashboard_panel_high_resolution_png",
				Description: "Capture panel.",
				InputSchema: jsontext.Value(`{"type":"object"}`),
			},
			{
				Kind:        ir.ToolFunction,
				Name:        "snap_raw",
				Description: "Capture raw image.",
				InputSchema: jsontext.Value(`{"type":"object"}`),
			},
		},
	}

	encoded, losses, err := EncodeRequest(src, ir.Dialect{})
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"Captured p99.\n[Tool output media moved to the following user message]"`)
	require.Contains(t, string(encoded), `"content":"[Tool output media moved to the following user message]"`)

	// Encoded output must pass strict Chat request rules with zero violations.
	violations := testkit.ValidateChatRequest(encoded, testkit.RequestValidationOptions{})
	require.Empty(t, violations, "ValidateChatRequest violations: %v", violations)

	// Decoding back and running VerifyEssence must reconcile every change!
	dst, err := DecodeRequest(encoded)
	require.NoError(t, err)
	require.True(t, dst.Messages[3].Parts[0].Result.IsError, "IsError envelope must survive round trip")
	require.Equal(t, "patch target missing", dst.Messages[3].Parts[0].Result.Content[0].Text)

	diffs, err := testkit.VerifyEssence(ir.Essence(src), ir.Essence(dst), losses)
	require.NoError(t, err)
	require.Empty(t, diffs, testkit.FormatJSONDiff(diffs))
}
