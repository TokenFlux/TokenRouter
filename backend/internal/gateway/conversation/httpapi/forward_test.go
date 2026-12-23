package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// forward_test.go verifies stage-specific client messages emitted for
// unhandled TextPreparationError failures and late image-slot acquisition
// during text forwarding.

// TestTextSession_ForwardWritesStageSpecificPreparationMessage checks that
// route-binding, pricing, and generic TextPreparationError values render their
// corresponding safe message instead of always claiming pricing failed.
func TestTextSession_ForwardWritesStageSpecificPreparationMessage(t *testing.T) {
	cases := []struct {
		name string
		err  *gatewayexchange.TextPreparationError
		want string
	}{
		{
			name: "route",
			err:  &gatewayexchange.TextPreparationError{Cause: errors.New("boom"), Message: "Failed to prepare provider route"},
			want: "Failed to prepare provider route",
		},
		{
			name: "pricing",
			err:  &gatewayexchange.TextPreparationError{Cause: errors.New("boom"), Message: "Failed to check model pricing"},
			want: "Failed to check model pricing",
		},
		{
			name: "default",
			err:  &gatewayexchange.TextPreparationError{Cause: errors.New("boom")},
			want: "Failed to prepare request",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.err.ClientMessage())
		})
	}
}

// TestTextSession_ForwardConversationAcquiresLateImageSlot verifies that
// forwardConversation calls acquireImage when the resolved attempt operation is
// an image operation, stopping before Exchange when denied, and skipping
// acquireImage for ordinary text operations.
func TestTextSession_ForwardConversationAcquiresLateImageSlot(t *testing.T) {
	for _, tc := range []struct {
		name          string
		explicit      bool
		allow         bool
		wantAcquire   int
		wantExchanges int
		wantStop      bool
	}{
		{name: "image allowed", explicit: true, allow: true, wantAcquire: 1, wantExchanges: 1},
		{name: "image denied", explicit: true, allow: false, wantAcquire: 1, wantExchanges: 0, wantStop: true},
		{name: "text skips acquire", explicit: false, allow: false, wantAcquire: 0, wantExchanges: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			groupID := int64(1)
			group := &routing.Group{ID: groupID, Status: routing.StatusActive}
			plan := routing.Plan(routing.PlanInput{
				GroupID:        &groupID,
				Group:          group,
				ClientProtocol: protocol.ProtocolOpenAIResponses,
				RequestedModel: "gpt-5",
				GroupMapping:   routing.GroupMappingResult{MappedModel: "gpt-5"},
			}).WithImageIntent(protocol.ImageIntent{Explicit: tc.explicit})
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			ctx := requeststate.WithRoutePlan(requeststate.WithClientProtocol(requeststate.WithGroup(req.Context(), group), protocol.ProtocolOpenAIResponses), plan)
			c.Request = req.WithContext(ctx)

			target := gatewayprovider.NewExecutionProvider(&provider.Record{
				ID:       1,
				Platform: capability.PlatformOpenAI,
				Type:     capability.ProviderTypeAPIKey,
			})
			var acquired, exchanges int
			session := &textSession{
				source:      protocol.ProtocolOpenAIResponses,
				c:           c,
				provider:    target,
				forwardBody: []byte(`{"model":"gpt-5"}`),
				acquireImage: func() bool {
					acquired++
					return tc.allow
				},
				bindings: AttemptBindings{
					Forward: ForwardPorts{
						Exchange: func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, gatewayexchange.TextExchange) (*gatewayexecution.Observation, error) {
							exchanges++
							return &gatewayexecution.Observation{}, nil
						},
					},
				},
			}
			out := session.forwardConversation(c.Request.Context())
			require.Equal(t, tc.wantAcquire, acquired)
			require.Equal(t, tc.wantExchanges, exchanges)
			require.Equal(t, tc.wantStop, out.Stop)
		})
	}
}
