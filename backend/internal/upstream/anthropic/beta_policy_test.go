package anthropic

import (
	"testing"

	"github.com/stretchr/testify/require"

	wire "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
)

// beta_policy_test.go tests group-level Anthropic Fast Mode and 1M Context
// policy evaluation, body fast-speed detection, and synthesized token block
// checks against pure header and JSON body fixtures.

// TestHasFastSpeed exercises empty bodies, non-fast speed fields, and case or
// whitespace variants of speed="fast". Only normalized fast declarations return
// true so policy checks do not reject unrelated speed strings.
func TestHasFastSpeed(t *testing.T) {
	require.False(t, HasFastSpeed(nil))
	require.False(t, HasFastSpeed([]byte(`{"model":"claude-opus-4-6"}`)))
	require.False(t, HasFastSpeed([]byte(`{"speed":"standard"}`)))
	require.True(t, HasFastSpeed([]byte(`{"speed":"fast"}`)))
	require.True(t, HasFastSpeed([]byte(`{"speed":" FAST "}`)))
}

// TestEvaluateGroupBetaPolicy covers pass, filter, and block combinations for
// Anthropic Fast Mode and 1M Context. Block checks must catch both header
// tokens and body fast requests, while filter always populates FilterSet.
func TestEvaluateGroupBetaPolicy(t *testing.T) {
	t.Run("default filter fast and pass 1m", func(t *testing.T) {
		res := EvaluateGroupBetaPolicy(GroupBetaPolicy{FastPolicy: "filter", Context1MPolicy: "pass"}, wire.BetaContext1M, false)
		require.Nil(t, res.BlockErr)
		require.Contains(t, res.FilterSet, wire.BetaFastMode)
		require.NotContains(t, res.FilterSet, wire.BetaContext1M)
	})

	t.Run("block fast via body speed without beta header", func(t *testing.T) {
		res := EvaluateGroupBetaPolicy(GroupBetaPolicy{FastPolicy: "block", Context1MPolicy: "pass"}, "", true)
		require.NotNil(t, res.BlockErr)
		require.Contains(t, res.BlockErr.Error(), wire.BetaFastMode)
	})

	t.Run("block context 1m via beta header", func(t *testing.T) {
		res := EvaluateGroupBetaPolicy(GroupBetaPolicy{FastPolicy: "follow_request", Context1MPolicy: "block"}, wire.BetaContext1M, false)
		require.NotNil(t, res.BlockErr)
		require.Contains(t, res.BlockErr.Error(), wire.BetaContext1M)
	})

	t.Run("filter both populates both tokens even on empty header", func(t *testing.T) {
		res := EvaluateGroupBetaPolicy(GroupBetaPolicy{FastPolicy: "filter", Context1MPolicy: "filter"}, "", false)
		require.Nil(t, res.BlockErr)
		require.Contains(t, res.FilterSet, wire.BetaFastMode)
		require.Contains(t, res.FilterSet, wire.BetaContext1M)
	})
}

// TestCheckGroupBetaPolicyBlockForTokens checks synthesized token lists against
// group block settings. Matching Fast Mode or 1M Context tokens return typed
// blocking errors, while unrelated tokens and empty slices pass through.
func TestCheckGroupBetaPolicyBlockForTokens(t *testing.T) {
	require.Nil(t, CheckGroupBetaPolicyBlockForTokens(GroupBetaPolicy{FastPolicy: "block", Context1MPolicy: "block"}, nil))
	require.Nil(t, CheckGroupBetaPolicyBlockForTokens(GroupBetaPolicy{FastPolicy: "block", Context1MPolicy: "block"}, []string{"interleaved-thinking-2025-05-14"}))

	fastErr := CheckGroupBetaPolicyBlockForTokens(GroupBetaPolicy{FastPolicy: "block"}, []string{wire.BetaFastMode})
	require.NotNil(t, fastErr)
	require.Contains(t, fastErr.Error(), wire.BetaFastMode)

	ctxErr := CheckGroupBetaPolicyBlockForTokens(GroupBetaPolicy{Context1MPolicy: "block"}, []string{wire.BetaContext1M})
	require.NotNil(t, ctxErr)
	require.Contains(t, ctxErr.Error(), wire.BetaContext1M)
}
