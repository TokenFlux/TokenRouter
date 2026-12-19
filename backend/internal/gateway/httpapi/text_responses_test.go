package httpapi

import (
	"context"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// text_responses_test.go verifies that Responses admission keeps a single
// request context across Guardian affinity enrichment while passing Codex and
// image-intent flags on execution.TextState for selection-time attachment.

type responsesContextProbe struct {
	*openAITextEntryProbe
	execCtx context.Context
}

func (p *responsesContextProbe) GuardianContext(ctx context.Context, _ *gin.Context, _ []byte, _ string) context.Context {
	p.mark("guardian")
	return requeststate.WithGuardianParentAffinity(ctx, requeststate.GuardianParentAffinity{CurrentSessionHash: "parent-abc"})
}

func (p *responsesContextProbe) ExplicitImageIntent(string, string, []byte) bool {
	return true
}

func (p *responsesContextProbe) Execute(ctx context.Context, in execution.Request, sink upstream.OutputSink) (execution.ExecutionResult, error) {
	p.execCtx = ctx
	return p.openAITextEntryProbe.Execute(ctx, in, sink)
}

// TestTextHandler_ResponsesPassesImageFlagsWithoutForkingContext verifies that
// Responses forwards Codex and explicit image-intent markers via TextState and
// delivers Guardian parent affinity on the single execution context without
// setting OpenAIImageGenerationIntent request-wide during admission.
func TestTextHandler_ResponsesPassesImageFlagsWithoutForkingContext(t *testing.T) {
	base, _, c, w, _ := newOpenAITextEntryProbe(t, `{"model":"gpt-5.4","input":"draw a cat"}`)
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.1.0")
	probe := &responsesContextProbe{openAITextEntryProbe: base}
	h := NewTextHandler(TextOptions{MaxBodyBytes: 1024 * 1024, MaxSwitches: 2}, probe, probe, probe)

	h.Responses(c)
	require.Equal(t, 200, w.Code)
	require.NotNil(t, probe.call)
	require.True(t, probe.call.Text.ResponsesCodexClient)
	require.True(t, probe.call.Text.ResponsesImageIntent)
	require.NotNil(t, probe.execCtx)

	affinity, ok := requeststate.GuardianParentAffinityFromContext(probe.execCtx)
	require.True(t, ok)
	require.Equal(t, "parent-abc", affinity.CurrentSessionHash)
	require.False(t, requeststate.OpenAIImageGenerationIntentFromContext(probe.execCtx))
}
