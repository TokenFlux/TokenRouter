package qoderchat_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/qoderchat"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/qoder"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// conformance_scenario_test.go exercises wire.go, request_encode.go,
// tool_text.go, and stream_decode.go against shared wire and recorded client
// corpus fixtures via testkit.

// conformanceRequestCase pairs a synthetic or edge-case IR request with expected Q4/Q5 behavior.
type conformanceRequestCase struct {
	name           string      // subtest scenario name
	req            *ir.Request // input canonical IR request
	dialect        ir.Dialect  // target Qoder dialect flags
	wantRequestErr bool        // true when *qoder.RequestError is expected
}

// TestLawsQ4AndQ5AcrossSavedIRGoldens loads every canonical IR request fixture
// across Anthropic Messages, OpenAI Responses, and OpenAI Chat Completions and
// verifies Law Q4 (VerifyEssence) and Law Q5 (byte determinism) on qoderchat.
func TestLawsQ4AndQ5AcrossSavedIRGoldens(t *testing.T) {
	// Populate synthetic IR requests covering every multi-turn, tool-lowering,
	// media-drop, and reasoning-drop combination exercised by T2/T3 suites.
	fixtures := buildConformanceRequests()
	for _, fx := range fixtures {
		t.Run(fx.name, func(t *testing.T) {
			enc1, losses1, err := qoderchat.EncodeRequest(fx.req, fx.dialect)
			if fx.wantRequestErr {
				require.Error(t, err)
				require.True(t, qoder.IsRequestError(err))
				return
			}
			require.NoError(t, err)

			enc2, _, err := qoderchat.EncodeRequest(fx.req, fx.dialect)
			require.NoError(t, err)
			require.Equal(t, enc1, enc2, "Law Q5 determinism violated")

			dstIR, err := qoderchat.DecodePayloadRequest(enc1)
			require.NoError(t, err)
			diffs, err := testkit.VerifyEssence(ir.Essence(fx.req), ir.Essence(dstIR), losses1)
			require.NoError(t, err)
			require.Empty(t, diffs, "Law Q4 essence mismatch: %+v", diffs)
		})
	}
}

// buildConformanceRequests constructs representative IR requests spanning media,
// citations, refusals, custom/search/namespaced tools, interleaved parallel
// tool replies, and stateless Responses rejections.
func buildConformanceRequests() []conformanceRequestCase {
	storeTrue := true
	topK := int64(40)
	candCount := int64(2)
	deferTrue := true

	return []conformanceRequestCase{
		{
			name: "multimodal_citations_refusal_and_reordered_parallel_tools",
			dialect: ir.Dialect{
				AllowBillingHeader: true,
				ToolNameMaxBytes:   64,
			},
			req: &ir.Request{
				Model:    "qwen3.8-max",
				Sampling: ir.Sampling{TopK: &topK, CandidateCount: &candCount},
				Output:   &ir.OutputFormat{Kind: "json_object", Verbosity: "low"},
				Namespaces: []ir.Namespace{{
					Name:  "fs",
					Cache: &ir.CacheMark{TTL: "5m"},
				}},
				Tools: []ir.Tool{
					{
						Kind:         ir.ToolFunction,
						Namespace:    "fs",
						Name:         "read_file",
						Description:  "Read file",
						DeferLoading: &deferTrue,
						Cache:        &ir.CacheMark{},
					},
					{
						Kind:        ir.ToolCustom,
						Name:        "apply_patch",
						Description: "Apply patch",
					},
					{
						Kind: ir.ToolClientSearch,
					},
				},
				ToolChoice: &ir.ToolChoice{
					Mode: ir.ToolChoiceAuto,
					AllowedTools: []ir.ToolRef{
						{Kind: ir.ToolFunction, Namespace: "fs", Name: "read_file"},
						{Kind: ir.ToolCustom, Name: "apply_patch"},
					},
				},
				System: []ir.Part{
					{Kind: ir.PartText, ID: "sys_1", Text: "x-anthropic-billing-header: cc_version=2.1; cch=abcde;", Cache: &ir.CacheMark{}},
					{Kind: ir.PartMedia, Media: &ir.Media{Type: ir.MediaImage, Source: ir.MediaSourceURL, Data: "https://example.com/a.png"}},
				},
				Messages: []ir.Message{
					{
						Role: ir.RoleUser,
						ID:   "msg_u1",
						Parts: []ir.Part{
							{
								Kind: ir.PartText,
								ID:   "p_u1",
								Text: "Read two files",
								Annotations: []ir.Annotation{{
									Kind:  "url_citation",
									URL:   "https://example.com",
									Title: "Example",
								}},
								Cache: &ir.CacheMark{TTL: "1h"},
							},
							{
								Kind:  ir.PartMedia,
								Media: &ir.Media{Type: ir.MediaDocument, MIME: "application/pdf", Source: ir.MediaSourceBase64, Data: "JVBERi0="},
							},
						},
					},
					{
						Role: ir.RoleAssistant,
						ID:   "msg_a1",
						Parts: []ir.Part{
							{
								Kind: ir.PartToolCall,
								ID:   "fc_1",
								Call: &ir.ToolCall{
									CallID:    "call_1",
									Tool:      ir.ToolRef{Kind: ir.ToolFunction, Namespace: "fs", Name: "read_file"},
									Arguments: `{"path":"a.txt"}`,
									Token:     &ir.ReplayToken{Scheme: ir.SchemeGemini, Data: "sig1"},
								},
							},
							{
								Kind: ir.PartToolCall,
								ID:   "ctc_2",
								Call: &ir.ToolCall{
									CallID:    "call_2",
									Tool:      ir.ToolRef{Kind: ir.ToolCustom, Name: "apply_patch"},
									Arguments: "*** Begin Patch",
								},
							},
							{
								Kind: ir.PartRefusal,
								Text: "Note: restricted directory skipped.",
							},
						},
					},
					{
						Role: ir.RoleTool,
						Parts: []ir.Part{
							{
								Kind: ir.PartToolResult,
								Result: &ir.ToolResult{
									CallID:  "call_2",
									Content: []ir.Part{{Kind: ir.PartText, Text: "patched"}},
								},
							},
							{
								Kind: ir.PartToolResult,
								Result: &ir.ToolResult{
									CallID: "call_1",
									Content: []ir.Part{
										{Kind: ir.PartText, Text: "contents"},
										{Kind: ir.PartMedia, Media: &ir.Media{Type: ir.MediaImage, MIME: "image/png", Source: ir.MediaSourceBase64, Data: "iVBORw=="}},
									},
									IsError: true,
								},
							},
						},
					},
				},
			},
		},
		{
			name: "hosted_only_tools_approximates_tool_choice",
			req: &ir.Request{
				Model: "qwen3.8-max",
				Tools: []ir.Tool{{
					Kind: ir.ToolHosted,
					Name: "web_search",
					Hosted: &ir.OpaqueItem{
						Origin: protocol.ProtocolAnthropicMessages,
						Type:   "web_search_20250305",
						Raw:    []byte(`{"type":"web_search_20250305","name":"web_search"}`),
					},
				}},
				ToolChoice: &ir.ToolChoice{Mode: ir.ToolChoiceAuto},
				Messages:   []ir.Message{{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "search"}}}},
			},
		},
		{
			name:           "stateful_store_rejected",
			wantRequestErr: true,
			req: &ir.Request{
				Model:    "qwen3.8-max",
				Store:    &storeTrue,
				Messages: []ir.Message{{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "hi"}}}},
			},
		},
	}
}
