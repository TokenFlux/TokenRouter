package selection

import (
	"context"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// text.go translates admitted text routing constraints into a single scheduler call.
// Client identity stays stable when the mapped model or provider changes.

// TextRequest carries the route and exclusions for one serial selection.
type TextRequest struct {
	RetryProviderID    int64
	GroupID            *int64
	RequestedModel     string
	RoutingModel       string
	SessionHash        string
	PreviousResponseID string
	ForcedPlatform     string
	RequiredCapability provider.OpenAIEndpointCapability
	RequireCompact     bool
	Excluded           map[int64]struct{}
}

// SelectText uses the admitted group's basic or advanced scheduler. HTTP
// continuation is always pinned to the originating credential.
func (s *Compatible) SelectText(ctx context.Context, in TextRequest) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
	ctx = scheduler.WithRetryProvider(ctx, in.RetryProviderID)
	capability := in.RequiredCapability
	if intent := requeststate.ImageIntentFromContext(ctx); capability == "" && !intent.Explicit && !intent.Infer {
		capability = provider.OpenAIEndpointCapabilityTextGeneration
	}
	return s.SelectProviderWithSchedulerForCapabilityAndRoutingModel(ctx, in.GroupID, in.PreviousResponseID, in.SessionHash, in.RequestedModel, in.RoutingModel, in.Excluded, egress.OpenAIUpstreamTransportAny, capability, in.RequireCompact, false, in.ForcedPlatform)
}
