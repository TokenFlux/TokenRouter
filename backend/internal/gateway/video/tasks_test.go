package video

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// tasks_test.go checks owner-first video task binding order and sticky-key
// delegation without requiring a live Redis server.

type videoOwnerCacheStub struct {
	session.GatewayCache
	owners    map[string]int64
	providers map[string]int64
	order     []string
}

func (s *videoOwnerCacheStub) SetSessionOwnerGroupID(_ context.Context, userID int64, source, hash string, groupID int64, _ time.Duration) (bool, error) {
	s.order = append(s.order, "owner_set")
	key := fmt.Sprintf("%d:%s:%s", userID, source, hash)
	if _, exists := s.owners[key]; exists {
		return false, nil
	}
	s.owners[key] = groupID
	return true, nil
}

func (s *videoOwnerCacheStub) GetSessionOwnerGroupID(_ context.Context, userID int64, source, hash string) (int64, error) {
	s.order = append(s.order, "owner_get")
	key := fmt.Sprintf("%d:%s:%s", userID, source, hash)
	return s.owners[key], nil
}

func (s *videoOwnerCacheStub) RefreshSessionOwnerTTL(_ context.Context, _ int64, _, _ string, _ time.Duration) error {
	s.order = append(s.order, "owner_refresh")
	return nil
}

func (s *videoOwnerCacheStub) SetSessionProviderID(_ context.Context, groupID int64, key string, providerID int64, _ time.Duration) error {
	s.order = append(s.order, "provider_set")
	s.providers[fmt.Sprintf("%d:%s", groupID, key)] = providerID
	return nil
}

func (s *videoOwnerCacheStub) GetSessionProviderID(_ context.Context, groupID int64, key string) (int64, error) {
	return s.providers[fmt.Sprintf("%d:%s", groupID, key)], nil
}

// TestBindGrokMediaVideoRequestProvider_ClaimsOwnerBeforeProvider verifies that
// BindGrokMediaVideoRequestProvider claims group ownership before writing the
// provider mapping, uses scheduler.StickyKey, and writes no provider entry when
// a different group already owns the task.
func TestBindGrokMediaVideoRequestProvider_ClaimsOwnerBeforeProvider(t *testing.T) {
	cache := &videoOwnerCacheStub{owners: map[string]int64{}, providers: map[string]int64{}}
	tasks := NewVideoTasks(cache, nil, VideoOptions{})
	groupA := int64(9)
	groupB := int64(10)

	require.NoError(t, tasks.BindGrokMediaVideoRequestProvider(context.Background(), &groupA, "task-1", 2, 3, 15))
	require.Equal(t, []string{"owner_set", "provider_set"}, cache.order)
	expectedKey := fmt.Sprintf("%d:%s", groupA, scheduler.StickyKey(GrokMediaVideoRequestSessionHash("task-1", 2, 3)))
	require.Equal(t, int64(15), cache.providers[expectedKey])

	cache.order = nil
	err := tasks.BindGrokMediaVideoRequestProvider(context.Background(), &groupB, "task-1", 2, 3, 16)
	require.ErrorContains(t, err, "another group")
	require.Equal(t, []string{"owner_set", "owner_get"}, cache.order)
	require.Len(t, cache.providers, 1, "conflicting group must not write an orphaned provider binding")
}
