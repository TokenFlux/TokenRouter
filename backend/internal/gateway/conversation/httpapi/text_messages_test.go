package httpapi

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// text_messages_test.go verifies that Messages admission clears the body
// validation memo after PrepareMessages so streaming retains no memo entries.

// TestTextHandler_MessagesClearsBodyValidationMemo verifies that
// PrepareMessageClientContext reuses the ingress validation memo once and that
// prepareMessages clears the memo before Execute runs.
func TestTextHandler_MessagesClearsBodyValidationMemo(t *testing.T) {
	_, h, c, w, _ := newOpenAITextEntryProbe(t, `{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"hi"}]}`)
	c.Request = c.Request.WithContext(requeststate.WithBodyValidationMemo(c.Request.Context()))
	var atPlanning, atExecute, after int
	plan := h.bindings.PlanRoute
	h.bindings.PlanRoute = func(ctx context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
		atPlanning = requeststate.BodyValidationRuns(ctx)
		return plan(ctx, key, model)
	}
	h.run = func(s *textSession) {
		atExecute = requeststate.BodyValidationRuns(s.Context())
		require.NoError(t, requeststate.ValidateRequestObject(s.Context(), s.body))
		after = requeststate.BodyValidationRuns(s.Context())
	}
	h.Messages(c)
	require.Equal(t, 200, w.Code)
	require.Equal(t, 1, atPlanning, "message detection and ingress must share validation")
	require.Equal(t, 1, atExecute)
	require.Equal(t, 2, after, "admission clears memo before forwarding")
}
