package testkit

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// TestSupportedLossKindsCoversAllIRLosses reconciles a multi-turn EssenceDoc
// pair across all twenty-two initial ir.LossKind handlers and injects silent
// text and schema mutations. Reported losses must explain every difference,
// while unreported edits or missing target schemas must fail verification.
func TestSupportedLossKindsCoversAllIRLosses(t *testing.T) {
	expected := []ir.LossKind{
		ir.LossAnnotationDropped,
		ir.LossCacheMarkDropped,
		ir.LossCandidateCountIgnored,
		ir.LossClientMarkerDropped,
		ir.LossExtraDropped,
		ir.LossHostedToolDropped,
		ir.LossIDRewritten,
		ir.LossMediaRelocated,
		ir.LossMediaUnsupported,
		ir.LossOpaqueItemDropped,
		ir.LossOutputFormatApproximated,
		ir.LossPartsReordered,
		ir.LossReasoningTextDropped,
		ir.LossReasoningTextInlined,
		ir.LossReplayTokenDropped,
		ir.LossSamplingDropped,
		ir.LossSchemaApproximated,
		ir.LossStopDropped,
		ir.LossSystemRelocated,
		ir.LossToolChoiceApproximated,
		ir.LossToolLowered,
		ir.LossToolPairingRepaired,
	}
	require.Equal(t, expected, SupportedLossKinds())

	temp := 0.7
	topK := int64(40)
	candCount := int64(2)
	src := ir.EssenceDoc{
		System: []ir.EssencePart{
			{Kind: ir.PartText, Text: "x-anthropic-billing-header: cch=123;"},
			{Kind: ir.PartText, Text: "Core rule", CacheTTL: "5m"},
		},
		Messages: []ir.EssenceMessage{
			{Role: ir.RoleDeveloper, Parts: []ir.EssencePart{{Kind: ir.PartText, Text: "Dev rule"}}},
			{
				Role:     ir.RoleUser,
				ID:       "msg_u1",
				HasExtra: true,
				Parts: []ir.EssencePart{
					{
						Kind:        ir.PartText,
						Text:        "Hello",
						Annotations: []ir.EssenceAnnotation{{URL: "https://example.com"}},
					},
					{
						Kind:  ir.PartMedia,
						Media: &ir.EssenceMedia{Type: ir.MediaAudio, Source: ir.MediaSourceBase64, ContentHash: "aud1"},
					},
					{Kind: ir.PartOpaque, OpaqueType: "openai_responses:compaction"},
				},
			},
			{
				Role: ir.RoleAssistant,
				Parts: []ir.EssencePart{
					{
						Kind: ir.PartToolCall,
						Call: &ir.EssenceToolCall{
							CallID:    "call_orig",
							Tool:      ir.ToolRef{Kind: ir.ToolCustom, Name: "apply_patch"},
							Arguments: "*** Begin Patch",
						},
					},
					{
						Kind: ir.PartReasoning,
						Reasoning: &ir.EssenceReasoning{
							Segments: []string{"plan step"},
							Token:    &ir.EssenceToken{Scheme: ir.SchemeAnthropic, Data: "sig1"},
						},
					},
				},
			},
			{
				Role: ir.RoleTool,
				Parts: []ir.EssencePart{
					{
						Kind: ir.PartToolResult,
						Result: &ir.EssenceToolResult{
							CallID: "call_orig",
							Content: []ir.EssencePart{
								{Kind: ir.PartText, Text: "patched"},
								{Kind: ir.PartMedia, Media: &ir.EssenceMedia{Type: ir.MediaImage, MIME: "image/png", Source: ir.MediaSourceBase64, ContentHash: "img_hash"}},
							},
						},
					},
					{
						Kind:   ir.PartToolResult,
						Result: &ir.EssenceToolResult{CallID: "orphan_call", Content: []ir.EssencePart{{Kind: ir.PartText, Text: "stale"}}},
					},
				},
			},
		},
		Tools: []ir.EssenceTool{
			{Kind: ir.ToolCustom, Name: "apply_patch", Description: "patch file", FormatHash: "fmt1"},
			{Kind: ir.ToolHosted, Name: "web_search", HostedType: "openai_responses:web_search"},
		},
		ToolChoice: &ir.EssenceToolChoice{Mode: ir.ToolChoiceAuto},
		Sampling:   ir.Sampling{Temperature: &temp, TopK: &topK, CandidateCount: &candCount},
		Stop:       []string{"STOP"},
		Output:     &ir.EssenceOutputFormat{Kind: "json_schema", Name: "out", SchemaHash: "sch_orig"},
		HasExtra:   true,
	}

	dst := ir.EssenceDoc{
		System: []ir.EssencePart{
			{Kind: ir.PartText, Text: "Core rule\nDev rule"},
		},
		Messages: []ir.EssenceMessage{
			{
				Role: ir.RoleUser,
				ID:   "msg_rewritten",
				Parts: []ir.EssencePart{
					{Kind: ir.PartText, Text: "Hello"},
				},
			},
			{
				Role: ir.RoleAssistant,
				Parts: []ir.EssencePart{
					{Kind: ir.PartText, Text: "plan step"},
					{
						Kind: ir.PartToolCall,
						Call: &ir.EssenceToolCall{
							CallID:    "call_new",
							Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: "apply_patch"},
							Arguments: `{"input":"*** Begin Patch"}`,
						},
					},
				},
			},
			{
				Role: ir.RoleTool,
				Parts: []ir.EssencePart{
					{
						Kind: ir.PartToolResult,
						Result: &ir.EssenceToolResult{
							CallID:  "call_new",
							Content: []ir.EssencePart{{Kind: ir.PartText, Text: "patched"}},
						},
					},
				},
			},
			{
				Role: ir.RoleUser,
				Parts: []ir.EssencePart{
					{Kind: ir.PartText, Text: "[Tool output image for call_new]"},
					{Kind: ir.PartMedia, Media: &ir.EssenceMedia{Type: ir.MediaImage, MIME: "image/png", Source: ir.MediaSourceBase64, ContentHash: "img_hash"}},
				},
			},
		},
		Tools: []ir.EssenceTool{
			{Kind: ir.ToolFunction, Name: "apply_patch", Description: "patch file", SchemaHash: "sch_lowered"},
		},
		Sampling: ir.Sampling{Temperature: &temp},
		Output:   &ir.EssenceOutputFormat{Kind: "json_object"},
	}

	losses := []ir.Loss{
		{Kind: ir.LossClientMarkerDropped, Path: "system[0]"},
		{Kind: ir.LossCacheMarkDropped, Path: "system[0]"},
		{Kind: ir.LossSystemRelocated, Path: "messages[0]"},
		{Kind: ir.LossExtraDropped, Path: ""},
		{Kind: ir.LossExtraDropped, Path: "messages[0]"},
		{Kind: ir.LossIDRewritten, Path: "messages[0].id"},
		{Kind: ir.LossAnnotationDropped, Path: "messages[0].parts[0]"},
		{Kind: ir.LossMediaUnsupported, Path: "messages[0].parts[1]"},
		{Kind: ir.LossOpaqueItemDropped, Path: "messages[0].parts[1]"},
		{Kind: ir.LossReplayTokenDropped, Path: "messages[1].parts[1]"},
		{Kind: ir.LossReasoningTextInlined, Path: "messages[1].parts[1]"},
		{Kind: ir.LossToolLowered, Path: "messages[1].parts[0]"},
		{Kind: ir.LossIDRewritten, Path: "messages[1].parts[0].call_id"},
		{Kind: ir.LossPartsReordered, Path: "messages[1]"},
		{Kind: ir.LossToolPairingRepaired, Path: "messages[2].parts[1]"},
		{Kind: ir.LossMediaRelocated, Path: "messages[2].parts[0]"},
		{Kind: ir.LossHostedToolDropped, Path: "tools[1]"},
		{Kind: ir.LossToolLowered, Path: "tools[0]"},
		{Kind: ir.LossToolChoiceApproximated, Path: "tool_choice"},
		{Kind: ir.LossSamplingDropped, Path: "sampling.top_k"},
		{Kind: ir.LossCandidateCountIgnored, Path: "sampling.candidate_count"},
		{Kind: ir.LossStopDropped, Path: "stop"},
		{Kind: ir.LossOutputFormatApproximated, Path: "output"},
	}

	diffs, err := VerifyEssence(src, dst, losses)
	require.NoError(t, err)
	require.Empty(t, diffs, FormatJSONDiff(diffs))

	// Silent mutation of Hello -> Tampered without a Loss must be caught.
	tampered := dst
	tampered.Messages = append([]ir.EssenceMessage(nil), dst.Messages...)
	tampered.Messages[0].Parts = []ir.EssencePart{{Kind: ir.PartText, Text: "Tampered"}}
	diffs, err = VerifyEssence(src, tampered, losses)
	require.NoError(t, err)
	require.NotEmpty(t, diffs)

	// Reporting schema_approximated when dst completely lost the schema must error.
	badSchemaSrc := ir.EssenceDoc{Tools: []ir.EssenceTool{{Kind: ir.ToolFunction, Name: "fn", SchemaHash: "h1"}}}
	badSchemaDst := ir.EssenceDoc{Tools: []ir.EssenceTool{{Kind: ir.ToolFunction, Name: "fn", SchemaHash: ""}}}
	_, err = VerifyEssence(badSchemaSrc, badSchemaDst, []ir.Loss{{Kind: ir.LossSchemaApproximated, Path: "tools[0].input_schema"}})
	require.Error(t, err)
}
