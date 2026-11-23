package generatecontent

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestEncodeRequestThinkingResolutionHeadroomAndMixedTools verifies
// ResolveGeminiThinking budget/level selection, EnsureMaxTokensGreaterThanBudget
// headroom padding, sampling/stop omission flags, and Antigravity mixed client/server
// includeServerSideToolInvocations injection.
func TestEncodeRequestThinkingResolutionHeadroomAndMixedTools(t *testing.T) {
	maxOut := int64(1024)
	budget := int64(2048)
	temp := 0.7
	topP := 0.95
	topK := int64(32)
	outLimit := 8192

	req := &ir.Request{
		MaxOutputTokens: &maxOut,
		Sampling: ir.Sampling{
			Temperature: &temp,
			TopP:        &topP,
			TopK:        &topK,
		},
		Stop: []string{"<STOP>"},
		Reasoning: &ir.ReasoningConfig{
			Mode:         "enabled",
			BudgetTokens: &budget,
		},
		Output: &ir.OutputFormat{
			Kind:   "json_schema",
			Schema: jsontext.Value(`{"type":"object","properties":{"ok":{"type":"boolean"}},"additionalProperties":false}`),
		},
		Tools: []ir.Tool{
			{
				Kind:        ir.ToolFunction,
				Name:        "query_metrics",
				Description: "Query metric series",
				InputSchema: jsontext.Value(`{"type":"object","properties":{"metric":{"type":"string","minLength":2}},"required":["metric"]}`),
			},
			{
				Kind: ir.ToolHosted,
				Name: "web_search_20250305",
				Hosted: &ir.OpaqueItem{
					Origin: protocol.ProtocolAnthropicMessages,
					Type:   "web_search_20250305",
					Raw:    jsontext.Value(`{"type":"web_search_20250305","name":"web_search"}`),
				},
			},
		},
		Messages: []ir.Message{
			{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "Check metrics and search"}}},
		},
	}

	dialect := ir.Dialect{
		Tools:             ir.ToolSupportFunction | ir.ToolSupportHostedWebSearch,
		SchemaDialect:     ir.SchemaAntigravity,
		DropTemperature:   true,
		DropTopP:          true,
		DropTopK:          true,
		OmitStopSequences: true,
		Reasoning: ir.ReasoningCapabilities{
			ControlsKnown: true,
			Budget:        true,
			ForceBudget:   true,
			BudgetMin:     1024,
			BudgetMax:     16384,
			BudgetPadding: 2048,
			OutputLimit:   &outLimit,
		},
	}

	encoded, losses, err := EncodeRequest(req, dialect)
	require.NoError(t, err)
	require.NotEmpty(t, losses)

	violations := testkit.ValidateGeminiRequest(encoded, testkit.RequestValidationOptions{
		DialectRules: []string{"antigravity-schema"},
	})
	require.Empty(t, violations, "unexpected Antigravity request violations: %v\nencoded=%s", violations, string(encoded))

	s := string(encoded)
	// maxOutputTokens (1024) <= budget (2048) raises maxOutputTokens to 2048 + 2048 = 4096.
	require.Contains(t, s, `"maxOutputTokens":4096`)
	require.Contains(t, s, `"thinkingBudget":2048`)
	require.Contains(t, s, `"includeServerSideToolInvocations":true`)
	require.NotContains(t, s, `"temperature"`)
	require.NotContains(t, s, `"topP"`)
	require.NotContains(t, s, `"topK"`)
	require.NotContains(t, s, `"stopSequences"`)

	redecoded, err := DecodeRequest(encoded)
	require.NoError(t, err)
	// Align auto-adjusted MaxOutputTokens and summary before VerifyEssence checks all reported losses.
	redecoded.MaxOutputTokens = req.MaxOutputTokens
	redecoded.Reasoning = req.Reasoning
	diffs, err := testkit.VerifyEssence(ir.Essence(req), ir.Essence(redecoded), losses)
	require.NoError(t, err)
	require.Empty(t, diffs, testkit.FormatJSONDiff(diffs))
}

// TestEncodeRequestLevelOnlyModelAndUnsupportedThinkingErrors verifies effort
// rank fallback on Gemini 3 level-only models and explicit capability errors on
// models that forbid thinking or disabling thinking.
func TestEncodeRequestLevelOnlyModelAndUnsupportedThinkingErrors(t *testing.T) {
	budget := int64(2048)
	req := &ir.Request{
		Reasoning: &ir.ReasoningConfig{
			Mode:         "enabled",
			BudgetTokens: &budget,
		},
		Messages: []ir.Message{
			{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "Think in levels"}}},
		},
	}

	encoded, _, err := EncodeRequest(req, ir.Dialect{
		Reasoning: ir.ReasoningCapabilities{
			ControlsKnown: true,
			Efforts:       []string{"low", "high"},
		},
	})
	require.NoError(t, err)
	// Budget 2048 maps to "medium", which clamps down to greatest allowed <= medium ("low").
	require.Contains(t, string(encoded), `"thinkingLevel":"low"`)

	unsupported := false
	_, _, err = EncodeRequest(req, ir.Dialect{
		Reasoning: ir.ReasoningCapabilities{
			ControlsKnown: true,
			Supported:     &unsupported,
		},
	})
	require.Error(t, err)

	zero := int64(0)
	disableReq := &ir.Request{
		Reasoning: &ir.ReasoningConfig{
			Mode:         "disabled",
			BudgetTokens: &zero,
		},
		Messages: req.Messages,
	}
	_, _, err = EncodeRequest(disableReq, ir.Dialect{
		Reasoning: ir.ReasoningCapabilities{
			ControlsKnown: true,
			Toggle:        false,
			Budget:        true,
		},
	})
	require.Error(t, err)
}
