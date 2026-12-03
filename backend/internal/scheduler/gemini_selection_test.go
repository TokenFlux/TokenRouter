package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/scheduler/policy"
)

// gemini_selection_test.go verifies Gemini auxiliary candidate selection and
// session affinity preservation through public GeminiSelector callbacks. Escaped
// hard-sticky bindings must remain untouched while ordinary unescaped selections
// continue writing one-hour session bindings.

// memoryStickyCache records SetSessionProviderID writes in memory for Gemini
// sticky preservation regression tests.
type memoryStickyCache struct {
	writes int   // recorded SetSessionProviderID calls
	lastID int64 // latest written provider ID
}

// TestGeminiSelectOnlyPreservesStickyWhenEscaped exercises GeminiSelector when
// PreserveSticky reports an escaped hard-sticky session followed by an ordinary
// selection. It confirms that escaped ranking skips overwriting the stored
// binding while normal selection writes the chosen provider ID.
func TestGeminiSelectOnlyPreservesStickyWhenEscaped(t *testing.T) {
	cache := &memoryStickyCache{}
	groupID := int64(7)
	escaped := true
	selector := NewGeminiSelector(GeminiSelectionPorts{
		Resolve: func(context.Context, *int64) (string, bool, bool, *FlowGroup, error) {
			return "", false, false, &FlowGroup{ID: groupID, SchedulerType: "advanced"}, nil
		},
		WithGroup: func(ctx context.Context, _ *FlowGroup) context.Context { return ctx },
		Effective: func(context.Context, *int64) policy.EffectiveSettings { return policy.EffectiveSettings{} },
		Sticky: func(context.Context, *int64, string, string, string, map[int64]struct{}, string, bool) *FlowProvider {
			return nil
		},
		PreserveSticky: func() bool { return escaped },
		List: func(context.Context, *int64, string, bool) ([]FlowProvider, error) {
			return []FlowProvider{{ID: 102, Priority: 1}}, nil
		},
		Eligible: func(_ context.Context, values []FlowProvider, _ string, _ map[int64]struct{}, _ string, _ bool) []*FlowProvider {
			return []*FlowProvider{&values[0]}
		},
		Advanced: func(_ context.Context, _ *int64, _ string, _ string, values []*FlowProvider, _ policy.EffectiveSettings) *FlowProvider {
			return values[0]
		},
		Unsupported: func(context.Context, []FlowProvider, string, string, map[int64]struct{}, bool) error { return nil },
		Hydrate:     func(_ context.Context, value *FlowProvider) (*FlowProvider, error) { return value, nil },
	}, cache)

	selected, err := selector.SelectOnly(context.Background(), SelectionInput{
		GroupID:     &groupID,
		SessionHash: "sess-gemini",
	})
	require.NoError(t, err)
	require.NotNil(t, selected)
	require.Equal(t, int64(102), selected.ID)
	require.Zero(t, cache.writes)

	escaped = false
	_, err = selector.SelectOnly(context.Background(), SelectionInput{
		GroupID:     &groupID,
		SessionHash: "sess-gemini",
	})
	require.NoError(t, err)
	require.Equal(t, 1, cache.writes)
	require.Equal(t, int64(102), cache.lastID)
}

// GetSessionProviderID returns zero for unused session reads in memoryStickyCache.
func (m *memoryStickyCache) GetSessionProviderID(context.Context, int64, string) (int64, error) {
	return 0, nil
}

// SetSessionProviderID records the written provider ID and increments writes.
func (m *memoryStickyCache) SetSessionProviderID(_ context.Context, _ int64, _ string, providerID int64, _ time.Duration) error {
	m.writes++
	m.lastID = providerID
	return nil
}

// RefreshSessionTTL satisfies StickyCache without mutating recorded test writes.
func (m *memoryStickyCache) RefreshSessionTTL(context.Context, int64, string, time.Duration) error {
	return nil
}

// DeleteSessionProviderID satisfies StickyCache without mutating recorded test writes.
func (m *memoryStickyCache) DeleteSessionProviderID(context.Context, int64, string) error {
	return nil
}
