package messages

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestEncodeRequestDialectReasoningSamplingAndTools verifies EncodeRequest across
// ultra effort rejection, max effort preservation when ControlsKnown is false,
// Codex effort="none" disabling, budget clamping with max_tokens headroom,
// sampling/stop drops, and custom/search/namespace tool lowering. Every lowered
// or dropped parameter must reconcile cleanly under testkit.VerifyEssence.
func TestEncodeRequestDialectReasoningSamplingAndTools(t *testing.T) {
	_, _, err := EncodeRequest(nil, ir.Dialect{})
	require.Error(t, err)

	base := &ir.Request{
		Model:    "claude-sonnet-4-5",
		Messages: []ir.Message{{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "ping"}}}},
	}

	// "ultra" effort must fail with a validation error.
	ultraReq := base.Clone()
	ultraReq.Reasoning = &ir.ReasoningConfig{Effort: "ultra"}
	_, _, err = EncodeRequest(ultraReq, ir.Dialect{})
	require.Error(t, err)

	// ControlsKnown=false preserves "max" in output_config.effort.
	maxReq := base.Clone()
	maxReq.Reasoning = &ir.ReasoningConfig{Effort: "max"}
	maxBytes, _, err := EncodeRequest(maxReq, ir.Dialect{})
	require.NoError(t, err)
	require.Contains(t, string(maxBytes), `"effort":"max"`)

	// Effort "none" maps to thinking={"type":"disabled"} rather than budget 10240.
	noneReq := base.Clone()
	noneReq.Reasoning = &ir.ReasoningConfig{Effort: "none"}
	noneBytes, _, err := EncodeRequest(noneReq, ir.Dialect{})
	require.NoError(t, err)
	require.Contains(t, string(noneBytes), `"thinking":{"type":"disabled"}`)
	require.NotContains(t, string(noneBytes), `"budget_tokens"`)
	require.Empty(t, testkit.ValidateMessagesRequest(noneBytes, testkit.RequestValidationOptions{StrictTopLevel: true}))

	// Budget-only dialect converts high effort (10240) and raises max_tokens (4096 -> 14336).
	smallMax := int64(4096)
	highBudgetReq := base.Clone()
	highBudgetReq.MaxOutputTokens = &smallMax
	highBudgetReq.Reasoning = &ir.ReasoningConfig{Effort: "high"}
	highBytes, _, err := EncodeRequest(highBudgetReq, ir.Dialect{
		Reasoning: ir.ReasoningCapabilities{
			ControlsKnown: true,
			Budget:        true,
			BudgetMin:     2048,
			BudgetMax:     16000,
		},
	})
	require.NoError(t, err)
	require.Contains(t, string(highBytes), `"budget_tokens":10240`)
	require.Contains(t, string(highBytes), `"max_tokens":14336`)
	require.Empty(t, testkit.ValidateMessagesRequest(highBytes, testkit.RequestValidationOptions{StrictTopLevel: true}))

	// Sampling/stop drops, ultrafast -> speed:"fast", tool lowering, and structured output losses.
	temp := 0.5
	topP := 0.8
	topK := int64(20)
	seed := int64(42)
	freq := 0.1
	pres := 0.2
	cand := int64(3)
	strictTrue := true

	richReq := &ir.Request{
		Model:       "claude-sonnet-4-5",
		ServiceTier: "ultrafast",
		UserID:      "u_fallback",
		Sampling: ir.Sampling{
			Temperature:      &temp,
			TopP:             &topP,
			TopK:             &topK,
			Seed:             &seed,
			FrequencyPenalty: &freq,
			PresencePenalty:  &pres,
			CandidateCount:   &cand,
		},
		Stop: []string{"END"},
		Output: &ir.OutputFormat{
			Kind:        "json_schema",
			Name:        "eval_schema",
			Description: "Schema desc",
			Strict:      &strictTrue,
			Verbosity:   "low",
			Schema:      jsontext.Value(`{"type":"object","properties":{"v":{"type":"string"}}}`),
		},
		Tools: []ir.Tool{
			{Kind: ir.ToolHosted, Name: "web_search", Hosted: &ir.OpaqueItem{Origin: protocol.ProtocolOpenAIResponses, Type: "web_search", Raw: jsontext.Value(`{"type":"web_search"}`)}},
			{Kind: ir.ToolCustom, Namespace: "dev", Name: "apply_patch", Description: "Apply patch"},
			{Kind: ir.ToolClientSearch, Name: "tool_search"},
			{Kind: ir.ToolFunction, Name: "no_schema_fn"},
		},
		ToolChoice: &ir.ToolChoice{
			Mode:         ir.ToolChoiceRequired,
			AllowedTools: []ir.ToolRef{{Kind: ir.ToolCustom, Namespace: "dev", Name: "apply_patch"}},
		},
		Messages: []ir.Message{{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "run"}}}},
	}

	encoded, losses, err := EncodeRequest(richReq, ir.Dialect{
		DropTemperature:   true,
		DropTopP:          true,
		DropTopK:          true,
		OmitStopSequences: true,
	})
	require.NoError(t, err)
	require.Empty(t, testkit.ValidateMessagesRequest(encoded, testkit.RequestValidationOptions{StrictTopLevel: true}))
	require.Contains(t, string(encoded), `"speed":"fast"`)
	require.Contains(t, string(encoded), `"metadata":{"user_id":"u_fallback"}`)
	require.Contains(t, string(encoded), `"dev__apply_patch"`)
	require.Contains(t, string(encoded), `"tool_search"`)

	redecoded, err := DecodeRequest(encoded)
	require.NoError(t, err)
	diffs, err := testkit.VerifyEssence(ir.Essence(richReq), ir.Essence(redecoded), losses)
	require.NoError(t, err)
	require.Empty(t, diffs, testkit.FormatJSONDiff(diffs))
}
