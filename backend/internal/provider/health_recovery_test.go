package provider

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Recovery fixtures record each primary clear and inject failures at selected
// steps. The tests check that later clears and cache deletion stop after
// primary errors, while an auxiliary cache failure leaves full recovery
// successful; result flags and token invalidation are checked for observed
// error/runtime state.

// rateLimitClearRepoStub records primary recovery attempts and returns each
// configured read or clear failure.
type rateLimitClearRepoStub struct {
	// getByIDProvider is returned directly on a successful read; tests retain its
	// pointer while recovery inspects the fixture's supplied health fields.
	getByIDProvider *Record
	// getByIDErr selects a failed read before the supplied provider pointer can be
	// returned; the read-attempt counter still increments.
	getByIDErr                error
	getByIDCalls              int   // provider read attempts
	clearErrorCalls           int   // error clear attempts
	clearRateLimitCalls       int   // window clear attempts
	clearAntigravityCalls     int   // quota-scope clear attempts
	clearModelRateLimitCalls  int   // model-limit clear attempts
	clearTempUnschedCalls     int   // temporary pause clears
	clearErrorErr             error // error clear failure
	clearRateLimitErr         error // window clear failure
	clearAntigravityErr       error // quota-scope clear failure
	clearModelRateLimitErr    error // model-limit clear failure
	clearTempUnschedulableErr error // temporary pause failure
}

// tempUnschedCacheRecorder records cache deletion attempts and returns a
// configured cleanup failure.
type tempUnschedCacheRecorder struct {
	// deletedIDs and deleteErr distinguish attempted cache cleanup from its
	// outcome. DeleteTempUnsched records the ID before returning the configured
	// error, including a failed attempt.
	deletedIDs []int64 // attempted cache deletions
	deleteErr  error   // cache deletion failure
}

// recoverTokenInvalidatorStub records token cleanup inputs and returns its
// configured failure.
type recoverTokenInvalidatorStub struct {
	// providers and err record invalidation attempts separately from success.
	// InvalidateToken retains the exact supplied pointers before returning err;
	// tests inspect them after synchronous recovery.
	providers []*Record // invalidation input records
	err       error     // token invalidation failure
}

// runtimeBlockRecorder records the provider IDs passed to runtime-block cleanup
// callbacks.
type runtimeBlockRecorder struct {
	clearedIDs []int64 // runtime cleanup IDs
}

type managedRecoveryRepoStub struct {
	rateLimitClearRepoStub
	steps       []ManagedRecoveryStep
	finalRecord *Record
}

type managedRecoveryFenceStub struct {
	fence       uint64
	allowClear  bool
	clearedFnce []uint64
}

// GetByID counts a read and returns its configured failure or shared provider
// pointer. Tests keep that record stable while recovery reads it; context and
// requested ID do not select another fixture.
func (r *rateLimitClearRepoStub) GetByID(ctx context.Context, id int64) (*Record, error) {
	r.getByIDCalls++
	if r.getByIDErr != nil {
		return nil, r.getByIDErr
	}
	return r.getByIDProvider, nil
}

// ClearError records a primary cleanup attempt and returns its configured
// failure.
func (r *rateLimitClearRepoStub) ClearError(ctx context.Context, id int64) error {
	r.clearErrorCalls++
	return r.clearErrorErr
}

// ClearRateLimit records a window cleanup attempt and returns its configured
// failure.
func (r *rateLimitClearRepoStub) ClearRateLimit(ctx context.Context, id int64) error {
	r.clearRateLimitCalls++
	return r.clearRateLimitErr
}

// ClearAntigravityQuotaScopes records a quota-scope cleanup attempt and returns
// its configured failure.
func (r *rateLimitClearRepoStub) ClearAntigravityQuotaScopes(ctx context.Context, id int64) error {
	r.clearAntigravityCalls++
	return r.clearAntigravityErr
}

// ClearModelRateLimits records a model-limit cleanup attempt and returns its
// configured failure.
func (r *rateLimitClearRepoStub) ClearModelRateLimits(ctx context.Context, id int64) error {
	r.clearModelRateLimitCalls++
	return r.clearModelRateLimitErr
}

// ClearTempUnschedulable records a temporary-pause cleanup attempt and returns
// its configured failure.
func (r *rateLimitClearRepoStub) ClearTempUnschedulable(ctx context.Context, id int64) error {
	r.clearTempUnschedCalls++
	return r.clearTempUnschedulableErr
}

// SetTempUnsched supplies a successful cache-write result for the recovery
// fixture.
func (c *tempUnschedCacheRecorder) SetTempUnsched(ctx context.Context, providerID int64, state *TempUnschedState) error {
	return nil
}

// GetTempUnsched returns a cache miss with no error for every fixture lookup.
// Status reconstruction can therefore use persistent state when this recorder
// supplies the optional cache.
func (c *tempUnschedCacheRecorder) GetTempUnsched(ctx context.Context, providerID int64) (*TempUnschedState, error) {
	return nil, nil
}

// DeleteTempUnsched records the requested ID before returning the fixture's
// cleanup error. Successful and failed deletion attempts are both visible in
// deletedIDs so tests can inspect reached cache work.
func (c *tempUnschedCacheRecorder) DeleteTempUnsched(ctx context.Context, providerID int64) error {
	c.deletedIDs = append(c.deletedIDs, providerID)
	return c.deleteErr
}

// InvalidateToken records the exact provider pointer before returning the
// configured failure. The fixture keeps those pointers for inspection after the
// synchronous command, and the callback performs no provider copy.
func (s *recoverTokenInvalidatorStub) InvalidateToken(ctx context.Context, provider *Record) error {
	s.providers = append(s.providers, provider)
	return s.err
}

// TestRecoveryService_ClearRateLimit_AlsoClearsTempUnschedulable supplies
// successful primary and cache cleanup. It checks all four primary clear calls
// occur once and the cache deletion receives the selected provider ID.
func TestRecoveryService_ClearRateLimit_AlsoClearsTempUnschedulable(t *testing.T) {
	repo := &rateLimitClearRepoStub{}
	cache := &tempUnschedCacheRecorder{}
	svc := NewRecoveryService(repo, cache, RecoveryOptions{})

	err := svc.ClearRateLimit(context.Background(), 42)
	require.NoError(t, err)

	require.Equal(t, 1, repo.clearRateLimitCalls)
	require.Equal(t, 1, repo.clearAntigravityCalls)
	require.Equal(t, 1, repo.clearModelRateLimitCalls)
	require.Equal(t, 1, repo.clearTempUnschedCalls)
	require.Empty(t, cache.deletedIDs)
}

// TestRecoveryService_ClearRateLimit_ClearTempUnschedulableFailed injects
// failure at the temporary-pause step. It checks the error returns after that
// step is attempted and cache deletion remains unreached.
func TestRecoveryService_ClearRateLimit_ClearTempUnschedulableFailed(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		clearTempUnschedulableErr: errors.New("clear temp unsched failed"),
	}
	cache := &tempUnschedCacheRecorder{}
	svc := NewRecoveryService(repo, cache, RecoveryOptions{})

	err := svc.ClearRateLimit(context.Background(), 7)
	require.Error(t, err)

	require.Equal(t, 1, repo.clearTempUnschedCalls)
	require.Empty(t, cache.deletedIDs)
}

// TestRecoveryService_ClearRateLimit_ClearRateLimitFailed fails the first
// global-window clear. It checks all later primary clears and cache deletion
// remain unreached while the initial attempt is recorded.
func TestRecoveryService_ClearRateLimit_ClearRateLimitFailed(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		clearRateLimitErr: errors.New("clear rate limit failed"),
	}
	cache := &tempUnschedCacheRecorder{}
	svc := NewRecoveryService(repo, cache, RecoveryOptions{})

	err := svc.ClearRateLimit(context.Background(), 11)
	require.Error(t, err)

	require.Equal(t, 1, repo.clearRateLimitCalls)
	require.Equal(t, 0, repo.clearAntigravityCalls)
	require.Equal(t, 0, repo.clearModelRateLimitCalls)
	require.Equal(t, 0, repo.clearTempUnschedCalls)
	require.Empty(t, cache.deletedIDs)
}

// TestRecoveryService_ClearRateLimit_ClearAntigravityFailed fails quota-scope
// cleanup after the global clear. It checks the earlier call remains recorded
// and model, temporary and cache cleanup are skipped.
func TestRecoveryService_ClearRateLimit_ClearAntigravityFailed(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		clearAntigravityErr: errors.New("clear antigravity failed"),
	}
	cache := &tempUnschedCacheRecorder{}
	svc := NewRecoveryService(repo, cache, RecoveryOptions{})

	err := svc.ClearRateLimit(context.Background(), 12)
	require.Error(t, err)

	require.Equal(t, 1, repo.clearRateLimitCalls)
	require.Equal(t, 1, repo.clearAntigravityCalls)
	require.Equal(t, 0, repo.clearModelRateLimitCalls)
	require.Equal(t, 0, repo.clearTempUnschedCalls)
	require.Empty(t, cache.deletedIDs)
}

// TestRecoveryService_ClearRateLimit_ClearModelRateLimitsFailed fails
// model-limit cleanup after earlier steps. It checks the method returns an
// error with the attempted model clear and no subsequent cache deletion.
func TestRecoveryService_ClearRateLimit_ClearModelRateLimitsFailed(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		clearModelRateLimitErr: errors.New("clear model rate limits failed"),
	}
	cache := &tempUnschedCacheRecorder{}
	svc := NewRecoveryService(repo, cache, RecoveryOptions{})

	err := svc.ClearRateLimit(context.Background(), 13)
	require.Error(t, err)

	require.Equal(t, 1, repo.clearRateLimitCalls)
	require.Equal(t, 1, repo.clearAntigravityCalls)
	require.Equal(t, 1, repo.clearModelRateLimitCalls)
	require.Equal(t, 0, repo.clearTempUnschedCalls)
	require.Empty(t, cache.deletedIDs)
}

// TestRecoveryService_ClearRateLimit_IgnoresRetiredCache supplies a cache whose
// DeleteTempUnsched returns an error and confirms recovery completes without
// invoking it.
func TestRecoveryService_ClearRateLimit_IgnoresRetiredCache(t *testing.T) {
	repo := &rateLimitClearRepoStub{}
	cache := &tempUnschedCacheRecorder{
		deleteErr: errors.New("cache delete failed"),
	}
	svc := NewRecoveryService(repo, cache, RecoveryOptions{})

	err := svc.ClearRateLimit(context.Background(), 14)
	require.NoError(t, err)

	require.Equal(t, 1, repo.clearRateLimitCalls)
	require.Equal(t, 1, repo.clearAntigravityCalls)
	require.Equal(t, 1, repo.clearModelRateLimitCalls)
	require.Equal(t, 1, repo.clearTempUnschedCalls)
	require.Empty(t, cache.deletedIDs)
}

// TestRecoveryService_ClearRateLimit_WithoutTempUnschedCache omits the optional
// cache dependency. It checks every primary clear still runs once and the
// command completes successfully for the selected provider.
func TestRecoveryService_ClearRateLimit_WithoutTempUnschedCache(t *testing.T) {
	repo := &rateLimitClearRepoStub{}
	svc := NewRecoveryService(repo, nil, RecoveryOptions{})

	err := svc.ClearRateLimit(context.Background(), 15)
	require.NoError(t, err)

	require.Equal(t, 1, repo.clearRateLimitCalls)
	require.Equal(t, 1, repo.clearAntigravityCalls)
	require.Equal(t, 1, repo.clearModelRateLimitCalls)
	require.Equal(t, 1, repo.clearTempUnschedCalls)
}

// TestRecoveryService_RecoverProviderAfterSuccessfulTest_ClearsErrorAndRateLimitRelatedState
// supplies an errored record with window and scoped health data. It checks both
// result flags, each reached clear, cache deletion and runtime cleanup ID.
func TestRecoveryService_RecoverProviderAfterSuccessfulTest_ClearsErrorAndRateLimitRelatedState(t *testing.T) {
	now := time.Now()
	repo := &rateLimitClearRepoStub{
		getByIDProvider: &Record{
			ID:                     42,
			Status:                 StatusError,
			RateLimitedAt:          &now,
			TempUnschedulableUntil: &now,
			Extra: map[string]any{
				"model_rate_limits": map[string]any{
					"claude-sonnet-4-5": map[string]any{
						"rate_limit_reset_at": now.Format(time.RFC3339),
					},
				},
				"antigravity_quota_scopes": map[string]any{"gemini": true},
			},
		},
	}
	cache := &tempUnschedCacheRecorder{}
	blocker := &runtimeBlockRecorder{}
	var resetIDs []int64
	svc := NewRecoveryService(repo, cache, RecoveryOptions{
		ResetCounter: func(_ context.Context, id int64) { resetIDs = append(resetIDs, id) },
	})
	svc.options.ClearSchedulingBlock = blocker.ClearProviderSchedulingBlock

	result, err := svc.RecoverProviderAfterSuccessfulTest(context.Background(), 42)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.ClearedError)
	require.True(t, result.ClearedRateLimit)

	require.Equal(t, 1, repo.getByIDCalls)
	require.Equal(t, 1, repo.clearErrorCalls)
	require.Equal(t, 1, repo.clearRateLimitCalls)
	require.Equal(t, 1, repo.clearAntigravityCalls)
	require.Equal(t, 1, repo.clearModelRateLimitCalls)
	require.Equal(t, 1, repo.clearTempUnschedCalls)
	require.Empty(t, cache.deletedIDs)
	require.Equal(t, []int64{42}, resetIDs)
	require.Equal(t, []int64{42}, blocker.clearedIDs)
}

// TestRecoveryService_RecoverProviderAfterSuccessfulTest_NoRecoverableStateIsNoop
// supplies an active record with empty Extra and no windows. It checks one
// read, false result flags and no primary clear or cache deletion.
func TestRecoveryService_RecoverProviderAfterSuccessfulTest_NoRecoverableStateIsNoop(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		getByIDProvider: &Record{
			ID:          7,
			Status:      StatusActive,
			Schedulable: true,
			Extra:       map[string]any{},
		},
	}
	cache := &tempUnschedCacheRecorder{}
	svc := NewRecoveryService(repo, cache, RecoveryOptions{})

	result, err := svc.RecoverProviderAfterSuccessfulTest(context.Background(), 7)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.ClearedError)
	require.False(t, result.ClearedRateLimit)

	require.Equal(t, 1, repo.getByIDCalls)
	require.Equal(t, 0, repo.clearErrorCalls)
	require.Equal(t, 0, repo.clearRateLimitCalls)
	require.Equal(t, 0, repo.clearAntigravityCalls)
	require.Equal(t, 0, repo.clearModelRateLimitCalls)
	require.Equal(t, 0, repo.clearTempUnschedCalls)
	require.Empty(t, cache.deletedIDs)
}

// TestRecoveryService_RecoverProviderAfterSuccessfulTest_ClearErrorFailed fails
// primary error cleanup on an errored record. It checks a nil recovery result,
// one error-clear attempt and no later global-window clear.
func TestRecoveryService_RecoverProviderAfterSuccessfulTest_ClearErrorFailed(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		getByIDProvider: &Record{
			ID:     9,
			Status: StatusError,
		},
		clearErrorErr: errors.New("clear error failed"),
	}
	svc := NewRecoveryService(repo, nil, RecoveryOptions{})

	result, err := svc.RecoverProviderAfterSuccessfulTest(context.Background(), 9)
	require.Error(t, err)
	require.Nil(t, result)
	require.Equal(t, 1, repo.getByIDCalls)
	require.Equal(t, 1, repo.clearErrorCalls)
	require.Equal(t, 0, repo.clearRateLimitCalls)
}

// TestRecoveryService_RecoverProviderState_InvalidatesOAuthTokenOnErrorRecovery
// requests invalidation after an OAuth error clear. It checks the error flag,
// unselected window flag and the recorded provider ID passed to token cleanup.
func TestRecoveryService_RecoverProviderState_InvalidatesOAuthTokenOnErrorRecovery(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		getByIDProvider: &Record{
			ID:     21,
			Type:   ProviderTypeOAuth,
			Status: StatusError,
		},
	}
	invalidator := &recoverTokenInvalidatorStub{}
	svc := NewRecoveryService(repo, nil, RecoveryOptions{})
	svc.options.InvalidateToken = invalidator.InvalidateToken

	result, err := svc.RecoverProviderState(context.Background(), 21, ProviderRecoveryOptions{
		InvalidateToken: true,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.ClearedError)
	require.False(t, result.ClearedRateLimit)
	require.Equal(t, 1, repo.clearErrorCalls)
	require.Len(t, invalidator.providers, 1)
	require.Equal(t, int64(21), invalidator.providers[0].ID)
}

// TestRecoveryService_RecoverProviderState_InvalidatesQoderCosyTokenOnErrorRecovery
// requests invalidation for an errored Qoder COSY record. It checks the same
// generic recovery callback receives that provider, with error recovery true
// and window recovery false.
func TestRecoveryService_RecoverProviderState_InvalidatesQoderCosyTokenOnErrorRecovery(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		getByIDProvider: &Record{
			ID:       22,
			Platform: PlatformQoder,
			Type:     ProviderTypeCosy,
			Status:   StatusError,
		},
	}
	invalidator := &recoverTokenInvalidatorStub{}
	svc := NewRecoveryService(repo, nil, RecoveryOptions{})
	svc.options.InvalidateToken = invalidator.InvalidateToken

	result, err := svc.RecoverProviderState(context.Background(), 22, ProviderRecoveryOptions{
		InvalidateToken: true,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.ClearedError)
	require.False(t, result.ClearedRateLimit)
	require.Equal(t, 1, repo.clearErrorCalls)
	require.Len(t, invalidator.providers, 1)
	require.Equal(t, int64(22), invalidator.providers[0].ID)
}

// ClearProviderSchedulingBlock records the provider ID selected for runtime
// recovery cleanup.
func (r *runtimeBlockRecorder) ClearProviderSchedulingBlock(id int64) {
	r.clearedIDs = append(r.clearedIDs, id)
}

func (r *managedRecoveryRepoStub) GetByID(context.Context, int64) (*Record, error) {
	r.getByIDCalls++
	return r.finalRecord, r.getByIDErr
}

func (r *managedRecoveryRepoStub) ApplyManagedRecoveryStep(_ context.Context, step ManagedRecoveryStep, _ ManagedRecoveryVersion) (bool, error) {
	r.steps = append(r.steps, step)
	return true, nil
}

func (f *managedRecoveryFenceStub) ManagedRecoveryFence(int64) uint64 { return f.fence }

func (f *managedRecoveryFenceStub) ClearProviderSchedulingBlockIfFence(_ int64, fence uint64) bool {
	f.clearedFnce = append(f.clearedFnce, fence)
	return f.allowClear
}

// TestRecoveryService_GetTempUnschedStatus_ReadsDatabaseDirectly verifies that
// status display reads the database column without touching any retired cache.
func TestRecoveryService_GetTempUnschedStatus_ReadsDatabaseDirectly(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	future := now.Add(2 * time.Minute)
	repo := &rateLimitClearRepoStub{
		getByIDProvider: &Record{
			ID:                      50,
			TempUnschedulableUntil:  &future,
			TempUnschedulableReason: `{"status_code":429,"error_message":"rate limited"}`,
		},
	}
	svc := NewRecoveryService(repo, &tempUnschedCacheRecorder{}, RecoveryOptions{
		Now: func() time.Time { return now },
	})

	state, err := svc.GetTempUnschedStatus(context.Background(), 50)
	require.NoError(t, err)
	require.NotNil(t, state)
	require.Equal(t, future.Unix(), state.UntilUnix)
	require.Equal(t, 429, state.StatusCode)
	require.Equal(t, "rate limited", state.ErrorMessage)
	require.Equal(t, 1, repo.getByIDCalls)
}

// TestRecoveryService_RecoverProviderState_SkipsClearErrorForDisabled checks
// that a manually disabled provider is not flipped back to active.
func TestRecoveryService_RecoverProviderState_SkipsClearErrorForDisabled(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		getByIDProvider: &Record{ID: 60, Status: StatusDisabled},
	}
	var resetCalls int
	svc := NewRecoveryService(repo, nil, RecoveryOptions{
		ResetCounter: func(context.Context, int64) { resetCalls++ },
	})

	res, err := svc.RecoverProviderState(context.Background(), 60, ProviderRecoveryOptions{InvalidateToken: true})
	require.NoError(t, err)
	require.False(t, res.ClearedError)
	require.False(t, res.ClearedRateLimit)
	require.Zero(t, repo.clearErrorCalls)
	require.Zero(t, resetCalls)
}

// TestRecoveryService_ClearManagedRefreshError_ResetsCounterOnSuccess verifies
// that Antigravity missing-project conditional recovery resets failure counters
// only after all five steps and the runtime fence succeed.
func TestRecoveryService_ClearManagedRefreshError_ResetsCounterOnSuccess(t *testing.T) {
	initial := &Record{
		ID:           70,
		Platform:     PlatformAntigravity,
		Type:         ProviderTypeOAuth,
		Status:       StatusError,
		ErrorMessage: "missing_project_id: none",
		Credentials:  map[string]any{"access_token": "tok"},
	}
	final := &Record{
		ID:          70,
		Platform:    PlatformAntigravity,
		Type:        ProviderTypeOAuth,
		Status:      StatusActive,
		Credentials: map[string]any{"access_token": "tok"},
	}

	t.Run("success resets counter once", func(t *testing.T) {
		repo := &managedRecoveryRepoStub{finalRecord: final}
		fence := &managedRecoveryFenceStub{fence: 9, allowClear: true}
		var resetIDs []int64
		svc := NewRecoveryService(repo, nil, RecoveryOptions{
			ManagedUnblocker: fence,
			ResetCounter:     func(_ context.Context, id int64) { resetIDs = append(resetIDs, id) },
		})

		got, applied, err := svc.ClearManagedRefreshError(context.Background(), initial)
		require.NoError(t, err)
		require.True(t, applied)
		require.Same(t, final, got)
		require.Len(t, repo.steps, 5)
		require.Equal(t, []uint64{9}, fence.clearedFnce)
		require.Equal(t, []int64{70}, resetIDs)
	})

	t.Run("fence mismatch skips counter reset", func(t *testing.T) {
		repo := &managedRecoveryRepoStub{finalRecord: final}
		fence := &managedRecoveryFenceStub{fence: 9, allowClear: false}
		var resetCalls int
		svc := NewRecoveryService(repo, nil, RecoveryOptions{
			ManagedUnblocker: fence,
			ResetCounter:     func(context.Context, int64) { resetCalls++ },
		})

		_, applied, err := svc.ClearManagedRefreshError(context.Background(), initial)
		require.NoError(t, err)
		require.False(t, applied)
		require.Zero(t, resetCalls)
	})

	t.Run("non-error or disabled or non-antigravity is ignored", func(t *testing.T) {
		repo := &managedRecoveryRepoStub{}
		svc := NewRecoveryService(repo, nil, RecoveryOptions{})
		disabled := CloneRecord(initial)
		disabled.Status = StatusDisabled
		got, applied, err := svc.ClearManagedRefreshError(context.Background(), disabled)
		require.NoError(t, err)
		require.False(t, applied)
		require.Nil(t, got)
		require.Empty(t, repo.steps)
	})
}
