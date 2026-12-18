package selection

import (
	"context"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// bound.go loads a video owner without reading or mutating scheduling affinity.
// The legacy task key shares the sticky namespace. Even a rejected candidate
// could overwrite that key if ordinary selection were used here.

// BoundVideo returns a wait plan for the authenticated task's original provider.
// Capacity is acquired by the HTTP owner after all identity checks. Disabled,
// unavailable and foreign providers must never cause an alternative selection.
func (s *Compatible) BoundVideo(ctx context.Context, groupID *int64, id int64) (*gatewayprovider.SelectionResult, error) {
	if s == nil || id <= 0 {
		return nil, scheduler.ErrNoAvailableProviders
	}
	ctx, groupID, err := s.resolveOpenAISchedulerGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	var target *gatewayprovider.ExecutionProvider
	switch {
	case s.providerRepo != nil:
		target, err = s.providerRepo.GetByID(ctx, id)
	case s.schedulerSnapshot != nil:
		target, err = readSnapshotProvider(ctx, s.schedulerSnapshot, id)
	}
	if err != nil {
		return nil, err
	}
	if target == nil || target.Record.ID != id || target.Record.Platform != capability.PlatformGrok || !target.View().IsSchedulable() {
		return nil, scheduler.ErrNoAvailableProviders
	}
	if groupID != nil && *groupID > 0 && !s.openAIProviderMatchesSchedulingGroup(target, groupID) {
		return nil, scheduler.ErrNoAvailableProviders
	}
	if !s.openAIProviderPassesPrivacyRequirement(ctx, groupID, target) || s.isOpenAIProviderBlockedBySchedulingThreshold(ctx, target) {
		return nil, scheduler.ErrNoAvailableProviders
	}
	cfg := s.schedulingConfig()
	return &gatewayprovider.SelectionResult{
		Provider: target, PreserveStickyBinding: true,
		WaitPlan: &scheduler.ProviderWaitPlan{
			ProviderID: id, MaxConcurrency: target.Record.Concurrency,
			Timeout: cfg.StickySessionWaitTimeout, MaxWaiting: cfg.StickySessionMaxWaiting,
		},
	}, nil
}
