package httpapi

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// reasoning_effort_policy.go binds the group's fixed effort before selection.
// Group fallback starts from the same canonical client bytes. Provider retries
// reuse the prepared request without applying any mapping a second time.

// PrepareTextRoute preserves client intent for usage and returns the body and
// route together so provider mapping, admission and pricing see one effort.
// The plan already includes Key and group model rewrites.
// @project-doc docs/domains/routing_and_billing.md#group_reasoning_effort
func PrepareTextRoute(ctx context.Context, group *routing.Group, plan routing.RoutePlan, source protocol.ProtocolID, body []byte) (context.Context, routing.RoutePlan, []byte, error) {
	requested := requeststate.ExtractRoutingReasoningEffortForContext(ctx, body, source)
	if requeststate.ResponsesFeatures(ctx).Persistent {
		requested = "persistent"
	}
	if requeststate.RequestedReasoningEffortFromContext(ctx) == nil {
		ctx = requeststate.WithRequestedReasoningEffort(ctx, requested)
	}
	updated, changed, err := requeststate.ApplyReasoningEffortPolicy(ctx, body, source, plan.Models().GroupMappedModel, group.EffortPolicy())
	if err != nil {
		return ctx, plan, body, err
	}
	effort := requested
	if changed {
		effort = requeststate.ExtractRoutingReasoningEffortForContext(ctx, updated, source)
	}
	if current, _ := requeststate.ClientProtocolFromContext(ctx); current == "" {
		ctx = requeststate.WithClientProtocol(ctx, source)
	}
	if plan.ClientProtocol() == "" {
		plan = plan.WithClientProtocol(source)
	}
	plan = plan.WithReasoningEffort(effort)
	ctx = requeststate.WithRoutingReasoningEffort(ctx, plan.ReasoningEffort())
	return requeststate.WithRoutePlan(ctx, plan), plan, updated, nil
}

// bindTextRoute publishes admission on the live HTTP context. Denials keep
// requested effort for diagnostics and never reach a provider.
func bindTextRoute(c *gin.Context, group *routing.Group, plan routing.RoutePlan, source protocol.ProtocolID, body []byte) (routing.RoutePlan, []byte, error) {
	ctx, plan, updated, err := PrepareTextRoute(c.Request.Context(), group, plan, source, body)
	c.Request = c.Request.WithContext(ctx)
	if err != nil {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
	}
	return plan, updated, err
}
