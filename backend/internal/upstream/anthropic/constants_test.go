package anthropic

import (
	"testing"

	"github.com/stretchr/testify/require"

	wire "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
)

// TestFullClaudeCodeMimicryBetas_DoesNotDefaultRedactThinking reads the
// built-in mimic token slice. It contains Claude Code, OAuth, and interleaved
// thinking while leaving redact-thinking out of the default set.
func TestFullClaudeCodeMimicryBetas_DoesNotDefaultRedactThinking(t *testing.T) {
	required := FullClaudeCodeMimicryBetas()

	require.NotContains(t, required, "redact-thinking-2026-02-12")
	require.Contains(t, required, wire.BetaClaudeCode)
	require.Contains(t, required, wire.BetaOAuth)
	require.Contains(t, required, wire.BetaInterleavedThinking)
}
