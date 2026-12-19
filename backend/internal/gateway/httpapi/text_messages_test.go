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

// text_messages_test.go verifies that Messages admission clears the body
// validation memo after PrepareMessages so streaming retains no memo entries.

type messagesMemoProbe struct {
	*openAITextEntryProbe
	t               *testing.T
	runsBeforeClear int
	runsAtExecute   int
	runsAfterExec   int
}

func (p *messagesMemoProbe) PrepareMessages(c *gin.Context, body []byte) error {
	if err := PrepareMessageClientContext(c, body, nil); err != nil {
		return err
	}
	p.runsBeforeClear = requeststate.BodyValidationRuns(c.Request.Context())
	return nil
}

func (p *messagesMemoProbe) Execute(ctx context.Context, in execution.Request, sink upstream.OutputSink) (execution.ExecutionResult, error) {
	p.runsAtExecute = requeststate.BodyValidationRuns(ctx)
	require.NoError(p.t, requeststate.ValidateRequestObject(ctx, in.Body))
	p.runsAfterExec = requeststate.BodyValidationRuns(ctx)
	return p.openAITextEntryProbe.Execute(ctx, in, sink)
}

// TestTextHandler_MessagesClearsBodyValidationMemo verifies that
// PrepareMessageClientContext reuses the ingress validation memo once and that
// prepareMessages clears the memo before Execute runs.
func TestTextHandler_MessagesClearsBodyValidationMemo(t *testing.T) {
	base, _, c, w, _ := newOpenAITextEntryProbe(t, `{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"hi"}]}`)
	c.Request = c.Request.WithContext(requeststate.WithBodyValidationMemo(c.Request.Context()))
	probe := &messagesMemoProbe{openAITextEntryProbe: base, t: t}
	h := NewTextHandler(TextOptions{MaxBodyBytes: 1024 * 1024, MaxSwitches: 2}, probe, probe, probe)

	h.Messages(c)
	require.Equal(t, 200, w.Code)
	require.Equal(t, 1, probe.runsBeforeClear, "PrepareMessageClientContext should reuse the ingress validation memo")
	require.Equal(t, 1, probe.runsAtExecute)
	require.Equal(t, 2, probe.runsAfterExec, "ClearBodyValidationMemo should force revalidation after admission")
}
