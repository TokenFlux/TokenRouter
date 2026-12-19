package requeststate

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
)

// reasoning_effort_policy_test.go covers effort selection and atomic rewrites.

// TestApplyReasoningEffortPolicy combines explicit field shapes, mapped
// levels, scoped model matches and ceiling actions. The result must match the
// expected chosen value or return unchanged original bytes with typed denial
// evidence.
func TestApplyReasoningEffortPolicy(t *testing.T) {
	tests := []struct {
		name      string                              // case label for diagnostics
		body      string                              // JSON request fixture text
		max       string                              // configured group effort ceiling
		overLimit string                              // configured ceiling overflow action
		mappings  []accessview.ReasoningEffortMapping // model-scoped effort mapping fixtures
		// path selects a field-value assertion when nonempty. An empty path skips
		// that comparison after the case's error and changed-result checks complete.
		path    string // JSON path asserted when nonempty
		want    string // expected selected effort spelling
		changed bool   // expected adopted rewrite presence
		deny    bool   // typed rejection expected flag
	}{
		{name: "nested caps high", body: `{"reasoning":{"effort":"xhigh"}}`, max: "medium", path: "reasoning.effort", want: "medium", changed: true},
		{name: "flat caps high", body: `{"reasoning_effort":"high"}`, max: "low", path: "reasoning_effort", want: "low", changed: true},
		{name: "Anthropic output config caps max", body: `{"output_config":{"effort":"max"}}`, max: "xhigh", path: "output_config.effort", want: "xhigh", changed: true},
		{name: "Gemini camelCase thinkingLevel caps high", body: `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"}}}`, max: "medium", path: "generationConfig.thinkingConfig.thinkingLevel", want: "medium", changed: true},
		{name: "Gemini snake_case thinking_level deny over ceiling", body: `{"generation_config":{"thinking_config":{"thinking_level":"HIGH"}}}`, max: "low", overLimit: routing.ReasoningEffortOverLimitDeny, deny: true},
		{name: "does not raise omitted", body: `{"model":"gpt-5"}`, max: "low", path: "reasoning_effort", want: "", changed: false},
		{name: "keeps lower value", body: `{"reasoning_effort":"low"}`, max: "high", path: "reasoning_effort", want: "low", changed: false},
		{name: "normalizes request alias", body: `{"reasoning_effort":"x-high"}`, max: "xhigh", path: "reasoning_effort", want: "xhigh", changed: true},
		{name: "caps max below its distinct rank", body: `{"reasoning_effort":"max"}`, max: "xhigh", path: "reasoning_effort", want: "xhigh", changed: true},
		{name: "keeps xhigh below max", body: `{"reasoning_effort":"xhigh"}`, max: "max", path: "reasoning_effort", want: "xhigh", changed: false},
		{name: "ignores stale none ceiling", body: `{"reasoning_effort":"high"}`, max: "none", path: "reasoning_effort", want: "high", changed: false},
		{name: "caps both shapes", body: `{"reasoning":{"effort":"high"},"reasoning_effort":"xhigh"}`, max: "low", path: "reasoning.effort", want: "low", changed: true},
		{name: "maps before cap", body: `{"reasoning":{"effort":"MAX"}}`, max: "medium", mappings: []accessview.ReasoningEffortMapping{{From: "max", To: "xhigh"}}, path: "reasoning.effort", want: "medium", changed: true},
		{name: "maps none when configured", body: `{"reasoning":{"effort":"none"}}`, mappings: []accessview.ReasoningEffortMapping{{From: "none", To: "low"}}, path: "reasoning.effort", want: "low", changed: true},
		{name: "does not chain mappings", body: `{"reasoning_effort":"max"}`, mappings: []accessview.ReasoningEffortMapping{{From: "max", To: "xhigh"}, {From: "xhigh", To: "low"}}, path: "reasoning_effort", want: "xhigh", changed: true},
		{name: "keeps unknown without mapping", body: `{"reasoning_effort":"future"}`, max: "low", path: "reasoning_effort", want: "future", changed: false},
		{name: "keeps non string value", body: `{"reasoning_effort":{"level":"high"}}`, max: "low", path: "reasoning_effort.level", want: "high", changed: false},
		{name: "deny rejects over ceiling", body: `{"reasoning_effort":"high"}`, max: "low", overLimit: routing.ReasoningEffortOverLimitDeny, deny: true},
		{name: "deny keeps value at ceiling", body: `{"reasoning_effort":"low"}`, max: "low", overLimit: routing.ReasoningEffortOverLimitDeny, path: "reasoning_effort", want: "low"},
		{name: "deny after mapping still over ceiling", body: `{"reasoning":{"effort":"max"}}`, max: "medium", overLimit: routing.ReasoningEffortOverLimitDeny, mappings: []accessview.ReasoningEffortMapping{{From: "max", To: "xhigh"}}, deny: true},
		{name: "deny allows mapping under ceiling", body: `{"reasoning":{"effort":"max"}}`, max: "medium", overLimit: routing.ReasoningEffortOverLimitDeny, mappings: []accessview.ReasoningEffortMapping{{From: "max", To: "low"}}, path: "reasoning.effort", want: "low", changed: true},
		{name: "deny ignored without ceiling", body: `{"reasoning_effort":"high"}`, overLimit: routing.ReasoningEffortOverLimitDeny, path: "reasoning_effort", want: "high"},
		{
			name:     "prefix mapping applies to matching model",
			body:     `{"model":"gpt-5.4","reasoning_effort":"max"}`,
			mappings: []accessview.ReasoningEffortMapping{{From: "max", To: "low", MatchType: routing.ReasoningEffortMatchPrefix, Model: "gpt"}},
			path:     "reasoning_effort",
			want:     "low",
			changed:  true,
		},
		{
			name:     "prefix mapping skips non matching model",
			body:     `{"model":"o3","reasoning_effort":"max"}`,
			mappings: []accessview.ReasoningEffortMapping{{From: "max", To: "low", MatchType: routing.ReasoningEffortMatchPrefix, Model: "gpt"}},
			path:     "reasoning_effort",
			want:     "max",
			changed:  false,
		},
		{
			name: "exact mapping beats prefix",
			body: `{"model":"gpt-5.4","reasoning":{"effort":"max"}}`,
			mappings: []accessview.ReasoningEffortMapping{
				{From: "max", To: "low", MatchType: routing.ReasoningEffortMatchPrefix, Model: "gpt"},
				{From: "max", To: "medium", MatchType: routing.ReasoningEffortMatchExact, Model: "gpt-5.4"},
			},
			path:    "reasoning.effort",
			want:    "medium",
			changed: true,
		},
		{
			name: "longer prefix beats shorter prefix",
			body: `{"model":"gpt-5.4","reasoning_effort":"max"}`,
			mappings: []accessview.ReasoningEffortMapping{
				{From: "max", To: "low", MatchType: routing.ReasoningEffortMatchPrefix, Model: "gpt"},
				{From: "max", To: "high", MatchType: routing.ReasoningEffortMatchPrefix, Model: "gpt-5"},
			},
			path:    "reasoning_effort",
			want:    "high",
			changed: true,
		},
		{
			name: "falls back to global mapping when no model scope hits",
			body: `{"model":"o3","reasoning_effort":"max"}`,
			mappings: []accessview.ReasoningEffortMapping{
				{From: "max", To: "low", MatchType: routing.ReasoningEffortMatchPrefix, Model: "gpt"},
				{From: "max", To: "medium"},
			},
			path:    "reasoning_effort",
			want:    "medium",
			changed: true,
		},
		{
			name: "model scoped mapping still respects ceiling",
			body: `{"model":"gpt-5.4","reasoning":{"effort":"max"}}`,
			max:  "medium",
			mappings: []accessview.ReasoningEffortMapping{
				{From: "max", To: "xhigh", MatchType: routing.ReasoningEffortMatchPrefix, Model: "gpt"},
			},
			path:    "reasoning.effort",
			want:    "medium",
			changed: true,
		},
		{
			name:     "model match is case insensitive",
			body:     `{"model":"GPT-5.4","reasoning_effort":"MAX"}`,
			mappings: []accessview.ReasoningEffortMapping{{From: "max", To: "low", MatchType: routing.ReasoningEffortMatchExact, Model: "gpt-5.4"}},
			path:     "reasoning_effort",
			want:     "low",
			changed:  true,
		},
		{
			name:     "suffix mapping applies to matching model",
			body:     `{"model":"gpt-5.4-mini","reasoning_effort":"max"}`,
			mappings: []accessview.ReasoningEffortMapping{{From: "max", To: "low", MatchType: routing.ReasoningEffortMatchSuffix, Model: "mini"}},
			path:     "reasoning_effort",
			want:     "low",
			changed:  true,
		},
		{
			name:     "suffix mapping skips non matching model",
			body:     `{"model":"gpt-5.4","reasoning_effort":"max"}`,
			mappings: []accessview.ReasoningEffortMapping{{From: "max", To: "low", MatchType: routing.ReasoningEffortMatchSuffix, Model: "mini"}},
			path:     "reasoning_effort",
			want:     "max",
			changed:  false,
		},
		{
			name: "exact mapping beats suffix",
			body: `{"model":"gpt-5.4-mini","reasoning":{"effort":"max"}}`,
			mappings: []accessview.ReasoningEffortMapping{
				{From: "max", To: "low", MatchType: routing.ReasoningEffortMatchSuffix, Model: "mini"},
				{From: "max", To: "medium", MatchType: routing.ReasoningEffortMatchExact, Model: "gpt-5.4-mini"},
			},
			path:    "reasoning.effort",
			want:    "medium",
			changed: true,
		},
		{
			name: "longer suffix beats shorter suffix",
			body: `{"model":"gpt-5.4-mini","reasoning_effort":"max"}`,
			mappings: []accessview.ReasoningEffortMapping{
				{From: "max", To: "low", MatchType: routing.ReasoningEffortMatchSuffix, Model: "i"},
				{From: "max", To: "high", MatchType: routing.ReasoningEffortMatchSuffix, Model: "mini"},
			},
			path:    "reasoning_effort",
			want:    "high",
			changed: true,
		},
		{
			name: "longer affix beats the other affix",
			body: `{"model":"gpt-5.4-mini","reasoning_effort":"max"}`,
			mappings: []accessview.ReasoningEffortMapping{
				{From: "max", To: "low", MatchType: routing.ReasoningEffortMatchSuffix, Model: "mini"},
				{From: "max", To: "high", MatchType: routing.ReasoningEffortMatchPrefix, Model: "gpt-5.4"},
			},
			path:    "reasoning_effort",
			want:    "high",
			changed: true,
		},
		{
			name:     "empty type and model apply to every model",
			body:     `{"model":"o3","reasoning_effort":"max"}`,
			mappings: []accessview.ReasoningEffortMapping{{From: "max", To: "low"}},
			path:     "reasoning_effort",
			want:     "low",
			changed:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed, err := ApplyReasoningEffortPolicy(t.Context(), []byte(tt.body), "", gjson.Get(tt.body, "model").String(), routing.ReasoningEffortPolicy{Max: tt.max, Mappings: tt.mappings, OverLimit: tt.overLimit})
			if tt.deny {
				require.Error(t, err)
				var overLimit *routing.ReasoningEffortOverLimitError
				require.ErrorAs(t, err, &overLimit)
				require.False(t, changed)
				require.Equal(t, tt.body, string(got))
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.changed, changed)
			if tt.path != "" {
				require.Equal(t, tt.want, gjson.GetBytes(got, tt.path).String())
			}
		})
	}
}

// TestRequestedReasoningEffortContext captures a padded client choice before
// rewriting. Reading must return its trimmed max label and nil for a separate
// context with no captured evidence.
func TestRequestedReasoningEffortContext(t *testing.T) {
	ctx := WithRequestedReasoningEffort(context.Background(), " max ")
	got := RequestedReasoningEffortFromContext(ctx)
	require.NotNil(t, got)
	require.Equal(t, "max", *got)
	require.Nil(t, RequestedReasoningEffortFromContext(context.Background()))
}

// TestApplyReasoningEffortPolicyForModel_GeminiOutOfBandModel verifies
// model-scoped effort mappings on a Gemini payload lacking a top-level model
// field. Supplying requestModel out of band must select the matching rule.
func TestApplyReasoningEffortPolicyForModel_GeminiOutOfBandModel(t *testing.T) {
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"}}}`)
	mappings := []accessview.ReasoningEffortMapping{
		{From: "high", To: "low", MatchType: routing.ReasoningEffortMatchPrefix, Model: "gemini-2.5"},
	}
	got, changed, err := ApplyReasoningEffortPolicy(t.Context(), body, protocol.ProtocolGeminiGenerateContent, "gemini-2.5-pro", routing.ReasoningEffortPolicy{Mappings: mappings})
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "LOW", gjson.GetBytes(got, "generationConfig.thinkingConfig.thinkingLevel").String())
}

// TestPersistentEffortTransitions simulates Codex pinning the initial effort
// while selecting new modes through input updates. Only the active fixed
// effort can be capped, and disabled alone has no reporting label.
func TestPersistentEffortTransitions(t *testing.T) {
	body := []byte(`{"reasoning":{"effort":"max"},"input":[{"type":"configuration_update","reasoning":{"effort":"disabled"}}]}`)
	out, changed, err := ApplyReasoningEffortPolicy(t.Context(), body, protocol.ProtocolOpenAIResponses, "", routing.ReasoningEffortPolicy{Max: "low", OverLimit: "deny"})
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, body, out)
	require.Nil(t, ResponsesEffort(out, false))
	withClock := []byte(`{"reasoning":{"effort":"max"},"tools":[{"type":"namespace","name":"clock","tools":[{"type":"function","name":"sleep"}]}],"input":[{"type":"configuration_update","reasoning":{"effort":"disabled"}}]}`)
	unchanged, changedClock, clockErr := ApplyReasoningEffortPolicy(t.Context(), withClock, protocol.ProtocolOpenAIResponses, "", routing.ReasoningEffortPolicy{Max: "low", OverLimit: "deny"})
	require.NoError(t, clockErr)
	require.False(t, changedClock)
	require.Equal(t, withClock, unchanged)
	require.Equal(t, "persistent", *RequestedResponsesEffort(body, true))
	require.Equal(t, "persistent", *ResponsesEffort(out, true))
	back := []byte(`{"reasoning":{"effort":"disabled"},"input":[{"type":"configuration_update","reasoning":{"effort":"disabled"}},{"type":"configuration_update","reasoning":{"effort":"high"}}]}`)
	out, changed, err = ApplyReasoningEffortPolicy(t.Context(), back, protocol.ProtocolOpenAIResponses, "", routing.ReasoningEffortPolicy{Max: "low", OverLimit: "downgrade"})
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "high", *RequestedResponsesEffort(back, true))
	require.Equal(t, "low", *ResponsesEffort(out, true))
	require.Equal(t, "disabled", gjson.GetBytes(out, "input.0.reasoning.effort").String())
	require.Equal(t, "disabled", gjson.GetBytes(out, "reasoning.effort").String())
}

// TestGeminiGroupEffortPaths keeps routing, admission and stripping aligned
// for SDK spellings and native count wrappers. Budgets remain independent.
func TestGeminiGroupEffortPaths(t *testing.T) {
	source := protocol.ProtocolGeminiGenerateContent
	for _, raw := range []string{
		`{"generation_config":{"thinkingConfig":{"thinking_level":"MAX","thinkingBudget":128}}}`,
		`{"generateContentRequest":{"generationConfig":{"thinkingConfig":{"thinkingLevel":"MAX","thinkingBudget":128}}}}`,
		`{"generate_content_request":{"generation_config":{"thinking_config":{"thinking_level":"MAX","thinkingBudget":128}}}}`,
	} {
		body := []byte(raw)
		require.Equal(t, "max", ExtractRoutingReasoningEffort(body, source))
		_, _, err := ApplyReasoningEffortPolicy(t.Context(), body, source, "gemini", routing.ReasoningEffortPolicy{Max: "medium", OverLimit: "deny"})
		require.Error(t, err)
		got, changed, err := ApplyReasoningEffortPolicy(t.Context(), body, source, "gemini", routing.ReasoningEffortPolicy{Max: "medium"})
		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, "medium", ExtractRoutingReasoningEffort(got, source))
		require.Equal(t, "medium", *ExtractGeminiReasoningEffortFromBody(got))
		stripped := StripWireReasoningEffort(got, source)
		require.Empty(t, ExtractRoutingReasoningEffort(stripped, source))
		require.Contains(t, string(stripped), `"thinkingBudget":128`)
	}
}
