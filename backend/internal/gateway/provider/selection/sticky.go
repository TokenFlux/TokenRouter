package selection

import (
	"context"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	schedulercore "github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// Guardian affinity must consult the parent's own binding, even when the
// child has already prefetched a different provider in the same group.
func (s *Compatible) resolveOpenAIGuardianParentProviderID(ctx context.Context, groupID *int64) int64 {
	affinity, ok := requeststate.GuardianParentAffinityFromContext(ctx)
	if !ok || s == nil || s.cache == nil {
		return 0
	}
	id, err := s.cache.GetSessionProviderID(ctx, derefGroupID(groupID), schedulercore.StickyKey(affinity.CurrentSessionHash))
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

func (s *Compatible) getStickySessionProviderID(ctx context.Context, groupID *int64, hash string) (int64, error) {
	key := schedulercore.StickyKey(hash)
	if key == "" {
		return 0, nil
	}
	if group, ok := requeststate.PrefetchedStickyGroupIDFromContext(ctx); ok && group == derefGroupID(groupID) {
		if id, present := requeststate.PrefetchedStickyProviderIDFromContext(ctx); present {
			return id, nil
		}
	}
	if s.cache == nil {
		return 0, nil
	}
	return s.cache.GetSessionProviderID(ctx, derefGroupID(groupID), key)
}

func (s *Compatible) setStickySessionProviderID(ctx context.Context, groupID *int64, hash string, providerID int64, ttl time.Duration) error {
	key := schedulercore.StickyKey(hash)
	if s.cache == nil || key == "" || providerID <= 0 || requeststate.PreserveGuardianParentBinding(ctx, hash) {
		return nil
	}
	return s.cache.SetSessionProviderID(ctx, derefGroupID(groupID), key, providerID, ttl)
}

func (s *Compatible) refreshStickySessionTTL(ctx context.Context, groupID *int64, hash string, ttl time.Duration) error {
	key := schedulercore.StickyKey(hash)
	if s.cache == nil || key == "" {
		return nil
	}
	return s.cache.RefreshSessionTTL(ctx, derefGroupID(groupID), key, ttl)
}

func (s *Compatible) deleteStickySessionProviderID(ctx context.Context, groupID *int64, hash string) error {
	key := schedulercore.StickyKey(hash)
	if s.cache == nil || key == "" || requeststate.PreserveGuardianParentBinding(ctx, hash) {
		return nil
	}
	return s.cache.DeleteSessionProviderID(ctx, derefGroupID(groupID), key)
}
