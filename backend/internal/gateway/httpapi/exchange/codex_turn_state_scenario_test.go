package exchange

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/egress"
)

// TestWriteOpenAIPassthroughResponseHeadersRelaysTurnState copies a state header
// and then processes a response with no state. Output headers must expose
// the first value and remove it when the next source omits it.
func TestWriteOpenAIPassthroughResponseHeadersRelaysTurnState(t *testing.T) {
	destination := http.Header{}
	WriteOpenAIPassthroughResponseHeaders(destination, http.Header{"X-Codex-Turn-State": []string{"blob-p"}}, nil)
	require.Equal(t, "blob-p", destination.Get("X-Codex-Turn-State"))

	WriteOpenAIPassthroughResponseHeaders(destination, http.Header{"Content-Type": []string{"application/json"}}, nil)
	require.Empty(t, destination.Get("X-Codex-Turn-State"))
}

// TestWriteOpenAIPassthroughResponseHeaders_RelaysReasoningIncluded supplies the
// reasoning-included marker under the default response filter. Passthrough output
// must retain that marker so the caller can observe the upstream reasoning signal.
func TestWriteOpenAIPassthroughResponseHeaders_RelaysReasoningIncluded(t *testing.T) {
	dst := http.Header{}
	src := http.Header{}
	src.Set("X-Reasoning-Included", "1")

	WriteOpenAIPassthroughResponseHeaders(
		dst,
		src,
		egress.CompileHeaderFilter(egress.ResponseHeaderOptions{}),
	)
	require.Equal(t, "1", dst.Get("X-Reasoning-Included"))
}
