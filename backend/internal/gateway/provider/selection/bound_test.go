package selection

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/video"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// TestVideoOwnerCannotMigrate repeats a read while the original owner is
// disabled. A healthy peer must not replace the persisted binding.
func TestVideoOwnerCannotMigrate(t *testing.T) {
	ctx := t.Context()
	group := int64(1)
	hash := video.GrokMediaVideoRequestSessionHash("job", 11, 22)
	repo := selectionProviderFixture{providers: []gatewayprovider.ExecutionProvider{
		{Record: provider.Record{ID: 1, GroupIDs: []int64{group}, Platform: capability.PlatformGrok, Type: capability.ProviderTypeAPIKey, Status: billing.StatusDisabled, Schedulable: true, Concurrency: 3, LoadLocation: time.LoadLocation}},
		{Record: provider.Record{ID: 2, GroupIDs: []int64{group}, Platform: capability.PlatformGrok, Type: capability.ProviderTypeAPIKey, Status: billing.StatusActive, Schedulable: true, Concurrency: 1, LoadLocation: time.LoadLocation}},
	}}
	cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + hash: 1}}
	svc := newCompatibleSelectionForTest(CompatibleDependencies{Reads: Reads{Providers: repo}, Shared: Shared{Cache: cache}}, nil)
	tasks := video.NewVideoTasks(cache, nil, video.VideoOptions{})
	for range 2 {
		owner, err := tasks.ResolveGrokMediaVideoRequestProvider(ctx, &group, "job", 11, 22)
		require.NoError(t, err)
		require.EqualValues(t, 1, owner)
		selected, err := svc.BoundVideo(ctx, &group, owner)
		require.ErrorIs(t, err, scheduler.ErrNoAvailableProviders)
		require.Nil(t, selected)
	}
	repo.providers[0].Record.Status = billing.StatusActive
	selected, err := svc.BoundVideo(ctx, &group, 1)
	require.NoError(t, err)
	require.True(t, selected.PreserveStickyBinding)
	require.EqualValues(t, 1, selected.Provider.Record.ID)
	require.Equal(t, 3, selected.WaitPlan.MaxConcurrency)
	other := int64(2)
	_, err = svc.BoundVideo(ctx, &other, 1)
	require.Error(t, err)
	repo.providers[0].Record.Platform = capability.PlatformOpenAI
	_, err = svc.BoundVideo(ctx, &group, 1)
	require.Error(t, err)
	require.EqualValues(t, 1, cache.sessionBindings["openai:"+hash])
	require.Empty(t, cache.deletedSessions)
}
