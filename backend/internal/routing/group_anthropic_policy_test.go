package routing

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// group_anthropic_policy_test.go checks normalization and runtime default
// fallbacks for group Anthropic Fast Mode, 1M Context, and prompt-cache
// policies using pure struct inputs with no external repository dependencies.

// TestGroupAnthropicPolicyNormalization passes blank, mixed-case, whitespace,
// and unsupported strings into every group Anthropic policy normalizer. Each
// normalizer must resolve blanks to its schema default, canonicalize valid
// inputs, and reject unrecognized values with an error.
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

	t.Run("cache breakpoint policy normalization", func(t *testing.T) {
		got, err := NormalizeGroupAnthropicCacheBreakpointPolicy("")
		require.NoError(t, err)
		require.Equal(t, GroupAnthropicCacheBreakpointPolicyPassthrough, got)

		for _, raw := range []string{" PASSTHROUGH ", "Converted_Only", "inject_if_missing", "REWRITE"} {
			normalized, normErr := NormalizeGroupAnthropicCacheBreakpointPolicy(raw)
			require.NoError(t, normErr, raw)
			require.NotEmpty(t, normalized)
		}

		_, err = NormalizeGroupAnthropicCacheBreakpointPolicy("auto")
		require.Error(t, err)
	})

	t.Run("cache breakpoint mode normalization", func(t *testing.T) {
		got, err := NormalizeGroupAnthropicCacheBreakpointMode("")
		require.NoError(t, err)
		require.Equal(t, GroupAnthropicCacheBreakpointModeExplicit, got)

		for _, raw := range []string{" EXPLICIT ", "Top_Level"} {
			normalized, normErr := NormalizeGroupAnthropicCacheBreakpointMode(raw)
			require.NoError(t, normErr, raw)
			require.NotEmpty(t, normalized)
		}

		_, err = NormalizeGroupAnthropicCacheBreakpointMode("automatic")
		require.Error(t, err)
	})

	t.Run("cache ttl policy normalization", func(t *testing.T) {
		got, err := NormalizeGroupAnthropicCacheTTLPolicy("")
		require.NoError(t, err)
		require.Equal(t, GroupAnthropicCacheTTLPolicyFollowRequest, got)

		for _, raw := range []string{" FOLLOW_REQUEST ", "5M", "1H"} {
			normalized, normErr := NormalizeGroupAnthropicCacheTTLPolicy(raw)
			require.NoError(t, normErr, raw)
			require.NotEmpty(t, normalized)
		}

		_, err = NormalizeGroupAnthropicCacheTTLPolicy("30m")
		require.Error(t, err)
	})
}

// TestGroupEffectiveAnthropicPolicySettings checks nil, empty, malformed, and
// explicitly configured groups. Runtime reads must fall back to filter for Fast
// Mode, pass for 1M Context, passthrough for cache breakpoints, explicit for
// breakpoint mode, and follow_request for cache TTL whenever values are invalid.
func TestGroupEffectiveAnthropicPolicySettings(t *testing.T) {
	defaults := GroupAnthropicPolicySettings{
		FastPolicy:            GroupAnthropicFastPolicyFilter,
		Context1MPolicy:       GroupAnthropicContext1MPolicyPass,
		CacheBreakpointPolicy: GroupAnthropicCacheBreakpointPolicyPassthrough,
		CacheBreakpointMode:   GroupAnthropicCacheBreakpointModeExplicit,
		CacheTTLPolicy:        GroupAnthropicCacheTTLPolicyFollowRequest,
	}

	var nilGroup *Group
	require.Equal(t, defaults, nilGroup.EffectiveAnthropicPolicySettings())

	malformed := &Group{
		AnthropicFastPolicy:            "unknown",
		AnthropicContext1MPolicy:       "unknown",
		AnthropicCacheBreakpointPolicy: "unknown",
		AnthropicCacheBreakpointMode:   "unknown",
		AnthropicCacheTTLPolicy:        "unknown",
	}
	require.Equal(t, defaults, malformed.EffectiveAnthropicPolicySettings())

	configured := &Group{
		AnthropicFastPolicy:            " FORCE_FAST ",
		AnthropicContext1MPolicy:       " BLOCK ",
		AnthropicCacheBreakpointPolicy: " CONVERTED_ONLY ",
		AnthropicCacheBreakpointMode:   " TOP_LEVEL ",
		AnthropicCacheTTLPolicy:        " 1H ",
	}
	require.Equal(t, GroupAnthropicPolicySettings{
		FastPolicy:            GroupAnthropicFastPolicyForceFast,
		Context1MPolicy:       GroupAnthropicContext1MPolicyBlock,
		CacheBreakpointPolicy: GroupAnthropicCacheBreakpointPolicyConvertedOnly,
		CacheBreakpointMode:   GroupAnthropicCacheBreakpointModeTopLevel,
		CacheTTLPolicy:        GroupAnthropicCacheTTLPolicy1h,
	}, configured.EffectiveAnthropicPolicySettings())
}
