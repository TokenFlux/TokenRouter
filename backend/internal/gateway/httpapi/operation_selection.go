package httpapi

import (
	"context"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// operation_selection.go reports health against the selected provider and
// its original response, independently of the final error presentation.

// SelectProvider resolves non-text endpoint constraints for media and WS.
type SelectProvider func(
	ctx context.Context,
	groupID *int64,
	previousResponseID string,
	sessionHash string,
	requestedModel string,
	excludedIDs map[int64]struct{},
	requiredTransport egress.OpenAIUpstreamTransport,
	requiredCapability providercore.OpenAIEndpointCapability,
	requireCompact bool,
	previousResponseCanMove bool,
	platformOverride ...string,
) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error)

// OperationSelection binds selection and provider-scoped scheduling effects.
type OperationSelection struct {
	SelectProvider                         SelectProvider
	ReportSelection                        func(*gatewayprovider.SelectionResult, int64, string, bool, *int)
	ObserveOpenAIProviderHealthFailure     func(context.Context, *gatewayprovider.ExecutionProvider, error) bool
	RecordOpenAIProviderSwitchForSelection func(*gatewayprovider.SelectionResult)
}

// ReportScheduleResult reports a selected provider outcome using the
// typed selection-aware reporter when available so only advanced-scheduler
// selections update EWMA statistics (a nil selection records basic cooldown
// recovery without EWMA updates). Non-provider faults skip negative feedback.
func (ports OperationSelection) ReportScheduleResult(
	ctx context.Context,
	selected *gatewayprovider.SelectionResult,
	provider *gatewayprovider.ExecutionProvider,
	model string,
	success bool,
	ttftMs *int,
	err error,
) {
	if provider == nil || provider.Record.ID == 0 {
		return
	}
	if !success {
		// Read the latest dispatch for this provider, never the HTTP status
		// possibly overridden by a client-facing administrator rule.
		status := 0
		if observed := telemetry.UpstreamHTTPStatus(ctx, provider.Record.ID); observed != nil && *observed >= 400 {
			status = *observed
		}
		if IsAnthropicBetaBlockedError(err) || !failover.IsProviderFault(err, status) {
			return
		}
	}
	if ports.ReportSelection != nil {
		if !success && err != nil && ports.ObserveOpenAIProviderHealthFailure != nil {
			ports.ObserveOpenAIProviderHealthFailure(ctx, provider, err)
		}
		ports.ReportSelection(selected, provider.Record.ID, model, success, ttftMs)
	}
}
