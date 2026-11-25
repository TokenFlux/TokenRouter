package qoderchat_test

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/qoderchat"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/qoder"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestEncodeRequestAllStatelessAndToolRejections exercises every client
// parameter and stateful Responses rejection branch on EncodeRequest, verifying
// each returns a typed *qoder.RequestError with the expected Code.
func TestEncodeRequestAllStatelessAndToolRejections(t *testing.T) {
	storeTrue := true
	cases := []struct {
		name     string      // subtest scenario label
		req      *ir.Request // input canonical IR request
		wantCode string      // expected *qoder.RequestError Code
	}{
		{
			name:     "blank model",
			req:      &ir.Request{Model: "   "},
			wantCode: qoder.CodeInvalidRequest,
		},
		{
			name: "store true rejected",
			req: &ir.Request{
				Model:    "qwen3.8-max",
				Store:    &storeTrue,
				Messages: []ir.Message{{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "hi"}}}},
			},
			wantCode: qoder.CodeUnsupportedResponseState,
		},
		{
			name: "previous_response_id rejected",
			req: &ir.Request{
				Model:              "qwen3.8-max",
				PreviousResponseID: "resp_prev_123",
				Messages:           []ir.Message{{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "hi"}}}},
			},
			wantCode: qoder.CodeUnsupportedResponseState,
		},
		{
			name: "conversation_set rejected",
			req: &ir.Request{
				Model:           "qwen3.8-max",
				ConversationID:  "conv_123",
				ConversationSet: true,
				Messages:        []ir.Message{{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "hi"}}}},
			},
			wantCode: qoder.CodeUnsupportedResponseState,
		},
		{
			name: "item_reference in messages rejected",
			req: &ir.Request{
				Model: "qwen3.8-max",
				Messages: []ir.Message{{
					Role: ir.RoleUser,
					Parts: []ir.Part{{
						Kind: ir.PartOpaque,
						Opaque: &ir.OpaqueItem{
							Origin: protocol.ProtocolOpenAIResponses,
							Type:   "item_reference",
							Raw:    jsontext.Value(`{"type":"item_reference","id":"msg_1"}`),
						},
					}},
				}},
			},
			wantCode: qoder.CodeUnsupportedResponseState,
		},
		{
			name: "orphan tool_result rejected",
			req: &ir.Request{
				Model: "qwen3.8-max",
				Messages: []ir.Message{{
					Role: ir.RoleTool,
					Parts: []ir.Part{{
						Kind: ir.PartToolResult,
						Result: &ir.ToolResult{
							CallID:  "call_missing",
							Content: []ir.Part{{Kind: ir.PartText, Text: "out"}},
						},
					}},
				}},
			},
			wantCode: qoder.CodeMissingToolCall,
		},
		{
			name: "blank call_id tool_result rejected",
			req: &ir.Request{
				Model: "qwen3.8-max",
				Messages: []ir.Message{{
					Role: ir.RoleTool,
					Parts: []ir.Part{{
						Kind: ir.PartToolResult,
						Result: &ir.ToolResult{
							CallID:  "   ",
							Content: []ir.Part{{Kind: ir.PartText, Text: "out"}},
						},
					}},
				}},
			},
			wantCode: qoder.CodeMissingToolCall,
		},
		{
			name: "allowed_tools undeclared function rejected",
			req: &ir.Request{
				Model: "qwen3.8-max",
				Tools: []ir.Tool{{
					Kind:        ir.ToolFunction,
					Name:        "declared_fn",
					InputSchema: jsontext.Value(`{"type":"object"}`),
				}},
				ToolChoice: &ir.ToolChoice{
					Mode:         ir.ToolChoiceAuto,
					AllowedTools: []ir.ToolRef{{Kind: ir.ToolFunction, Name: "undeclared_fn"}},
				},
			},
			wantCode: qoder.CodeUnsupportedToolChoice,
		},
		{
			name: "allowed_tools invalid mode rejected",
			req: &ir.Request{
				Model: "qwen3.8-max",
				Tools: []ir.Tool{{
					Kind:        ir.ToolFunction,
					Name:        "declared_fn",
					InputSchema: jsontext.Value(`{"type":"object"}`),
				}},
				ToolChoice: &ir.ToolChoice{
					Mode:         ir.ToolChoiceNone,
					AllowedTools: []ir.ToolRef{{Kind: ir.ToolFunction, Name: "declared_fn"}},
				},
			},
			wantCode: qoder.CodeUnsupportedToolChoice,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := qoderchat.EncodeRequest(tc.req, ir.Dialect{})
			require.Error(t, err)
			reqErr, ok := qoder.AsRequestError(err)
			require.True(t, ok, "expected *qoder.RequestError, got %T: %v", err, err)
			require.Equal(t, tc.wantCode, reqErr.Code)
		})
	}
}

// TestEncodeRequestMetadataControlsPairingAndEssence verifies session/cache
// metadata extraction, billing header preservation, unanswered parallel call
// pruning, allowed_tools encoding, determinism, and Law Q4 VerifyEssence.
func TestEncodeRequestMetadataControlsPairingAndEssence(t *testing.T) {
	storeFalse := false
	temp := 0.5
	budget := int64(4096)
	src := &ir.Request{
		Model:          "claude-opus-4-6",
		Store:          &storeFalse,
		SessionID:      "sess_abc",
		ConversationID: "conv_xyz",
		CacheKey:       "pck_99",
		MetadataUserID: "uid_77",
		Sampling:       ir.Sampling{Temperature: &temp},
		Stop:           []string{"STOP"},
		Reasoning: &ir.ReasoningConfig{
			Mode:         "enabled",
			Effort:       "high",
			BudgetTokens: &budget,
		},
		System: []ir.Part{
			{Kind: ir.PartText, Text: "x-anthropic-billing-header: cc_version=2.1.330; cch=12abF;"},
			{Kind: ir.PartText, Text: "Follow repository rules."},
		},
		Messages: []ir.Message{
			{
				Role:  ir.RoleDeveloper,
				Parts: []ir.Part{{Kind: ir.PartText, Text: "Use concise Go."}},
			},
			{
				Role: ir.RoleUser,
				Parts: []ir.Part{
					{Kind: ir.PartText, Text: "Check workspace", Cache: &ir.CacheMark{TTL: "5m"}},
				},
			},
			{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{
					{Kind: ir.PartReasoning, Reasoning: &ir.Reasoning{Segments: []string{"plan"}}},
					{
						Kind: ir.PartToolCall,
						Call: &ir.ToolCall{
							CallID:    "call_kept",
							Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: "Read"},
							Arguments: `{"path":"README.md"}`,
						},
					},
					{
						Kind: ir.PartToolCall,
						Call: &ir.ToolCall{
							CallID:    "call_unanswered",
							Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: "Bash"},
							Arguments: `{"command":"ls"}`,
						},
					},
				},
			},
			{
				Role: ir.RoleTool,
				Parts: []ir.Part{{
					Kind: ir.PartToolResult,
					Result: &ir.ToolResult{
						CallID:  "call_kept",
						Content: []ir.Part{},
					},
				}},
			},
		},
		Tools: []ir.Tool{
			{Kind: ir.ToolFunction, Name: "Read", Description: "Read file", InputSchema: jsontext.Value(`{"type":"object"}`)},
			{Kind: ir.ToolFunction, Name: "Bash", Description: "Run bash"},
			{
				Kind: ir.ToolHosted,
				Name: "web_search",
				Hosted: &ir.OpaqueItem{
					Origin: protocol.ProtocolOpenAIResponses,
					Type:   "web_search",
					Raw:    jsontext.Value(`{"type":"web_search"}`),
				},
			},
		},
		ToolChoice: &ir.ToolChoice{
			Mode:         ir.ToolChoiceRequired,
			AllowedTools: []ir.ToolRef{{Kind: ir.ToolFunction, Name: "Read"}},
		},
	}

	beforeClone := src.Clone()
	encoded1, losses1, err := qoderchat.EncodeRequest(src, ir.Dialect{AllowBillingHeader: true})
	require.NoError(t, err)
	encoded2, _, err := qoderchat.EncodeRequest(src, ir.Dialect{AllowBillingHeader: true})
	require.NoError(t, err)
	require.Equal(t, encoded1, encoded2, "EncodeRequest must be byte-deterministic")
	require.Equal(t, beforeClone, src, "EncodeRequest must not mutate input ir.Request")

	payload, err := qoder.DecodePayload(encoded1)
	require.NoError(t, err)
	require.Equal(t, qoder.DefaultMaxTokens, payload.MaxTokens)
	require.Equal(t, "sess_abc", payload.SessionID)
	require.Equal(t, "conv_xyz", payload.ConversationID)
	require.Equal(t, "pck_99", payload.CacheKey)
	require.Equal(t, "uid_77", payload.MetadataUserID)
	require.Equal(t, qoder.ThinkingDirective{Specified: true, Enabled: true, Effort: "high"}, payload.Thinking)
	require.Contains(t, payload.System, "cch=12abF;")
	require.Contains(t, payload.NormalizedSystem(), "cch=<cch>;")
	require.Contains(t, payload.System, "Use concise Go.")
	require.Len(t, payload.Messages, 3)
	require.Len(t, payload.Messages[1].ToolCalls, 1)
	require.Equal(t, "call_kept", payload.Messages[1].ToolCalls[0].ID)
	require.Equal(t, "(empty)", payload.Messages[2].Text)
	require.True(t, payload.Messages[2].EmptyContent)
	require.Equal(t, "Read", payload.Messages[2].Name)
	require.NotNil(t, payload.ToolChoice)
	require.Equal(t, []string{"Read"}, payload.ToolChoice.AllowedTools)

	dstIR, err := qoderchat.DecodePayloadRequest(encoded1)
	require.NoError(t, err)
	diffs, err := testkit.VerifyEssence(ir.Essence(src), ir.Essence(dstIR), losses1)
	require.NoError(t, err)
	require.Empty(t, diffs)
}
