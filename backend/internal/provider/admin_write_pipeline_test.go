package provider

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// admin_write_pipeline_test.go verifies the shared prepareProviderWrite
// pipeline, ManagedConfiguration stripping across write paths, atomic
// CreateProvider group persistence, and BulkUpdate normalization.

// atomicCreateStoreStub implements both AdminStore and DuplicateStore so tests
// confirm CreateProvider uses CreateWithProviderGroups when groupIDs are set.
type atomicCreateStoreStub struct {
	AdminStore
	createdWithGroups *Record           // provider submitted to CreateWithProviderGroups
	memberships       []GroupMembership // memberships submitted atomically
	plainCreateCalls  int               // unexpected Create call count
	bindGroupsCalls   int               // unexpected BindGroups call count
}

// adminGroupsStub records ValidateGroups calls.
type adminGroupsStub struct {
	AdminGroups
	validated []int64 // last validated group IDs
}

// pipelineBulkStoreStub records BulkUpdate and UpdateExtra calls for pipeline
// assertions.
type pipelineBulkStoreStub struct {
	AdminStore
	targets         []*Record          // records returned by GetByIDs
	lastBulkUpdate  ProviderBulkUpdate // captured bulk update payload
	lastExtraUpdate map[string]any     // captured UpdateExtra payload
	bulkCalls       int                // number of BulkUpdate calls
	extraCalls      int                // number of UpdateExtra calls
}

// reauthorizeStoreStub records UpdateProvider and UpdateProviderExtra calls
// from ManagedRefreshService.Reauthorize.
type reauthorizeStoreStub struct {
	ManagedCredentialStore
	updatedInput *UpdateProviderInput // captured UpdateProvider input
	extraPatches []map[string]any     // captured UpdateProviderExtra patches
}

// Create records a non-atomic Create call.
func (s *atomicCreateStoreStub) Create(_ context.Context, value *Record) error {
	s.plainCreateCalls++
	value.ID = 100
	return nil
}

// BindGroups records a separate BindGroups call.
func (s *atomicCreateStoreStub) BindGroups(_ context.Context, _ int64, _ []int64) error {
	s.bindGroupsCalls++
	return nil
}

// CreateWithProviderGroups records the atomic creation call and assigns an ID.
func (s *atomicCreateStoreStub) CreateWithProviderGroups(_ context.Context, value *Record, memberships []GroupMembership) error {
	value.ID = 101
	s.createdWithGroups = CloneRecord(value)
	s.memberships = append([]GroupMembership(nil), memberships...)
	return nil
}

// ValidateGroups copies ids and succeeds.
func (g *adminGroupsStub) ValidateGroups(_ context.Context, ids []int64) error {
	g.validated = append([]int64(nil), ids...)
	return nil
}

// GetByIDs returns targets for bulk-update preflight validation.
func (s *pipelineBulkStoreStub) GetByIDs(_ context.Context, _ []int64) ([]*Record, error) {
	return s.targets, nil
}

// BulkUpdate records updates and reports all IDs affected.
func (s *pipelineBulkStoreStub) BulkUpdate(_ context.Context, ids []int64, updates ProviderBulkUpdate) (int64, error) {
	s.bulkCalls++
	s.lastBulkUpdate = updates
	return int64(len(ids)), nil
}

// UpdateExtra records updates and succeeds.
func (s *pipelineBulkStoreStub) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	s.extraCalls++
	s.lastExtraUpdate = updates
	return nil
}

// UpdateProvider returns a copy of an OAuth provider and captures input.
func (s *reauthorizeStoreStub) UpdateProvider(_ context.Context, id int64, input *UpdateProviderInput) (*Record, error) {
	s.updatedInput = input
	return &Record{ID: id, Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeOAuth}, nil
}

// UpdateProviderExtra captures updates and succeeds.
func (s *reauthorizeStoreStub) UpdateProviderExtra(_ context.Context, _ int64, updates map[string]any) error {
	s.extraPatches = append(s.extraPatches, updates)
	return nil
}

// ClearProviderError returns nil to leave the updated provider unchanged.
func (s *reauthorizeStoreStub) ClearProviderError(_ context.Context, _ int64) (*Record, error) {
	return nil, nil
}

// newTestPipelineAdmin constructs an Admin with deterministic creation options.
func newTestPipelineAdmin(store AdminStore, groups AdminGroups) *Admin {
	return NewAdmin(store, AdminOptions{
		Groups: groups,
		Creation: CreationOptions{
			Now:          func() time.Time { return time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC) },
			LoadLocation: time.LoadLocation,
			NewSeed:      func() string { return "00000000-0000-4000-8000-000000000001" },
		},
		Credentials: CreateCredentialHooks{
			Prepare:  func(*Record) {},
			Validate: func(context.Context, *Record) error { return nil },
		},
	})
}

// TestCreateProviderUsesAtomicCreateWithProviderGroupsAndStripsManagedKeys
// checks that CreateProvider validates groups, uses CreateWithProviderGroups
// instead of separate Create+BindGroups calls, and discards ManagedConfiguration
// keys submitted by external callers.
func TestCreateProviderUsesAtomicCreateWithProviderGroupsAndStripsManagedKeys(t *testing.T) {
	store := &atomicCreateStoreStub{}
	groups := &adminGroupsStub{}
	admin := newTestPipelineAdmin(store, groups)

	created, err := admin.CreateProvider(context.Background(), &CreateProviderInput{
		Name:        "atomic",
		Platform:    capability.PlatformAnthropic,
		Type:        capability.ProviderTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra: map[string]any{
			"quota_used":            999,
			"model_rate_limits":     map[string]any{"claude": "2099-01-01T00:00:00Z"},
			"grok_billing_snapshot": map[string]any{"tier": "forged"},
			"custom_label":          "keep-me",
		},
		GroupIDs: []int64{3, 7},
	})
	require.NoError(t, err)
	require.Equal(t, int64(101), created.ID)
	require.Equal(t, []int64{3, 7}, groups.validated)
	require.Zero(t, store.plainCreateCalls)
	require.Zero(t, store.bindGroupsCalls)
	require.NotNil(t, store.createdWithGroups)
	require.Equal(t, []GroupMembership{{GroupID: 3}, {GroupID: 7}}, store.memberships)
	require.NotContains(t, store.createdWithGroups.Extra, "quota_used")
	require.NotContains(t, store.createdWithGroups.Extra, "model_rate_limits")
	require.NotContains(t, store.createdWithGroups.Extra, "grok_billing_snapshot")
	require.Equal(t, "keep-me", store.createdWithGroups.Extra["custom_label"])
}

// TestBulkUpdateProvidersNormalizesConcurrencyAndLegacyWS verifies mixed-batch
// NormalizeProviderConcurrency (producing ConcurrencyUpdates for Grok OAuth
// alongside OpenAI), uniform Grok OAuth clamping (0 -> 1), ManagedConfiguration
// stripping, and openai_ws_force_http stripping from shared Extra.
func TestBulkUpdateProvidersNormalizesConcurrencyAndLegacyWS(t *testing.T) {
	zero := 0

	t.Run("mixed batch uses per-ID concurrency updates and strips managed/legacy keys", func(t *testing.T) {
		store := &pipelineBulkStoreStub{
			targets: []*Record{
				{ID: 1, Platform: capability.PlatformGrok, Type: capability.ProviderTypeOAuth},
				{ID: 2, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth, Credentials: map[string]any{"access_token": "tok"}},
			},
		}
		admin := newTestPipelineAdmin(store, nil)
		_, err := admin.BulkUpdateProviders(context.Background(), &BulkUpdateProvidersInput{
			ProviderIDs: []int64{1, 2},
			Concurrency: &zero,
			Extra: map[string]any{
				"quota_used":           123,
				"openai_ws_force_http": true,
				"custom_note":          "ok",
			},
		})
		require.NoError(t, err)
		require.Equal(t, 1, store.bulkCalls)
		require.Nil(t, store.lastBulkUpdate.Concurrency)
		require.Equal(t, map[int64]int{1: 1, 2: 0}, store.lastBulkUpdate.ConcurrencyUpdates)
		require.NotContains(t, store.lastBulkUpdate.Extra, "quota_used")
		require.NotContains(t, store.lastBulkUpdate.Extra, "openai_ws_force_http")
		require.Equal(t, "ok", store.lastBulkUpdate.Extra["custom_note"])
		require.Contains(t, store.lastBulkUpdate.ProtocolUpdates, int64(2))
	})

	t.Run("uniform grok oauth batch clamps concurrency to 1", func(t *testing.T) {
		store := &pipelineBulkStoreStub{
			targets: []*Record{
				{ID: 1, Platform: capability.PlatformGrok, Type: capability.ProviderTypeOAuth},
			},
		}
		admin := newTestPipelineAdmin(store, nil)
		_, err := admin.BulkUpdateProviders(context.Background(), &BulkUpdateProvidersInput{
			ProviderIDs: []int64{1},
			Concurrency: &zero,
		})
		require.NoError(t, err)
		require.NotNil(t, store.lastBulkUpdate.Concurrency)
		require.Equal(t, 1, *store.lastBulkUpdate.Concurrency)
		require.Nil(t, store.lastBulkUpdate.ConcurrencyUpdates)
	})
}

// TestWritePathsRejectInvalidQuotaAndHeaderAndStripManagedKeys checks that
// UpdateProviderExtra, BulkUpdateProviders, and Reauthorize share
// prepareProviderWrite validation for invalid quota reset configs, invalid
// upstream request-ID headers, and ManagedConfiguration keys.
func TestWritePathsRejectInvalidQuotaAndHeaderAndStripManagedKeys(t *testing.T) {
	store := &pipelineBulkStoreStub{}
	admin := newTestPipelineAdmin(store, nil)

	require.Error(t, admin.UpdateProviderExtra(context.Background(), 1, map[string]any{
		"quota_reset_timezone": "Mars/Olympus",
	}))
	require.Error(t, admin.UpdateProviderExtra(context.Background(), 1, map[string]any{
		"upstream_request_id_header": "invalid header\r\n",
	}))
	require.Zero(t, store.extraCalls)

	// ManagedConfiguration-only patch becomes empty and is a no-op.
	require.NoError(t, admin.UpdateProviderExtra(context.Background(), 1, map[string]any{
		"quota_used":        500,
		"model_rate_limits": map[string]any{"m": "2099-01-01T00:00:00Z"},
	}))
	require.Zero(t, store.extraCalls)

	_, err := admin.BulkUpdateProviders(context.Background(), &BulkUpdateProvidersInput{
		ProviderIDs: []int64{1},
		Extra:       map[string]any{"quota_reset_timezone": "Mars/Olympus"},
	})
	require.Error(t, err)
	require.Zero(t, store.bulkCalls)

	reauthStore := &reauthorizeStoreStub{}
	svc := NewManagedRefreshService(ManagedRefreshOptions{
		Store: reauthStore,
		Warn:  func(string, ...any) {},
		Error: func(string, ...any) {},
	})
	existing := &Record{ID: 8, Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeOAuth}
	_, err = svc.Reauthorize(context.Background(), existing, ManagedReauthorizationInput{
		Credentials: map[string]any{"access_token": "tok"},
		Extra: map[string]any{
			"quota_used":   777,
			"custom_field": "kept",
		},
	})
	require.NoError(t, err)
	require.Len(t, reauthStore.extraPatches, 1)
	require.NotContains(t, reauthStore.extraPatches[0], "quota_used")
	require.Equal(t, "kept", reauthStore.extraPatches[0]["custom_field"])
}
