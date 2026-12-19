package provider

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestModelIdentityPreservesEffortSuffix passes version spellings, effort
// suffixes, vendor prefixes, and an empty ID through model normalization. For
// these provider-free inputs, the returned model text remains unchanged.
func TestModelIdentityPreservesEffortSuffix(t *testing.T) {
	for _, model := range []string{"gpt-5.4-xhigh", "gpt-5.6-sol-max", "gpt-5.1-codex-max", "gpt5.6sol", "vendor/gpt-5.4", "claude-opus-5.5", "claude-opus-5-5", ""} {
		require.Equal(t, model, (ModelPolicy{}).NormalizeOpenAI(model))
	}
}

// TestExtractAnthropicOutputEffortBytesAndValueReconciliation reads raw
// output_config.effort bytes and reconciles explicit max effort against
// converted values. Extracted max effort preserves canonical max when catalog
// support is unknown while absent effort leaves converted values untouched.
func TestExtractAnthropicOutputEffortBytesAndValueReconciliation(t *testing.T) {
	raw := []byte(`{"model":"claude-opus-4-6","extra":9007199254740993,"output_config":{"effort":"MAX"}}`)
	effort := ExtractAnthropicOutputEffortBytes(raw)
	require.Equal(t, "MAX", effort)
	require.Equal(t, "max", OpenAICompatAnthropicReasoningEffortValue(effort, "gpt-5.6-sol", "xhigh"))
	require.Equal(t, "high", OpenAICompatAnthropicReasoningEffortValue(ExtractAnthropicOutputEffortBytes([]byte(`{"model":"x"}`)), "gpt-5.4", "high"))
}
