package app

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/app/lifecycle"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// moderationSettingsRepoStub counts batch setting reads for moderation runtime
// lifecycle tests.
type moderationSettingsRepoStub struct {
	settings.Repository                   // unused repository operations
	values              map[string]string // stored test values
	reads               int               // observed GetMultiple invocations
}

// GetMultiple records one batch read and returns matching fixture values.
func (s *moderationSettingsRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	s.reads++
	out := make(map[string]string, len(keys))
	for _, key := range keys {
		if value, ok := s.values[key]; ok {
			out[key] = value
		}
	}
	return out, nil
}

// TestRoutingDebugConfiguration supplies the process routing diagnostic switch.
// A missing configuration disables debugging and an explicit value controls it
// independently of any process environment left by an older deployment.
func TestRoutingDebugConfiguration(t *testing.T) {
	require.False(t, selectionOptions(nil).DebugRouting)
	cfg := &config.Config{Debug: config.DebugConfig{ModelRoutingLog: true}}
	require.True(t, selectionOptions(cfg).DebugRouting)
	cfg.Debug.ModelRoutingLog = false
	require.False(t, selectionOptions(cfg).DebugRouting)
}

// TestProvideModerationSettingsUnsubscribesOnShutdown verifies that
// provideModerationSettings registers a shutdown hook that unsubscribes the
// moderation runtime reader from settings.Store notifications.
func TestProvideModerationSettingsUnsubscribesOnShutdown(t *testing.T) {
	repo := &moderationSettingsRepoStub{
		values: map[string]string{
			moderation.SettingKeyCyberSessionBlockEnabled: "true",
		},
	}
	store := settings.New(repo)
	manager := lifecycle.New()
	rs := provideModerationSettings(store, manager)

	ctx := context.Background()
	enabled, _ := rs.GetCyberSessionBlockRuntime(ctx)
	require.True(t, enabled)
	require.Equal(t, 1, repo.reads)

	store.NotifyUpdated()
	enabled, _ = rs.GetCyberSessionBlockRuntime(ctx)
	require.True(t, enabled)
	require.Equal(t, 2, repo.reads)

	require.NoError(t, manager.Stop(ctx))

	store.NotifyUpdated()
	enabled, _ = rs.GetCyberSessionBlockRuntime(ctx)
	require.True(t, enabled)
	require.Equal(t, 2, repo.reads)
}
