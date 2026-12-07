package routing

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// group_anthropic_policy_test.go checks normalization and runtime default
// fallbacks for group Anthropic Fast Mode and 1M Context policies using
// pure struct inputs with no external repository dependencies.

// TestGroupAnthropicPolicyNormalization verifies blank defaults, case and
// whitespace canonicalization, and rejection of unsupported values for group
// Anthropic Fast Mode and 1M Context policies.
func TestGroupAnthropicPolicyNormalization(t *testing.T) {
	t.Run("fast policy normalization", func(t *testing.T) {
		got, err := NormalizeGroupAnthropicFastPolicy("")
		require.NoError(t, err)
		require.Equal(t, GroupAnthropicFastPolicyFilter, got)

		for _, raw := range []string{" follow_request ", "FORCE_FAST", "Filter", "BLOCK"} {
			normalized, normErr := NormalizeGroupAnthropicFastPolicy(raw)
			require.NoError(t, normErr, raw)
			require.NotEmpty(t, normalized)
		}

		_, err = NormalizeGroupAnthropicFastPolicy("pass")
		require.Error(t, err)
	})

	t.Run("context 1m policy normalization", func(t *testing.T) {
		got, err := NormalizeGroupAnthropicContext1MPolicy("")
		require.NoError(t, err)
		require.Equal(t, GroupAnthropicContext1MPolicyPass, got)

		for _, raw := range []string{" PASS ", "Filter", "BLOCK"} {
			normalized, normErr := NormalizeGroupAnthropicContext1MPolicy(raw)
			require.NoError(t, normErr, raw)
			require.NotEmpty(t, normalized)
		}

		_, err = NormalizeGroupAnthropicContext1MPolicy("force_on")
		require.Error(t, err)
	})
}

// TestGroupEffectiveAnthropicPolicySettings checks nil, empty, malformed, and
// explicitly configured groups. Runtime reads must fall back to filter for Fast
// Mode and pass for 1M Context whenever stored values are missing or invalid.
func TestGroupEffectiveAnthropicPolicySettings(t *testing.T) {
	var nilGroup *Group
	require.Equal(t, GroupAnthropicPolicySettings{
		FastPolicy:      GroupAnthropicFastPolicyFilter,
		Context1MPolicy: GroupAnthropicContext1MPolicyPass,
	}, nilGroup.EffectiveAnthropicPolicySettings())

	malformed := &Group{
		AnthropicFastPolicy:      "unknown",
		AnthropicContext1MPolicy: "unknown",
	}
	require.Equal(t, GroupAnthropicPolicySettings{
		FastPolicy:      GroupAnthropicFastPolicyFilter,
		Context1MPolicy: GroupAnthropicContext1MPolicyPass,
	}, malformed.EffectiveAnthropicPolicySettings())

	configured := &Group{
		AnthropicFastPolicy:      " FORCE_FAST ",
		AnthropicContext1MPolicy: " BLOCK ",
	}
	require.Equal(t, GroupAnthropicPolicySettings{
		FastPolicy:      GroupAnthropicFastPolicyForceFast,
		Context1MPolicy: GroupAnthropicContext1MPolicyBlock,
	}, configured.EffectiveAnthropicPolicySettings())
}
