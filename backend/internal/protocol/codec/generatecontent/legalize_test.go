package generatecontent

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestLegalizeStepSignaturesReorderingMediaRelocationAndOrphans verifies
// step-initial PlaceholderToken injection (4b05d79a5), out-of-order tool_result
// reordering, nested tool_result media relocation, system/developer folding, and
// orphan call/result pruning while checking VerifyEssence across all Loss paths.
func TestLegalizeStepSignaturesReorderingMediaRelocationAndOrphans(t *testing.T) {
	req := &ir.Request{
		System: []ir.Part{{Kind: ir.PartText, Text: "Root system"}},
		Messages: []ir.Message{
			{
				Role:  ir.RoleDeveloper,
				Parts: []ir.Part{{Kind: ir.PartText, Text: "Developer addendum"}},
			},
			{
				Role:  ir.RoleUser,
				ID:    "msg_u_1",
				Parts: []ir.Part{{Kind: ir.PartText, Text: "Run checks"}},
			},
			{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{
					{
						Kind: ir.PartReasoning,
						Reasoning: &ir.Reasoning{
							Segments: []string{"Unsigned thought dropped on standard Gemini"},
						},
					},
					{
						Kind: ir.PartToolCall,
						Call: &ir.ToolCall{
							CallID:    "call_a",
							Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: "fn_a"},
							Arguments: `{"step":1}`,
						},
					},
					{
						Kind: ir.PartToolCall,
						Call: &ir.ToolCall{
							CallID:    "call_b",
							Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: "fn_b"},
							Arguments: `{"step":2}`,
						},
					},
					{
						Kind: ir.PartToolCall,
						Call: &ir.ToolCall{
							CallID:    "call_orphan",
							Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: "fn_orphan"},
							Arguments: `{}`,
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
							CallID: "call_b",
							Content: []ir.Part{
								{Kind: ir.PartText, Text: "second completed first"},
								{Kind: ir.PartMedia, Media: &ir.Media{Type: ir.MediaImage, MIME: "image/png", Source: ir.MediaSourceBase64, Data: "AAAA"}},
							},
						},
					},
					{
						Kind: ir.PartToolResult,
						Result: &ir.ToolResult{
							CallID:  "call_a",
							Content: []ir.Part{{Kind: ir.PartText, Text: "first completed second"}},
						},
					},
					{
						Kind: ir.PartToolResult,
						Result: &ir.ToolResult{
							CallID:  "call_stray",
							Content: []ir.Part{{Kind: ir.PartText, Text: "stray"}},
						},
					},
				},
			},
		},
		Tools: []ir.Tool{
			{Kind: ir.ToolFunction, Name: "fn_a"},
			{Kind: ir.ToolFunction, Name: "fn_b"},
		},
	}

	dialect := ir.Dialect{
		SchemaDialect:    ir.SchemaGemini,
		PlaceholderToken: "skip_thought_signature_validator",
	}
	encoded, losses, err := EncodeRequest(req, dialect)
	require.NoError(t, err)

	violations := testkit.ValidateGeminiRequest(encoded, testkit.RequestValidationOptions{
		DialectRules: []string{"gemini-signature"},
	})
	require.Empty(t, violations, "gemini-signature violations: %v\nencoded=%s", violations, string(encoded))

	// First call in step receives PlaceholderToken; second call in same step stays unsigned (4b05d79a5).
	s := string(encoded)
	require.Contains(t, s, `"id":"call_a"`)
	require.Contains(t, s, `"thoughtSignature":"skip_thought_signature_validator"`)
	require.Equal(t, 1, countSubstring(s, "skip_thought_signature_validator"))

	redecoded, err := DecodeRequest(encoded)
	require.NoError(t, err)
	// Strip the injected placeholder token from redecoded call_a before Essence comparison
	// because convert's ReplayScheme layer handles placeholder injection outside Loss accounting.
	redecoded.Messages[1].Parts[0].Call.Token = nil

	diffs, err := testkit.VerifyEssence(ir.Essence(req), ir.Essence(redecoded), losses)
	require.NoError(t, err)
	require.Empty(t, diffs, testkit.FormatJSONDiff(diffs))
}

// TestAntigravityClaudeUnsignedThinkingInlinesAndStripsThinkingConfig verifies
// that unsigned historical reasoning under SchemeAntigravityClaude downgrades to
// visible text with LossReasoningTextInlined and clears generationConfig.thinkingConfig.
func TestAntigravityClaudeUnsignedThinkingInlinesAndStripsThinkingConfig(t *testing.T) {
	budget := int64(2048)
	maxOut := int64(8192)
	req := &ir.Request{
		MaxOutputTokens: &maxOut,
		Reasoning: &ir.ReasoningConfig{
			Mode:         "enabled",
			BudgetTokens: &budget,
			Summary:      "auto",
		},
		Messages: []ir.Message{
			{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "Question 1"}}},
			{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{
					{
						Kind: ir.PartReasoning,
						Reasoning: &ir.Reasoning{
							Segments: []string{"Step 1 analysis", "Step 2 conclusion"},
						},
					},
					{Kind: ir.PartText, Text: "Answer 1"},
				},
			},
			{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "Question 2"}}},
		},
		Extra: ir.Extra{
			Origin: protocol.ProtocolAnthropicMessages,
		},
	}

	encoded, losses, err := EncodeRequest(req, ir.Dialect{
		ReplayScheme:  ir.SchemeAntigravityClaude,
		SchemaDialect: ir.SchemaAntigravity,
		Reasoning: ir.ReasoningCapabilities{
			ControlsKnown: true,
			Budget:        true,
			ForceBudget:   true,
		},
	})
	require.NoError(t, err)
	require.Equal(t, []ir.Loss{{
		Kind: ir.LossReasoningTextInlined,
		Path: "messages[1].parts[0]",
	}}, losses)

	s := string(encoded)
	require.NotContains(t, s, `"thinkingConfig"`)
	require.Contains(t, s, `"Step 1 analysisStep 2 conclusion"`)

	redecoded, err := DecodeRequest(encoded)
	require.NoError(t, err)
	// Restore Reasoning on redecoded only to verify message/part Essence reconciliation.
	redecoded.Reasoning = req.Reasoning
	diffs, err := testkit.VerifyEssence(ir.Essence(req), ir.Essence(redecoded), losses)
	require.NoError(t, err)
	require.Empty(t, diffs, testkit.FormatJSONDiff(diffs))
}

// countSubstring counts non-overlapping occurrences of sub inside s.
func countSubstring(s, sub string) int {
	n := 0
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			n++
			i += len(sub) - 1
		}
	}
	return n
}
