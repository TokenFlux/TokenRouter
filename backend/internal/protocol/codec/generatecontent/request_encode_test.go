package generatecontent

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestEncodeRequestThinkingResolutionHeadroomAndMixedTools encodes a request
// combining positive thinking budgets, cramped maxOutputTokens, dialect-dropped
// sampling controls, and mixed client/hosted tools. EncodeRequest must pad
// maxOutputTokens above thinkingBudget, set includeServerSideToolInvocations,
// and pass strict antigravity-schema validation.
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

// TestEncodeRequestLevelOnlyModelAndUnsupportedThinkingErrors encodes thinking
// requests against Gemini 3 level-only models and capability-restricted dialects.
// Level-only models must clamp budgets to compatible thinkingLevel ranks, whereas
// models forbidding thinking or toggle disabling must return an error.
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

// TestEncodeRequestThinkingMetadataGuardAndUpstreamIncludeThoughts checks
// ResolveGeminiThinking parity on metadata-only ReasoningConfig values and
// unlisted upstream models with ControlsKnown=false. Configs carrying only
// IncludeEncrypted or Summary must omit thinkingConfig without error, while
// enabled upstream thinking emits includeThoughts=true without unrequested budgets.
func TestEncodeRequestThinkingMetadataGuardAndUpstreamIncludeThoughts(t *testing.T) {
	msgs := []ir.Message{
		{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "Plain prompt"}}},
	}

	// 1. Metadata-only IncludeEncrypted/Summary without Mode, Effort, or BudgetTokens
	// must NOT error on non-reasoning models (e.g. gemini-2.0-flash) or inject thinkingBudget=-1.
	unsupported := false
	for _, metaOnly := range []*ir.ReasoningConfig{
		{IncludeEncrypted: true},
		{Summary: "auto"},
		{IncludeEncrypted: true, Summary: "detailed"},
	} {
		encUnsupported, _, err := EncodeRequest(&ir.Request{
			Reasoning: metaOnly,
			Messages:  msgs,
		}, ir.Dialect{
			SchemaDialect: ir.SchemaGemini,
			Reasoning: ir.ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     &unsupported,
			},
		})
		require.NoError(t, err)
		require.NotContains(t, string(encUnsupported), `"thinkingConfig"`)

		encBudgetModel, _, err := EncodeRequest(&ir.Request{
			Reasoning: metaOnly,
			Messages:  msgs,
		}, ir.Dialect{
			SchemaDialect: ir.SchemaGemini,
			Reasoning: ir.ReasoningCapabilities{
				ControlsKnown: true,
				Budget:        true,
				ForceBudget:   true,
			},
		})
		require.NoError(t, err)
		require.NotContains(t, string(encBudgetModel), `"thinkingConfig"`)
	}

	// 2. Upstream Gemini dialect with ControlsKnown=false still sets includeThoughts=true
	// when Messages/Chat enables effort without setting Summary or IncludeEncrypted.
	encUnlistedEffort, _, err := EncodeRequest(&ir.Request{
		Reasoning: &ir.ReasoningConfig{
			Mode:   "enabled",
			Effort: "high",
		},
		Messages: msgs,
	}, ir.Dialect{
		SchemaDialect: ir.SchemaGemini,
	})
	require.NoError(t, err)
	require.Contains(t, string(encUnlistedEffort), `"includeThoughts":true`)
	require.Contains(t, string(encUnlistedEffort), `"thinkingLevel":"high"`)
	require.NotContains(t, string(encUnlistedEffort), `"thinkingBudget"`)

	// 3. Adaptive mode without an explicit BudgetTokens pointer under ControlsKnown=false
	// emits includeThoughts=true without injecting thinkingBudget=-1.
	encUnlistedAdaptive, _, err := EncodeRequest(&ir.Request{
		Reasoning: &ir.ReasoningConfig{
			Mode: "adaptive",
		},
		Messages: msgs,
	}, ir.Dialect{
		SchemaDialect: ir.SchemaGemini,
	})
	require.NoError(t, err)
	require.Contains(t, string(encUnlistedAdaptive), `"includeThoughts":true`)
	require.NotContains(t, string(encUnlistedAdaptive), `"thinkingBudget"`)
}
