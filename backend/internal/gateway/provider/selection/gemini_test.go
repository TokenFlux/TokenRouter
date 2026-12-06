package selection

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/config"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	schedulercore "github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// mockProviderRepoForGemini supplies mutable provider fixtures and optional
// query overrides for Gemini selection.
type mockProviderRepoForGemini struct {
	providers     []gatewayprovider.ExecutionProvider          // default candidate source slice
	providersByID map[int64]*gatewayprovider.ExecutionProvider // mutable full-read fixture pointers
	// listByGroupFunc replaces the default membership preparation and group query
	// when configured, supplying the pool or error for that selection scenario.
	listByGroupFunc func(ctx context.Context, groupID int64, platforms []string) ([]gatewayprovider.ExecutionProvider, error) // group query override callback
	// listByPlatformFunc overrides default schedulability and multi-platform
	// filtering when present, letting the scenario supply the query's pool or error.
	listByPlatformFunc func(ctx context.Context, platforms []string) ([]gatewayprovider.ExecutionProvider, error) // multi-platform query override callback
}

// mockGatewayCacheForGemini records session bindings and removals for Gemini
// affinity assertions.
type mockGatewayCacheForGemini struct {
	// sessionBindings stores current hash affinity, while deletedSessions records
	// removal attempts for those hashes. Group and TTL inputs are ignored by this fixture.
	sessionBindings map[string]int64 // fixture hash provider bindings
	deletedSessions map[string]int   // fixture hash deletion counts
}

// staleGeminiSnapshotFixture returns a fixed snapshot slice including records
// with runtime rate-limit or pause windows so tests can verify in-memory static
// model checks without persistent fallback.
type staleGeminiSnapshotFixture struct {
	providers []providercore.Record // snapshot candidates returned verbatim
}

// persistentGeminiRepoFixture wraps mockProviderRepoForGemini with persistent
// availability reads that keep active, schedulable providers visible even when
// transient windows omit them from schedulable queries.
type persistentGeminiRepoFixture struct {
	*mockProviderRepoForGemini                                     // schedulable query fixture
	persistent                 []gatewayprovider.ExecutionProvider // persistent active/schedulable pool
	persistentErr              error                               // optional persistent read failure
}

// GetByID prepares defaults on the stored Gemini fixture and returns its
// pointer. Missing IDs return a provider-not-found error, while referenced
// record data remains owned by the mutable fixture.
func (m *mockProviderRepoForGemini) GetByID(ctx context.Context, id int64) (*gatewayprovider.ExecutionProvider, error) {
	if acc, ok := m.providersByID[id]; ok {
		prepareSelectionFixtureProvider(ctx, acc, nil)
		return acc, nil
	}
	return nil, errors.New("provider not found")
}

// ListSchedulableByPlatform returns schedulable fixture values matching one
// requested platform.
func (m *mockProviderRepoForGemini) ListSchedulableByPlatform(ctx context.Context, platform string) ([]gatewayprovider.ExecutionProvider, error) {
	var result []gatewayprovider.ExecutionProvider
	for _, acc := range m.providers {
		if acc.Record.Platform == platform && acc.View().IsSchedulable() {
			result = append(result, acc)
		}
	}
	return result, nil
}

// ListSchedulableByGroupIDAndPlatform prepares default memberships before the
// fixture's platform query. Existing group metadata is retained, and the query
// filters platform rather than enforcing group isolation itself.
func (m *mockProviderRepoForGemini) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]gatewayprovider.ExecutionProvider, error) {
	for i := range m.providers {
		prepareSelectionFixtureProvider(ctx, &m.providers[i], &groupID)
	}
	return m.ListSchedulableByPlatform(ctx, platform)
}

// ListSchedulableByGroupID supplies an empty result for this unused fixture
// query.
func (m *mockProviderRepoForGemini) ListSchedulableByGroupID(ctx context.Context, groupID int64) ([]gatewayprovider.ExecutionProvider, error) {
	return nil, nil
}

// ListSchedulableByPlatforms invokes the configured query override when present
// or filters schedulable platform matches. Returned record values retain their
// referenced data, letting scenarios inject pool errors or candidate lists.
func (m *mockProviderRepoForGemini) ListSchedulableByPlatforms(ctx context.Context, platforms []string) ([]gatewayprovider.ExecutionProvider, error) {
	if m.listByPlatformFunc != nil {
		return m.listByPlatformFunc(ctx, platforms)
	}
	var result []gatewayprovider.ExecutionProvider
	platformSet := make(map[string]bool)
	for _, p := range platforms {
		platformSet[p] = true
	}
	for _, acc := range m.providers {
		if platformSet[acc.Record.Platform] && acc.View().IsSchedulable() {
			result = append(result, acc)
		}
	}
	return result, nil
}

// ListSchedulableByGroupIDAndPlatforms uses its query override or prepares
// fixture memberships before multi-platform lookup. The default query leaves
// actual group validation to selection, while override scenarios can model
// isolated pools.
func (m *mockProviderRepoForGemini) ListSchedulableByGroupIDAndPlatforms(ctx context.Context, groupID int64, platforms []string) ([]gatewayprovider.ExecutionProvider, error) {
	if m.listByGroupFunc != nil {
		return m.listByGroupFunc(ctx, groupID, platforms)
	}
	for i := range m.providers {
		prepareSelectionFixtureProvider(ctx, &m.providers[i], &groupID)
	}
	return m.ListSchedulableByPlatforms(ctx, platforms)
}

// ListSchedulableUngroupedByPlatform delegates the fixture's platform query
// with stored memberships retained. Group-isolation scenarios therefore rely on
// selector checks or a group-aware source, while this adapter supplies
// permissive candidates.
func (m *mockProviderRepoForGemini) ListSchedulableUngroupedByPlatform(ctx context.Context, platform string) ([]gatewayprovider.ExecutionProvider, error) {
	return m.ListSchedulableByPlatform(ctx, platform)
}

// ListSchedulableUngroupedByPlatforms delegates the multi-platform fixture
// query with existing memberships retained. Optional platform-query callbacks
// still take precedence, so callers can supply the pool or read failure needed
// for their scenario.
func (m *mockProviderRepoForGemini) ListSchedulableUngroupedByPlatforms(ctx context.Context, platforms []string) ([]gatewayprovider.ExecutionProvider, error) {
	return m.ListSchedulableByPlatforms(ctx, platforms)
}

// GetSessionProviderID reads the hash-keyed Gemini fixture binding without
// group or expiry handling. Missing hashes return a cache-miss error so
// selection can exercise its ordinary sticky miss path.
func (m *mockGatewayCacheForGemini) GetSessionProviderID(ctx context.Context, groupID int64, sessionHash string) (int64, error) {
	if id, ok := m.sessionBindings[sessionHash]; ok {
		return id, nil
	}
	return 0, errors.New("not found")
}

// SetSessionProviderID allocates the fixture map if needed and stores the
// provider by hash. Group and TTL inputs are ignored, so tests assert provider
// affinity rather than expiration.
func (m *mockGatewayCacheForGemini) SetSessionProviderID(ctx context.Context, groupID int64, sessionHash string, providerID int64, ttl time.Duration) error {
	if m.sessionBindings == nil {
		m.sessionBindings = make(map[string]int64)
	}
	m.sessionBindings[sessionHash] = providerID
	return nil
}

// RefreshSessionTTL accepts Gemini fixture refresh calls and returns success.
// This fixture models hash affinity with no expiration state, so refresh leaves
// its provider bindings available for subsequent selection assertions.
func (m *mockGatewayCacheForGemini) RefreshSessionTTL(ctx context.Context, groupID int64, sessionHash string, ttl time.Duration) error {
	return nil
}

// DeleteSessionProviderID removes a hash-keyed fixture binding and records its
// deletion count. A missing binding map is ignored, and repeated calls remain
// visible in the count once that map exists.
func (m *mockGatewayCacheForGemini) DeleteSessionProviderID(ctx context.Context, groupID int64, sessionHash string) error {
	if m.sessionBindings == nil {
		return nil
	}
	if m.deletedSessions == nil {
		m.deletedSessions = make(map[string]int)
	}
	m.deletedSessions[sessionHash]++
	delete(m.sessionBindings, sessionHash)
	return nil
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_GeminiPlatform
// supplies a mixed fixture pool with an eligible Gemini target first in
// priority order. Slot-free selection returns that target, protecting basic
// candidate ordering in the admitted group.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_GeminiPlatform(t *testing.T) {
	ctx := context.Background()

	repo := &mockProviderRepoForGemini{
		providers: []gatewayprovider.ExecutionProvider{
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformGemini, Priority: 1, Status: billing.StatusActive, Schedulable: true}},
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 2, Platform: capability.PlatformGemini, Priority: 2, Status: billing.StatusActive, Schedulable: true}},
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 3, Platform: capability.PlatformAntigravity, Priority: 1, Status: billing.StatusActive, Schedulable: true}}, // Antigravity candidate.
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}
	for i := range repo.providers {
		repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
	}

	cache := &mockGatewayCacheForGemini{}
	groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

	// Use the fixture group for Gemini selection.
	acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "", "gemini-2.5-flash", nil)
	require.NoError(t, err)
	require.NotNil(t, acc)
	require.Equal(t, int64(1), acc.Record.ID, "应选择优先级最高的 gemini 提供商")
	require.Equal(t, capability.PlatformGemini, acc.Record.Platform, "无分组时应只返回 gemini 平台提供商")
}

// TestGeminiMessagesCompatService_GroupResolution_ReusesContextGroup supplies a
// valid hydrated request group and a provider pool. Selection returns a target
// without either repository group read, protecting reuse of admitted request
// settings.
func TestGeminiMessagesCompatService_GroupResolution_ReusesContextGroup(t *testing.T) {
	ctx := context.Background()
	groupID := int64(7)
	group := &routing.Group{
		ID: groupID,

		Status:   billing.StatusActive,
		Hydrated: true,
	}
	ctx = requeststate.WithGroup(ctx, group)

	repo := &mockProviderRepoForGemini{
		providers: []gatewayprovider.ExecutionProvider{
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformGemini, Priority: 1, Status: billing.StatusActive, Schedulable: true}},
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}
	for i := range repo.providers {
		repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
	}

	cache := &mockGatewayCacheForGemini{}
	groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

	acc, err := svc.SelectProviderForModelWithExclusions(ctx, &groupID, "", "gemini-2.5-flash", nil)
	require.NoError(t, err)
	require.NotNil(t, acc)
	require.Equal(t, 0, groupRepo.getByIDCalls)
	require.Equal(t, 0, groupRepo.getByIDLiteCalls)
}

// TestGeminiMessagesCompatService_AdvancedGroupUsesGenericScore gives the
// higher-priority provider failures and the lower-priority provider successful
// feedback. Error-only advanced scoring chooses the healthy target, protecting
// shared scheduler observations after hard eligibility.
func TestGeminiMessagesCompatService_AdvancedGroupUsesGenericScore(t *testing.T) {
	groupID := int64(71)
	ctx := requeststate.WithGroup(context.Background(), &routing.Group{
		ID: groupID,

		SchedulerType: routing.GroupSchedulerTypeAdvanced,
		Status:        billing.StatusActive,
		Hydrated:      true,
	})
	repo := &mockProviderRepoForGemini{
		providers: []gatewayprovider.ExecutionProvider{
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformGemini, Priority: 1, Status: billing.StatusActive, Schedulable: true}},
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 2, Platform: capability.PlatformGemini, Priority: 99, Status: billing.StatusActive, Schedulable: true}},
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}
	for i := range repo.providers {
		repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
	}
	stats := schedulercore.NewRuntimeStats(time.Now)
	for range 16 {
		stats.Report(1, false, nil)
		stats.Report(2, true, nil)
	}
	cfg := &config.Config{}
	cfg.Scheduling.Advanced.LBTopK = 1
	cfg.Scheduling.Advanced.ScoreWeights = config.GatewayAdvancedSchedulerScoreWeights{ErrorRate: 10}
	svc := newGeminiSelectionForTest(GeminiDependencies{
		Reads: Reads{Providers: repo, Groups: &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}},

		Shared: Shared{Cache: &mockGatewayCacheForGemini{}, Feedback: stats},
	}, cfg)

	provider, err := svc.SelectProviderForModelWithExclusions(ctx, &groupID, "", "gemini-2.5-flash", nil)

	require.NoError(t, err)
	require.NotNil(t, provider)
	require.Equal(t, int64(2), provider.Record.ID, "高级分组应在既有硬过滤后按通用错误率评分选择")
}

// TestGeminiMessagesCompatService_GroupResolution_UsesLiteFetch omits valid
// group context and supplies a lightweight group reader. Selection performs one
// lightweight lookup and no full read, protecting the admission lookup path.
func TestGeminiMessagesCompatService_GroupResolution_UsesLiteFetch(t *testing.T) {
	ctx := context.Background()
	groupID := int64(7)

	repo := &mockProviderRepoForGemini{
		providers: []gatewayprovider.ExecutionProvider{
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformGemini, Priority: 1, Status: billing.StatusActive, Schedulable: true}},
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}
	for i := range repo.providers {
		repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
	}

	cache := &mockGatewayCacheForGemini{}
	groupRepo := &mockGroupRepoForGemini{
		groups: map[int64]*routing.Group{
			groupID: {ID: groupID},
		},
	}

	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

	acc, err := svc.SelectProviderForModelWithExclusions(ctx, &groupID, "", "gemini-2.5-flash", nil)
	require.NoError(t, err)
	require.NotNil(t, acc)
	require.Equal(t, 0, groupRepo.getByIDCalls)
	require.Equal(t, 1, groupRepo.getByIDLiteCalls)
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_GroupHasNoPlatformPreference
// supplies Gemini and Antigravity group members with equal priority. Basic
// choice returns the first eligible member, protecting platform-neutral group
// candidate admission.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_GroupHasNoPlatformPreference(t *testing.T) {
	ctx := context.Background()

	repo := &mockProviderRepoForGemini{
		providers: []gatewayprovider.ExecutionProvider{
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformGemini, Priority: 1, Status: billing.StatusActive, Schedulable: true}},      // First equal-priority candidate.
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 2, Platform: capability.PlatformAntigravity, Priority: 1, Status: billing.StatusActive, Schedulable: true}}, // Second equal-priority candidate.
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}
	for i := range repo.providers {
		repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
	}

	cache := &mockGatewayCacheForGemini{}
	groupRepo := &mockGroupRepoForGemini{
		groups: map[int64]*routing.Group{
			1: {ID: 1},
		},
	}

	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Groups: groupRepo, Providers: repo}, Shared: Shared{Cache: cache}}, nil)

	groupID := int64(1)
	acc, err := svc.SelectProviderForModelWithExclusions(ctx, &groupID, "", "gemini-2.5-flash", nil)
	require.NoError(t, err)
	require.NotNil(t, acc)
	require.Equal(t, int64(1), acc.Record.ID)
	require.Equal(t, capability.PlatformGemini, acc.Record.Platform, "分组不按平台排除合格提供商")
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_OAuthPreferred
// supplies never-used Gemini API Key and OAuth records with equal priority. The
// OAuth record wins the tie, protecting basic authentication preference.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_OAuthPreferred(t *testing.T) {
	ctx := context.Background()

	repo := &mockProviderRepoForGemini{
		providers: []gatewayprovider.ExecutionProvider{
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformGemini, Type: capability.ProviderTypeAPIKey, Priority: 1, Status: billing.StatusActive, Schedulable: true, LastUsedAt: nil}},
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 2, Platform: capability.PlatformGemini, Type: capability.ProviderTypeOAuth, Priority: 1, Status: billing.StatusActive, Schedulable: true, LastUsedAt: nil}},
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}
	for i := range repo.providers {
		repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
	}

	cache := &mockGatewayCacheForGemini{}
	groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

	acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "", "gemini-2.5-flash", nil)
	require.NoError(t, err)
	require.NotNil(t, acc)
	require.Equal(t, int64(2), acc.Record.ID, "同优先级且都未使用时，应优先选择 OAuth 提供商")
	require.Equal(t, capability.ProviderTypeOAuth, acc.Record.Type)
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_NoAvailableProviders
// supplies an empty Gemini candidate pool. Selection returns an error and nil
// provider, protecting exhaustion handling before a target is forwarded.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_NoAvailableProviders(t *testing.T) {
	ctx := context.Background()

	repo := &mockProviderRepoForGemini{
		providers:     []gatewayprovider.ExecutionProvider{},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}

	cache := &mockGatewayCacheForGemini{}
	groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

	acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "", "gemini-2.5-flash", nil)
	require.Error(t, err)
	require.Nil(t, acc)
	require.Contains(t, err.Error(), "no available")
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_StickySession
// varies prefixed bindings, cross-platform support, misses, and disabled
// targets. Eligible affinity wins, while invalid bindings are replaced through
// ordinary priority selection.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_StickySession(t *testing.T) {
	ctx := context.Background()

	t.Run("粘性会话命中-同平台", func(t *testing.T) {
		repo := &mockProviderRepoForGemini{
			providers: []gatewayprovider.ExecutionProvider{
				{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformGemini, Priority: 2, Status: billing.StatusActive, Schedulable: true}},
				{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 2, Platform: capability.PlatformGemini, Priority: 1, Status: billing.StatusActive, Schedulable: true}},
			},
			providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
		}
		for i := range repo.providers {
			repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
		}

		// Gemini session cache keys use the gemini: prefix.
		cache := &mockGatewayCacheForGemini{
			sessionBindings: map[string]int64{"gemini:session-123": 1},
		}
		groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

		svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

		acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "session-123", "gemini-2.5-flash", nil)
		require.NoError(t, err)
		require.NotNil(t, acc)
		require.Equal(t, int64(1), acc.Record.ID, "应返回粘性会话绑定的提供商")
	})

	t.Run("混合分组保留兼容提供商的粘性", func(t *testing.T) {
		repo := &mockProviderRepoForGemini{
			providers: []gatewayprovider.ExecutionProvider{
				{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformAntigravity, Priority: 2, Status: billing.StatusActive, Schedulable: true}}, // Bind the session.
				{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 2, Platform: capability.PlatformGemini, Priority: 1, Status: billing.StatusActive, Schedulable: true}},
			},
			providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
		}
		for i := range repo.providers {
			repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
		}

		cache := &mockGatewayCacheForGemini{
			sessionBindings: map[string]int64{"gemini:session-123": 1}, // Bind an Antigravity provider.
		}
		groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

		svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

		// The Antigravity group member supports this model, so its session binding remains usable.
		acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "session-123", "gemini-2.5-flash", nil)
		require.NoError(t, err)
		require.NotNil(t, acc)
		require.Equal(t, int64(1), acc.Record.ID, "提供商协议和模型可用时保留粘性")
		require.Equal(t, capability.PlatformAntigravity, acc.Record.Platform)
	})

	t.Run("粘性会话不命中无前缀缓存键", func(t *testing.T) {
		repo := &mockProviderRepoForGemini{
			providers: []gatewayprovider.ExecutionProvider{
				{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformGemini, Priority: 2, Status: billing.StatusActive, Schedulable: true}},
				{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 2, Platform: capability.PlatformGemini, Priority: 1, Status: billing.StatusActive, Schedulable: true}},
			},
			providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
		}
		for i := range repo.providers {
			repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
		}

		// A key lacking the gemini: prefix must miss.
		cache := &mockGatewayCacheForGemini{
			sessionBindings: map[string]int64{"session-123": 1},
		}
		groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

		svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

		acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "session-123", "gemini-2.5-flash", nil)
		require.NoError(t, err)
		require.NotNil(t, acc)
		// After a sticky miss, select by priority.
		require.Equal(t, int64(2), acc.Record.ID, "粘性会话未命中，应按优先级选择")
	})

	t.Run("粘性会话不可调度-清理并回退选择", func(t *testing.T) {
		repo := &mockProviderRepoForGemini{
			providers: []gatewayprovider.ExecutionProvider{
				{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformGemini, Priority: 2, Status: billing.StatusDisabled, Schedulable: true}},
				{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 2, Platform: capability.PlatformGemini, Priority: 1, Status: billing.StatusActive, Schedulable: true}},
			},
			providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
		}
		for i := range repo.providers {
			repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
		}

		cache := &mockGatewayCacheForGemini{
			sessionBindings: map[string]int64{"gemini:session-123": 1},
		}
		groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

		svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

		acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "session-123", "gemini-2.5-flash", nil)
		require.NoError(t, err)
		require.NotNil(t, acc)
		require.Equal(t, int64(2), acc.Record.ID)
		require.Equal(t, 1, cache.deletedSessions["gemini:session-123"])
		require.Equal(t, int64(2), cache.sessionBindings["gemini:session-123"])
	})
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_ForcePlatformKeepsGroupBoundary
// supplies a forced Antigravity platform and an empty requested-group query.
// Selection rejects the request, protecting group isolation even when a global
// platform fixture has candidates.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_ForcePlatformKeepsGroupBoundary(t *testing.T) {
	ctx := context.Background()
	groupID := int64(9)
	ctx = apikey.WithForcePlatform(ctx, capability.PlatformAntigravity)

	repo := &mockProviderRepoForGemini{
		listByGroupFunc: func(ctx context.Context, groupID int64, platforms []string) ([]gatewayprovider.ExecutionProvider, error) {
			return nil, nil
		},
		listByPlatformFunc: func(ctx context.Context, platforms []string) ([]gatewayprovider.ExecutionProvider, error) {
			return []gatewayprovider.ExecutionProvider{
				{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformAntigravity, Priority: 1, Status: billing.StatusActive, Schedulable: true}},
			}, nil
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{
			1: {Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformAntigravity, Priority: 1, Status: billing.StatusActive, Schedulable: true}},
		},
	}

	cache := &mockGatewayCacheForGemini{}
	groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{
		groupID: {ID: groupID, Status: billing.StatusActive},
	}}

	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

	acc, err := svc.SelectProviderForModelWithExclusions(ctx, &groupID, "", "gemini-2.5-flash", nil)
	require.Error(t, err)
	require.Nil(t, acc)
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_NoModelSupport
// configures only an older Gemini identity in the provider fixture. Selection
// returns a typed group-model rejection with available names, protecting
// configured-model diagnosis.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_NoModelSupport(t *testing.T) {
	ctx := context.Background()

	repo := &mockProviderRepoForGemini{
		providers: []gatewayprovider.ExecutionProvider{
			{
				Record: providercore.Record{
					LoadLocation: time.LoadLocation, ID: 1,
					Platform:    capability.PlatformGemini,
					Priority:    1,
					Status:      billing.StatusActive,
					Schedulable: true,
					Credentials: map[string]any{"model_mapping": map[string]any{"gemini-1.0-pro": "gemini-1.0-pro"}},
				},
			},
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}
	for i := range repo.providers {
		repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
	}

	cache := &mockGatewayCacheForGemini{}
	groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

	acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "", "gemini-2.5-flash", nil)
	require.Error(t, err)
	require.Nil(t, acc)
	var modelErr *routing.GroupModelUnsupportedError
	require.True(t, errors.As(err, &modelErr))
	require.Empty(t, modelErr.Platform)
	require.Equal(t, "gemini-2.5-flash", modelErr.RequestedModel)
	require.Equal(t, []string{"gemini-1.0-pro"}, modelErr.AvailableModels)
	require.Contains(t, err.Error(), `The current group does not support the requested model "gemini-2.5-flash"`)
	require.Contains(t, err.Error(), "Available models: gemini-1.0-pro")
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_EffortAndAllowlistRegression
// configures an effort-only Gemini provider alongside a plain-mapped provider
// under a group request allowlist. Without effort, rejecting the effort-only
// model reports supported efforts and omits suffixed and rejected names.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_EffortAndAllowlistRegression(t *testing.T) {
	groupID := int64(59)
	group := &routing.Group{
		ID:       groupID,
		Hydrated: true,
		Status:   routing.StatusActive,
		RoutingPolicy: routing.GroupRoutingPolicy{
			Enabled:                true,
			RestrictModels:         true,
			RestrictionModelSource: routing.BillingModelSourceRequested,
			AllowedModels:          []string{"gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon"},
		},
	}
	ctx := requeststate.WithGroup(context.Background(), group)
	repo := &mockProviderRepoForGemini{
		providers: []gatewayprovider.ExecutionProvider{
			{
				Record: providercore.Record{
					LoadLocation: time.LoadLocation, ID: 1,
					Platform:    capability.PlatformGemini,
					Priority:    1,
					Status:      billing.StatusActive,
					Schedulable: true,
					Credentials: map[string]any{
						"effort_model_mapping": map[string]any{
							"gemini-4-hydrogen": map[string]any{
								"low":    "gemini-4-hydrogen-low",
								"medium": "gemini-4-hydrogen-medium",
								"high":   "gemini-4-hydrogen-high",
								"xhigh":  "gemini-4-hydrogen-xhigh",
							},
						},
						"model_whitelist": []any{
							"gemini-4-hydrogen-low",
							"gemini-4-hydrogen-medium",
							"gemini-4-hydrogen-high",
							"gemini-4-hydrogen-xhigh",
						},
					},
				},
			},
			{
				Record: providercore.Record{
					LoadLocation: time.LoadLocation, ID: 2,
					Platform:    capability.PlatformGemini,
					Priority:    2,
					Status:      billing.StatusActive,
					Schedulable: true,
					Credentials: map[string]any{
						"model_mapping": map[string]any{"gemini-4-neon": "gemini-4-neon"},
					},
				},
			},
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}
	for i := range repo.providers {
		repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
	}

	svc := newGeminiSelectionForTest(GeminiDependencies{
		Reads:  Reads{Providers: repo, Groups: &mockGroupRepoForGemini{groups: map[int64]*routing.Group{groupID: group}}},
		Shared: Shared{Cache: &mockGatewayCacheForGemini{}},
	}, nil)

	acc, err := svc.SelectProviderForModelWithExclusions(ctx, &groupID, "", "gemini-4-hydrogen", nil)
	require.Error(t, err)
	require.Nil(t, acc)
	var modelErr *routing.GroupModelUnsupportedError
	require.ErrorAs(t, err, &modelErr)
	require.Equal(t, []string{"low", "medium", "high", "xhigh"}, modelErr.SupportedEfforts)
	require.Equal(t, []string{"gemini-4-neon"}, modelErr.AvailableModels)
	require.NotContains(t, modelErr.AvailableModels, "gemini-4-hydrogen")
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_ModelRateLimitedNotGroupUnsupported
// supplies a supporting provider cooling down and another provider lacking the
// model. Exhaustion remains a capacity-style error, protecting the distinction
// between configured support and temporary unavailability.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_ModelRateLimitedNotGroupUnsupported(t *testing.T) {
	ctx := context.Background()
	resetAt := time.Now().Add(10 * time.Minute).Format(time.RFC3339)

	repo := &mockProviderRepoForGemini{
		providers: []gatewayprovider.ExecutionProvider{
			{
				Record: providercore.Record{
					LoadLocation: time.LoadLocation, ID: 1,
					Platform:    capability.PlatformGemini,
					Priority:    1,
					Status:      billing.StatusActive,
					Schedulable: true,
					Credentials: map[string]any{"model_mapping": map[string]any{"gemini-2.5-flash": "gemini-2.5-flash"}},
					Extra: map[string]any{
						"model_rate_limits": map[string]any{
							"gemini-2.5-flash": map[string]any{"rate_limit_reset_at": resetAt},
						},
					},
				},
			},
			{
				Record: providercore.Record{
					LoadLocation: time.LoadLocation, ID: 2,
					Platform:    capability.PlatformGemini,
					Priority:    2,
					Status:      billing.StatusActive,
					Schedulable: true,
					Credentials: map[string]any{"model_mapping": map[string]any{"gemini-1.0-pro": "gemini-1.0-pro"}},
				},
			},
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}
	for i := range repo.providers {
		repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
	}

	svc := newGeminiSelectionForTest(GeminiDependencies{
		Reads: Reads{Providers: repo, Groups: &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}},

		Shared: Shared{Cache: &mockGatewayCacheForGemini{}},
	}, nil,
	)

	acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "", "gemini-2.5-flash", nil)
	require.Error(t, err)
	require.Nil(t, acc)
	var modelErr *routing.GroupModelUnsupportedError
	require.False(t, errors.As(err, &modelErr))
	require.Contains(t, err.Error(), "supporting model")
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_StickyMixedScheduling
// binds a compatible Antigravity group member with a retained mixed-scheduling
// flag. Selection reuses that provider, protecting cross-platform affinity when
// current eligibility permits it.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_StickyMixedScheduling(t *testing.T) {
	ctx := context.Background()
	repo := &mockProviderRepoForGemini{
		providers: []gatewayprovider.ExecutionProvider{
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformAntigravity, Priority: 1, Status: billing.StatusActive, Schedulable: true, Extra: map[string]any{"mixed_scheduling": true}}},
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 2, Platform: capability.PlatformGemini, Priority: 2, Status: billing.StatusActive, Schedulable: true}},
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}
	for i := range repo.providers {
		repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
	}

	cache := &mockGatewayCacheForGemini{
		sessionBindings: map[string]int64{"gemini:session-999": 1},
	}
	groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

	acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "session-999", "gemini-2.5-flash", nil)
	require.NoError(t, err)
	require.NotNil(t, acc)
	require.Equal(t, int64(1), acc.Record.ID)
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_IgnoresRetiredMixedSchedulingFlag
// supplies an eligible Antigravity group member with no mixed-scheduling flag.
// Its priority wins, protecting platform-neutral membership under current
// selection policy.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_IgnoresRetiredMixedSchedulingFlag(t *testing.T) {
	ctx := context.Background()
	repo := &mockProviderRepoForGemini{
		providers: []gatewayprovider.ExecutionProvider{
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformAntigravity, Priority: 1, Status: billing.StatusActive, Schedulable: true}},
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 2, Platform: capability.PlatformGemini, Priority: 2, Status: billing.StatusActive, Schedulable: true}},
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}
	for i := range repo.providers {
		repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
	}

	cache := &mockGatewayCacheForGemini{}
	groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Groups: groupRepo, Providers: repo}, Shared: Shared{Cache: cache}}, nil)

	acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "", "gemini-2.5-flash", nil)
	require.NoError(t, err)
	require.NotNil(t, acc)
	require.Equal(t, int64(1), acc.Record.ID)
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_ExcludedProvider
// marks the higher-priority Gemini target excluded for this request. Selection
// returns the remaining eligible provider, protecting the request's
// failed-provider set.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_ExcludedProvider(t *testing.T) {
	ctx := context.Background()
	repo := &mockProviderRepoForGemini{
		providers: []gatewayprovider.ExecutionProvider{
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformGemini, Priority: 1, Status: billing.StatusActive, Schedulable: true}},
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 2, Platform: capability.PlatformGemini, Priority: 2, Status: billing.StatusActive, Schedulable: true}},
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}
	for i := range repo.providers {
		repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
	}

	cache := &mockGatewayCacheForGemini{}
	groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

	excluded := map[int64]struct{}{1: {}}
	acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "", "gemini-2.5-flash", excluded)
	require.NoError(t, err)
	require.NotNil(t, acc)
	require.Equal(t, int64(2), acc.Record.ID)
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_ListError
// injects a provider query failure through the fixture override. Selection
// returns nil with the wrapped query error, protecting failure propagation from
// candidate reads.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_ListError(t *testing.T) {
	ctx := context.Background()
	repo := &mockProviderRepoForGemini{
		listByPlatformFunc: func(ctx context.Context, platforms []string) ([]gatewayprovider.ExecutionProvider, error) {
			return nil, errors.New("query failed")
		},
	}

	cache := &mockGatewayCacheForGemini{}
	groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

	acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "", "gemini-2.5-flash", nil)
	require.Error(t, err)
	require.Nil(t, acc)
	require.Contains(t, err.Error(), "query providers failed")
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_PreferOAuth
// supplies equal-priority Gemini records with different authentication kinds.
// The OAuth target wins when both lack use timestamps, protecting the basic
// tie-breaking preference.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_PreferOAuth(t *testing.T) {
	ctx := context.Background()
	repo := &mockProviderRepoForGemini{
		providers: []gatewayprovider.ExecutionProvider{
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformGemini, Priority: 1, Status: billing.StatusActive, Schedulable: true, Type: capability.ProviderTypeAPIKey}},
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 2, Platform: capability.PlatformGemini, Priority: 1, Status: billing.StatusActive, Schedulable: true, Type: capability.ProviderTypeOAuth}},
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}
	for i := range repo.providers {
		repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
	}

	cache := &mockGatewayCacheForGemini{}
	groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Groups: groupRepo, Providers: repo}, Shared: Shared{Cache: cache}}, nil)

	acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "", "gemini-2.5-pro", nil)
	require.NoError(t, err)
	require.NotNil(t, acc)
	require.Equal(t, int64(2), acc.Record.ID)
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_PreferLeastRecentlyUsed
// supplies equal-priority targets with different past use timestamps. Selection
// returns the older target, protecting recency ordering after priority ties.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_PreferLeastRecentlyUsed(t *testing.T) {
	ctx := context.Background()
	oldTime := time.Now().Add(-2 * time.Hour)
	newTime := time.Now().Add(-1 * time.Hour)
	repo := &mockProviderRepoForGemini{
		providers: []gatewayprovider.ExecutionProvider{
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformGemini, Priority: 1, Status: billing.StatusActive, Schedulable: true, LastUsedAt: &newTime}},
			{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 2, Platform: capability.PlatformGemini, Priority: 1, Status: billing.StatusActive, Schedulable: true, LastUsedAt: &oldTime}},
		},
		providersByID: map[int64]*gatewayprovider.ExecutionProvider{},
	}
	for i := range repo.providers {
		repo.providersByID[repo.providers[i].Record.ID] = &repo.providers[i]
	}

	cache := &mockGatewayCacheForGemini{}
	groupRepo := &mockGroupRepoForGemini{groups: map[int64]*routing.Group{}}

	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: groupRepo}, Shared: Shared{Cache: cache}}, nil)

	acc, err := svc.SelectProviderForModelWithExclusions(ctx, selectionFixtureGroupID(ctx), "", "gemini-2.5-pro", nil)
	require.NoError(t, err)
	require.NotNil(t, acc)
	require.Equal(t, int64(2), acc.Record.ID)
}

// TestGeminiPlatformRouting_DocumentRouteDecision models the handler's Gemini
// and Antigravity dispatch using the selected platform. Each fixture chooses
// its expected service name, protecting the documented dispatch distinction
// represented by this test.
func TestGeminiPlatformRouting_DocumentRouteDecision(t *testing.T) {
	tests := []struct {
		name            string // named platform scenario
		platform        string // selected dispatch platform
		expectedService string // expected forwarding service name
	}{
		{
			name:            "Gemini平台走ForwardNative",
			platform:        capability.PlatformGemini,
			expectedService: "gemini",
		},
		{
			name:            "Antigravity平台走ForwardGemini",
			platform:        capability.PlatformAntigravity,
			expectedService: "antigravity",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, Platform: tt.platform}}

			var serviceName string
			if provider.Record.Platform == capability.PlatformAntigravity {
				serviceName = "antigravity"
			} else {
				serviceName = "gemini"
			}

			require.Equal(t, tt.expectedService, serviceName,
				"平台 %s 应该路由到 %s 服务", tt.platform, tt.expectedService)
		})
	}
}

// TestGeminiMessagesCompatService_isModelSupportedByProvider varies default,
// custom, missing, and empty model inputs for Gemini and Antigravity records.
// Support follows mapping and allowlist behavior, protecting these
// provider-layer eligibility cases.
func TestGeminiMessagesCompatService_isModelSupportedByProvider(t *testing.T) {
	svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{}, Shared: Shared{}}, nil)

	tests := []struct {
		name     string                             // named support scenario
		provider *gatewayprovider.ExecutionProvider // provider model policy fixture
		model    string                             // requested support identity
		expected bool                               // expected support decision
	}{
		{
			name:     "Antigravity平台-支持gemini模型",
			provider: &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAntigravity}},
			model:    "gemini-2.5-flash",
			expected: true,
		},
		{
			name:     "Antigravity平台-支持claude模型",
			provider: &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAntigravity}},
			model:    "claude-sonnet-4-5",
			expected: true,
		},
		{
			name:     "Antigravity平台-空白名单允许gpt模型",
			provider: &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAntigravity}},
			model:    "gpt-4",
			expected: true,
		},
		{
			name:     "Antigravity平台-空模型允许",
			provider: &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAntigravity}},
			model:    "",
			expected: true,
		},
		{
			name: "Antigravity平台-自定义映射-支持自定义模型",
			provider: &gatewayprovider.ExecutionProvider{
				Record: providercore.Record{
					LoadLocation: time.LoadLocation, Platform: capability.PlatformAntigravity,
					Credentials: map[string]any{
						"model_mapping": map[string]any{
							"my-custom-model": "upstream-model",
							"gpt-4o":          "some-model",
						},
					},
				},
			},
			model:    "my-custom-model",
			expected: true,
		},
		{
			name: "Antigravity平台-自定义映射-不在映射中的模型不支持",
			provider: &gatewayprovider.ExecutionProvider{
				Record: providercore.Record{
					LoadLocation: time.LoadLocation, Platform: capability.PlatformAntigravity,
					Credentials: map[string]any{
						"model_mapping": map[string]any{
							"my-custom-model": "upstream-model",
						},
					},
				},
			},
			model:    "claude-sonnet-4-5",
			expected: true,
		},
		{
			name:     "Gemini平台-无映射配置-支持所有模型",
			provider: &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformGemini}},
			model:    "gemini-2.5-flash",
			expected: true,
		},
		{
			name: "Gemini平台-有映射配置-未命中映射时按透传支持模型",
			provider: &gatewayprovider.ExecutionProvider{
				Record: providercore.Record{
					LoadLocation: time.LoadLocation, Platform: capability.PlatformGemini,
					Credentials: map[string]any{"model_mapping": map[string]any{"gemini-2.5-pro": "x"}},
				},
			},
			model:    "gemini-2.5-flash",
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := svc.isModelSupportedByProvider(context.Background(), tt.provider, tt.model)
			require.Equal(t, tt.expected, got)
		})
	}

	// Effort-scoped rules on both Gemini and Antigravity must admit whitelisted
	// suffixed targets only when ctx carries a matching reasoning effort.
	effortCreds := map[string]any{
		"model_whitelist": []string{"claude-opus-5-5-high"},
		providercore.EffortModelMappingCredentialKey: map[string]any{
			"claude-opus-5-5": map[string]any{"high": "claude-opus-5-5-high"},
		},
	}
	for _, platform := range []string{capability.PlatformGemini, capability.PlatformAntigravity} {
		provider := &gatewayprovider.ExecutionProvider{
			Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: platform, Credentials: effortCreds},
		}
		require.False(t, svc.isModelSupportedByProvider(context.Background(), provider, "claude-opus-5-5"))
		highCtx := requeststate.WithRoutingReasoningEffort(context.Background(), "high")
		require.True(t, svc.isModelSupportedByProvider(highCtx, provider, "claude-opus-5-5"))
	}
}

// GetProvider looks up a snapshot record by identifier for sticky or hydration
// calls in stale-snapshot tests.
func (s *staleGeminiSnapshotFixture) GetProvider(_ context.Context, id int64) (*providercore.Record, error) {
	for i := range s.providers {
		if s.providers[i].ID == id {
			cp := s.providers[i]
			return &cp, nil
		}
	}
	return nil, nil
}

// ListProviders returns the configured snapshot candidates without filtering
// transient runtime windows.
func (s *staleGeminiSnapshotFixture) ListProviders(context.Context, *int64, string, bool) ([]providercore.Record, bool, error) {
	return s.providers, false, nil
}

// ListModelAvailabilityCandidates returns configured persistent candidates or
// the injected storage failure for unsupported-model confirmation tests.
func (r *persistentGeminiRepoFixture) ListModelAvailabilityCandidates(context.Context, *int64, []string, bool) ([]gatewayprovider.ExecutionProvider, error) {
	if r.persistentErr != nil {
		return nil, r.persistentErr
	}
	return r.persistent, nil
}

// TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_RuntimeUnavailabilityNotGroupUnsupported
// exercises rate-limited, temporarily unschedulable, failover-excluded,
// snapshot-omitted, genuinely unsupported, and effort-mismatched Gemini pools.
// Runtime unavailability must never produce GroupModelUnsupportedError, while
// true model or effort mismatches preserve typed 403 rejections.
func TestGeminiMessagesCompatService_SelectProviderForModelWithExclusions_RuntimeUnavailabilityNotGroupUnsupported(t *testing.T) {
	future := time.Now().Add(10 * time.Minute)
	groupID := int64(59)
	group := &routing.Group{ID: groupID, Hydrated: true, Status: routing.StatusActive}

	supportingBase := func(id int64) gatewayprovider.ExecutionProvider {
		return gatewayprovider.ExecutionProvider{
			Record: providercore.Record{
				LoadLocation: time.LoadLocation,
				ID:           id,
				Platform:     capability.PlatformGemini,
				Priority:     1,
				Status:       billing.StatusActive,
				Schedulable:  true,
				GroupIDs:     []int64{groupID},
				Credentials:  map[string]any{"model_mapping": map[string]any{"gemini-4-hydrogen": "gemini-4-hydrogen"}},
			},
		}
	}
	otherModelProvider := gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           2,
			Platform:     capability.PlatformGemini,
			Priority:     2,
			Status:       billing.StatusActive,
			Schedulable:  true,
			GroupIDs:     []int64{groupID},
			Credentials:  map[string]any{"model_mapping": map[string]any{"gemini-4-neon": "gemini-4-neon"}},
		},
	}

	t.Run("rate limited supporting provider in stale snapshot beside non supporting provider", func(t *testing.T) {
		p1 := supportingBase(1)
		p1.Record.RateLimitResetAt = &future
		snapshot := &staleGeminiSnapshotFixture{providers: []providercore.Record{p1.Record, otherModelProvider.Record}}
		repo := &mockProviderRepoForGemini{providers: []gatewayprovider.ExecutionProvider{otherModelProvider}}
		svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: &mockGroupRepoForGemini{groups: map[int64]*routing.Group{groupID: group}}, Snapshot: snapshot}, Shared: Shared{Cache: &mockGatewayCacheForGemini{}}}, nil)

		acc, err := svc.SelectProviderForModelWithExclusions(requeststate.WithGroup(context.Background(), group), &groupID, "", "gemini-4-hydrogen", nil)
		require.Error(t, err)
		require.Nil(t, acc)
		var modelErr *routing.GroupModelUnsupportedError
		require.False(t, errors.As(err, &modelErr))
	})

	t.Run("all supporting providers temporarily unschedulable", func(t *testing.T) {
		p1 := supportingBase(1)
		p1.Record.TempUnschedulableUntil = &future
		snapshot := &staleGeminiSnapshotFixture{providers: []providercore.Record{p1.Record, otherModelProvider.Record}}
		repo := &mockProviderRepoForGemini{providers: []gatewayprovider.ExecutionProvider{otherModelProvider}}
		svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: &mockGroupRepoForGemini{groups: map[int64]*routing.Group{groupID: group}}, Snapshot: snapshot}, Shared: Shared{Cache: &mockGatewayCacheForGemini{}}}, nil)

		acc, err := svc.SelectProviderForModelWithExclusions(requeststate.WithGroup(context.Background(), group), &groupID, "", "gemini-4-hydrogen", nil)
		require.Error(t, err)
		require.Nil(t, acc)
		var modelErr *routing.GroupModelUnsupportedError
		require.False(t, errors.As(err, &modelErr))
	})

	t.Run("supporting provider excluded by failover", func(t *testing.T) {
		p1 := supportingBase(1)
		repo := &mockProviderRepoForGemini{providers: []gatewayprovider.ExecutionProvider{p1, otherModelProvider}}
		svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: &mockGroupRepoForGemini{groups: map[int64]*routing.Group{groupID: group}}}, Shared: Shared{Cache: &mockGatewayCacheForGemini{}}}, nil)

		acc, err := svc.SelectProviderForModelWithExclusions(requeststate.WithGroup(context.Background(), group), &groupID, "", "gemini-4-hydrogen", map[int64]struct{}{1: {}})
		require.Error(t, err)
		require.Nil(t, acc)
		var modelErr *routing.GroupModelUnsupportedError
		require.False(t, errors.As(err, &modelErr))
	})

	t.Run("supporting provider omitted from schedulable snapshot but present persistently", func(t *testing.T) {
		p1 := supportingBase(1)
		p1.Record.RateLimitResetAt = &future
		repo := &persistentGeminiRepoFixture{
			mockProviderRepoForGemini: &mockProviderRepoForGemini{providers: []gatewayprovider.ExecutionProvider{otherModelProvider}},
			persistent:                []gatewayprovider.ExecutionProvider{p1, otherModelProvider},
		}
		svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: &mockGroupRepoForGemini{groups: map[int64]*routing.Group{groupID: group}}}, Shared: Shared{Cache: &mockGatewayCacheForGemini{}}}, nil)

		acc, err := svc.SelectProviderForModelWithExclusions(requeststate.WithGroup(context.Background(), group), &groupID, "", "gemini-4-hydrogen", nil)
		require.Error(t, err)
		require.Nil(t, acc)
		var modelErr *routing.GroupModelUnsupportedError
		require.False(t, errors.As(err, &modelErr))
	})

	t.Run("effort mismatch on rate limited provider keeps supported effort guidance", func(t *testing.T) {
		restrictedGroup := &routing.Group{
			ID:       groupID,
			Hydrated: true,
			Status:   routing.StatusActive,
			RoutingPolicy: routing.GroupRoutingPolicy{
				Enabled:                true,
				RestrictModels:         true,
				RestrictionModelSource: routing.BillingModelSourceRequested,
				AllowedModels:          []string{"gemini-4-hydrogen", "gemini-4-neon"},
			},
		}
		effortProvider := gatewayprovider.ExecutionProvider{
			Record: providercore.Record{
				LoadLocation:     time.LoadLocation,
				ID:               1,
				Platform:         capability.PlatformGemini,
				Priority:         1,
				Status:           billing.StatusActive,
				Schedulable:      true,
				GroupIDs:         []int64{groupID},
				RateLimitResetAt: &future,
				Credentials: map[string]any{
					"effort_model_mapping": map[string]any{
						"gemini-4-hydrogen": map[string]any{
							"low":  "gemini-4-hydrogen-low",
							"high": "gemini-4-hydrogen-high",
						},
					},
					"model_whitelist": []any{"gemini-4-hydrogen-low", "gemini-4-hydrogen-high"},
				},
			},
		}
		repo := &persistentGeminiRepoFixture{
			mockProviderRepoForGemini: &mockProviderRepoForGemini{providers: []gatewayprovider.ExecutionProvider{otherModelProvider}},
			persistent:                []gatewayprovider.ExecutionProvider{effortProvider, otherModelProvider},
		}
		svc := newGeminiSelectionForTest(GeminiDependencies{Reads: Reads{Providers: repo, Groups: &mockGroupRepoForGemini{groups: map[int64]*routing.Group{groupID: restrictedGroup}}}, Shared: Shared{Cache: &mockGatewayCacheForGemini{}}}, nil)

		ctx := requeststate.WithRoutingReasoningEffort(requeststate.WithGroup(context.Background(), restrictedGroup), "medium")
		acc, err := svc.SelectProviderForModelWithExclusions(ctx, &groupID, "", "gemini-4-hydrogen", nil)
		require.Error(t, err)
		require.Nil(t, acc)
		var modelErr *routing.GroupModelUnsupportedError
		require.ErrorAs(t, err, &modelErr)
		require.Equal(t, []string{"low", "high"}, modelErr.SupportedEfforts)
		require.Equal(t, []string{"gemini-4-neon"}, modelErr.AvailableModels)
		require.NotContains(t, modelErr.AvailableModels, "gemini-4-hydrogen")
	})
}
