package httpapi

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/clientmeta"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// TestTextHandler_ResponsesPassesImageFlagsWithoutForkingContext exercises
// actual Codex headers, image intent and parent-affinity admission together.
func TestTextHandler_ResponsesPassesImageFlagsWithoutForkingContext(t *testing.T) {
	probe, h, c, w, _ := newOpenAITextEntryProbe(t, `{"model":"codex-auto-review","input":"draw a cat","tools":[{"type":"image_generation"}]}`)
	const parent = "11111111-1111-4111-8111-111111111111"
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.1.0")
	c.Request.Header.Set(clientmeta.OpenAISubagentHeader, "guardian")
	c.Request.Header.Set(clientmeta.CodexParentThreadIDHeader, parent)
	h.Responses(c)
	require.Equal(t, 200, w.Code)
	require.NotNil(t, probe.call)
	require.True(t, probe.call.responsesCodexClient)
	require.True(t, probe.call.responsesImageIntent)
	ctx := probe.call.Context()
	require.Same(t, c.Request.Context(), ctx)
	affinity, ok := requeststate.GuardianParentAffinityFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, scheduler.DeriveSessionHash(parent), affinity.CurrentSessionHash)
	require.False(t, requeststate.OpenAIImageGenerationIntentFromContext(ctx))
}
