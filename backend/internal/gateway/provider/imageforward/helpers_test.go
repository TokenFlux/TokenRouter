package imageforward

import (
	"testing"

	"github.com/stretchr/testify/require"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// helpers_test.go resolves production image routes for transport and codec tests.
func selectedImageTarget(t *testing.T, target *gatewayprovider.ExecutionProvider, req *ir.Request, model string) *gatewayprovider.ExecutionProvider {
	t.Helper()
	in := req.ImageIntent()
	source := protocol.ProtocolImagesGenerations
	if in.Edit {
		source = protocol.ProtocolImagesEdits
	}
	ctx := requeststate.WithClientProtocol(t.Context(), source)
	ctx = requeststate.WithImageIntent(ctx, in)
	ctx = requeststate.WithRoutePlan(ctx, routing.Plan(routing.PlanInput{ClientProtocol: source, RequestedModel: model, ImageIntent: in}))
	selected, err := gatewayprovider.ProviderForProtocolAttempt(ctx, target)
	require.NoError(t, err)
	return selected
}
