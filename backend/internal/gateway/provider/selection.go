package provider

import (
	textflow "github.com/TokenFlux/TokenRouter/internal/gateway/text"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/scheduler/policy"
)

// selection.go represents selected provider resources and captures route
// information for the text provider loop.
// Provider selection can return an occupied slot or a plan for waiting until
// capacity becomes available. The result also carries the advanced scheduler
// parameters chosen for this request, while text capture records the selected
// route and retry limit for the provider loop.

// SelectionResult describes the chosen execution target, capacity outcome, and
// request feedback configuration.
type SelectionResult struct {
	Provider *ExecutionProvider // chosen request execution target
	// Acquired and ReleaseFunc describe the selection's held provider slot.
	// The execution owner releases an acquired slot after its upstream work ends;
	// WaitPlan supplies a later admission path when no slot was acquired.
	//
	// provider slot acquisition result
	Acquired bool
	// acquired provider slot cleanup
	ReleaseFunc func()
	// optional provider wait admission
	WaitPlan *scheduler.ProviderWaitPlan
	// advanced selection was used
	AdvancedScheduler bool
	// AdvancedSchedulerFeedback holds the parameters resolved for this selection;
	// completion uses them so intervening settings changes cannot alter this request's feedback.
	AdvancedSchedulerFeedback *policy.FeedbackConfig
	// RequestedModel and RoutingModel preserve client and group-mapped model
	// identifiers so execution feedback records matching model latency aliases.
	RequestedModel string
	RoutingModel   string
	// PreserveStickyBinding suppresses immediate session-cache writes on deferred
	// wait-slot acquisition when selection escaped or preserved an older binding.
	PreserveStickyBinding bool
	// StickyRebindOnSuccess instructs the forwarding caller to overwrite the
	// stored session binding after a health-escaped attempt succeeds upstream.
	StickyRebindOnSuccess bool
	// DegradedFastSwitch instructs the forwarding caller to suppress same-provider
	// pool retries when the chosen target is already degraded and peers exist.
	DegradedFastSwitch bool
}

// CaptureTextSelection captures candidate routing, pool retry count, and
// provider eligibility for the text loop. The target must be nonnil; an absent
// candidate is represented by PlanProvided=false while the snapshot still
// supplies provider state.
func CaptureTextSelection(provider *ExecutionProvider) textflow.Selection {
	plan, provided := ExecutionCandidatePlan(provider)
	return textflow.Selection{Provider: ExecutionSnapshot(provider), RetryLimit: provider.View().GetPoolModeRetryCount(), Plan: plan, PlanProvided: provided}
}

// CaptureTextSelectionForResult captures text loop routing and suppresses
// same-provider pool retries when selection requested fast degraded failover.
// Nil selection metadata or healthy targets retain the provider's configured
// pool retry count.
func CaptureTextSelectionForResult(selection *SelectionResult, provider *ExecutionProvider) textflow.Selection {
	captured := CaptureTextSelection(provider)
	if selection != nil && selection.DegradedFastSwitch {
		// Suppress same-provider pool retries on already degraded targets so
		// failover reaches healthy group peers on the first failure.
		captured.RetryLimit = 0
	}
	return captured
}
