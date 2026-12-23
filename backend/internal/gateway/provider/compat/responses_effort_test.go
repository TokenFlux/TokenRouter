package compat

import (
	"testing"

	"github.com/stretchr/testify/require"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
)

// TestModelIdentityPreservesEffortSuffix passes version spellings, effort
// suffixes, vendor prefixes, and an empty ID through model normalization. For
// these provider-free inputs, the returned model text remains unchanged.
func TestModelIdentityPreservesEffortSuffix(t *testing.T) {
	for _, model := range []string{"gpt-5.4-xhigh", "gpt-5.6-sol-max", "gpt-5.1-codex-max", "gpt5.6sol", "vendor/gpt-5.4", "claude-opus-5.5", "claude-opus-5-5", ""} {
		require.Equal(t, model, (gatewayprovider.ModelPolicy{}).NormalizeOpenAI(model))
	}
}

// TestOpenAICompatAnthropicReasoningEffortValueReconciliation reconciles
// explicit max effort against converted values. Explicit max effort preserves
// canonical max when catalog support is unknown while absent effort leaves
// converted values untouched.
func TestOpenAICompatAnthropicReasoningEffortValueReconciliation(t *testing.T) {
	require.Equal(t, "max", OpenAICompatAnthropicReasoningEffortValue("MAX", "gpt-5.6-sol", "xhigh"))
	require.Equal(t, "high", OpenAICompatAnthropicReasoningEffortValue("", "gpt-5.4", "high"))
}
