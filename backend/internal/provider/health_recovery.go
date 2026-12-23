package provider

import (
	"context"
	"encoding/json"
	"time"
)

// health_recovery.go clears recoverable provider health state and reconstructs
// temporary-pause status for display.
// Provider recovery clears error status, global windows, platform scopes, model
// limits and temporary pauses through ordered store calls. A later primary
// failure can leave earlier successful production writes in place, while error
// cleanup requires error status and retains the manual scheduling switch. Both
// generic ID-based recovery and conditional Antigravity missing-project refresh
// recovery live on RecoveryService.
//
// Auxiliary invalidation and runtime cleanup can fail or run after primary
// state already changed. Full recovery resets failure counters and runtime
// blocks at most once per call. Status display reads the database column
// directly and decodes its mixed structured/plain reason. A JSON reason can
// replace the initial column deadline; only its zero deadline inherits the
// column value, and omitted fields retain Go zero values.

// RecoveryStore supplies usable provider reads and separate primary
// health-cleanup calls for recovery commands.
type RecoveryStore interface {
	// GetByID returns a usable provider on success so recovery can inspect its
	// state. Missing providers and read failures return errors; the caller chooses
	// subsequent primary cleanup from the returned observation.
	GetByID(context.Context, int64) (*Record, error)
	// ClearError attempts active status and empty error text for the provider. The
	// production writer retains the manual scheduling switch and health windows,
	// so subsequent recovery steps remain separate decisions.
	ClearError(context.Context, int64) error
	// ClearRateLimit attempts provider rate-limit and overload column cleanup.
	// Scoped Extra limits and temporary pauses remain separate; errors stop later
	// primary recovery while earlier successful calls can remain applied.
	ClearRateLimit(context.Context, int64) error
	// ClearAntigravityQuotaScopes attempts quota-scope removal for the selected
	// provider. Generic recovery treats it as a primary step, returning its error
	// before later model and temporary cleanup.
	ClearAntigravityQuotaScopes(context.Context, int64) error
	// ClearModelRateLimits attempts removal of model-limit data for the selected
	// provider. Full recovery returns its error, while temporary-only cleanup logs
	// that failure and continues its runtime phase.
	ClearModelRateLimits(context.Context, int64) error
	// ClearTempUnschedulable attempts removal of the persistent deadline and
	// reason for the provider. Cache deletion follows separately, and the
	// production writer can return success even when no row matches.
	ClearTempUnschedulable(context.Context, int64) error
}

// RecoveryOptions supplies clock, diagnostics and auxiliary cleanup callbacks
// for synchronous provider recovery.
type RecoveryOptions struct {
	// Now supplies temporary-status comparison time; NewRecoveryService selects
	// time.Now when this clock callback is absent.
	Now func() time.Time
	// Warn observes auxiliary failures while primary recovery may continue;
	// NewRecoveryService selects a no-op when this callback is absent.
	Warn func(string, ...any)
	// InvalidateToken optionally runs after requested error recovery. Its failure
	// is logged and leaves the earlier primary clear in place.
	InvalidateToken func(context.Context, *Record) error
	// ResetCounter runs at most once per recovery command after primary cleanup
	// succeeds. Absent callbacks skip this auxiliary operation.
	ResetCounter func(context.Context, int64)
	// ClearSchedulingBlock optionally removes runtime state after the selected
	// primary clear succeeds; temporary-only recovery can reach it after logged
	// model failures.
	ClearSchedulingBlock func(int64)
	// ManagedUnblocker optionally provides fenced runtime-block cleanup for
	// ClearManagedRefreshError. When nil, managed recovery skips runtime fence
	// checks unless an Admin caller rejects an incompatible RuntimeBlocker.
	ManagedUnblocker ManagedRecoveryUnblocker
}

// RecoveryService retains primary and auxiliary dependencies for health cleanup
// and temporary-status display.
type RecoveryService struct {
	// providerRepo is borrowed during synchronous recovery calls; its successful
	// reads supply usable records, and the application owns its resource lifetime.
	providerRepo RecoveryStore
	options      RecoveryOptions // normalized recovery callbacks
}

// TestRecovery holds the observed Grok OAuth window across a synchronous test.
// The owner decides whether a successful test is authorized to clear it.
// No credentials or response data cross the test boundary.
type TestRecovery struct {
	grokID                            int64
	limitedAt, resetAt, overloadUntil *time.Time
	exhausted                         bool
}

// ProviderRecoveryOptions selects auxiliary work after a provider error
// clear. Administrative resets have no test observation.
type ProviderRecoveryOptions struct {
	// InvalidateToken requests the configured invalidator only when error cleanup
	// succeeds; RecoverProviderState imposes no provider-type filter on this
	// requested operation.
	InvalidateToken bool
	test            *TestRecovery
}

// NewRecoveryService retains the store and replaces missing clock and logger
// callbacks with defaults.
func NewRecoveryService(store RecoveryStore, options RecoveryOptions) *RecoveryService {
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.Warn == nil {
		options.Warn = func(string, ...any) {}
	}
	return &RecoveryService{providerRepo: store, options: options}
}

// ObserveGrok freezes the window before credentials or quota observations can
// change it. A nil receiver means the caller did not request recovery evidence.
func (r *TestRecovery) ObserveGrok(value *Record) {
	if r != nil && value.IsGrokOAuth() {
		*r = TestRecovery{
			grokID: value.ID, limitedAt: clonePointer(value.RateLimitedAt),
			resetAt: clonePointer(value.RateLimitResetAt), overloadUntil: clonePointer(value.OverloadUntil),
		}
	}
}

// KeepGrokLimit prevents a 2xx reply reporting exhausted quota from clearing
// even an unchanged window when the deadline extension was a no-op.
func (r *TestRecovery) KeepGrokLimit() {
	if r != nil {
		r.exhausted = true
	}
}

// resetCounter invokes optional counter cleanup for the selected provider.
// A missing callback skips cleanup; a configured callback receives ctx
// synchronously and owns cancellation handling and diagnostics.
func (s *RecoveryService) resetCounter(ctx context.Context, id int64) {
	if s.options.ResetCounter != nil {
		s.options.ResetCounter(ctx, id)
	}
}

// clearSchedulingBlock invokes optional runtime cleanup for the selected
// provider. A configured callback runs synchronously with no context argument,
// so it needs to return before the recovery command can complete.
func (s *RecoveryService) clearSchedulingBlock(id int64) {
	if s.options.ClearSchedulingBlock != nil {
		s.options.ClearSchedulingBlock(id)
	}
}

// ClearRateLimit clears global windows, Antigravity scopes, model limits and
// temporary pause in that order. Supply a usable service/store. A primary error
// stops subsequent calls after earlier successful production writes may already
// be applied.
//
// After primary cleanup, counter and runtime callbacks run. The core compares
// no credential identity and opens no encompassing transaction; the supplied
// store determines any wider transaction participation across these ID-based
// calls.
func (s *RecoveryService) ClearRateLimit(ctx context.Context, providerID int64) error {
	// Complete primary calls in their fixed order before auxiliary cleanup. A
	// later failure stops the sequence while earlier successful production writes
	// remain observable through subsequent reads.
	if err := s.providerRepo.ClearRateLimit(ctx, providerID); err != nil {
		return err
	}
	return s.clearScopedLimits(ctx, providerID)
}

// clearScopedLimits runs only after the global window was cleared. A failed
// comparison must leave newer scheduling blocks and counters in place.
func (s *RecoveryService) clearScopedLimits(ctx context.Context, providerID int64) error {
	if err := s.providerRepo.ClearAntigravityQuotaScopes(ctx, providerID); err != nil {
		return err
	}
	if err := s.providerRepo.ClearModelRateLimits(ctx, providerID); err != nil {
		return err
	}
	if err := s.providerRepo.ClearTempUnschedulable(ctx, providerID); err != nil {
		return err
	}
	s.resetCounter(ctx, providerID)
	s.clearSchedulingBlock(providerID)
	return nil
}

// RecoverProviderState reads a usable provider and clears its observed error
// and recorded runtime health. Error cleanup comes first, with requested
// optional invalidation afterward; window pointers and retained scoped values
// select full limit cleanup.
//
// A later primary failure returns nil and error after earlier successful
// production writes can remain applied. Invalidation failures are logged and
// can leave auxiliary cleanup incomplete despite primary success flags.
// Counter and runtime cleanup run once when either error or limit state is
// cleared. The manual scheduling switch remains stored unchanged, non-error
// statuses (including disabled) never call ClearError. Grok OAuth tests
// additionally require a matching pre-test window before clearing limits.
func (s *RecoveryService) RecoverProviderState(ctx context.Context, providerID int64, options ProviderRecoveryOptions) (*SuccessfulTestRecovery, error) {
	provider, err := s.providerRepo.GetByID(ctx, providerID)
	if err != nil {
		return nil, err
	}

	result := &SuccessfulTestRecovery{}
	test := options.test
	if test != nil && !test.matches(provider) {
		return result, nil
	}
	// Clear the observed error before optional invalidation and later windows. A
	// later nil recovery result with an error does not roll this earlier
	// successful production call back.
	if provider.Status == StatusError {
		if err := s.providerRepo.ClearError(ctx, providerID); err != nil {
			return nil, err
		}
		result.ClearedError = true
		// Token cleanup is auxiliary after the error clear. Log a failed invalidation
		// and continue window recovery while retaining the completed error-clear flag.
		if options.InvalidateToken && s.options.InvalidateToken != nil {
			if invalidateErr := s.options.InvalidateToken(ctx, provider); invalidateErr != nil {
				s.options.Warn("recover_provider_state_invalidate_token_failed", "provider_id", providerID, "error", invalidateErr)
			}
		}
	}

	if hasRecoverableRuntimeState(provider) {
		if test != nil && provider.IsGrokOAuth() {
			applied, err := s.clearGrokTestLimits(ctx, provider, *test, result.ClearedError)
			if err != nil {
				return nil, err
			}
			if !applied {
				return result, nil
			}
		} else if err := s.ClearRateLimit(ctx, providerID); err != nil {
			return nil, err
		}
		result.ClearedRateLimit = true
	}
	// ClearRateLimit already resets counters and runtime state when it runs;
	// error-only recovery runs those auxiliary callbacks once here instead.
	if result.ClearedError && !result.ClearedRateLimit {
		s.resetCounter(ctx, providerID)
		s.clearSchedulingBlock(providerID)
	}

	return result, nil
}

// matches blocks recovery after the target changed to or from Grok OAuth,
// or if the response itself reported an exhausted window.
func (r TestRecovery) matches(value *Record) bool {
	if !value.IsGrokOAuth() {
		return r.grokID == 0
	}
	return r.grokID > 0 && r.grokID == value.ID && !r.exhausted
}

// clearGrokTestLimits combines the fresh row version (quota writes advance it)
// with the pre-test windows. A newer limit or overload blocks all further
// cleanup, including runtime scheduling changes. Never fall back to an ID clear.
func (s *RecoveryService) clearGrokTestLimits(ctx context.Context, value *Record, observed TestRecovery, clearedError bool) (bool, error) {
	writer, ok := s.providerRepo.(ManagedRecoveryWriter)
	if !ok {
		return false, ErrManagedRecoveryUnavailable
	}
	expected := ManagedRecoveryVersion{
		UsageObservationVersion: UsageObservationVersion{
			CredentialVersion: ObserveCredentialVersion(value),
			RateLimitedAt:     observed.limitedAt,
			RateLimitResetAt:  observed.resetAt,
			OverloadUntil:     observed.overloadUntil,
		},
		ErrorMessage: value.ErrorMessage,
	}
	if clearedError {
		expected.Advance(ManagedRecoveryError)
	}
	applied, err := writer.ApplyManagedRecoveryStep(ctx, ManagedRecoveryRateLimit, expected)
	if err != nil || !applied {
		return false, err
	}
	return true, s.clearScopedLimits(ctx, value.ID)
}

// RecoverProviderAfterSuccessfulTest uses the observation from an authorized,
// successfully delivered probe. Cancellation stops a delayed recovery.
// @project-doc docs/operations/provider_maintenance.md#provider_test_recovery
func (s *RecoveryService) RecoverProviderAfterSuccessfulTest(ctx context.Context, providerID int64, observed TestRecovery) (*SuccessfulTestRecovery, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.RecoverProviderState(ctx, providerID, ProviderRecoveryOptions{test: &observed})
}

// ClearTempUnschedulable clears the primary pause before model cleanup and
// runtime removal. Supply a usable service/store. A primary pause error returns
// immediately after that unsuccessful call.
//
// Model cleanup errors are logged and leave this method's result nil, so
// runtime cleanup still runs after those failures. Earlier successful primary
// storage retains its own outcome. This command skips counter reset; full
// rate-limit recovery owns its separate counter phase. Store implementation
// determines transaction participation across the calls.
func (s *RecoveryService) ClearTempUnschedulable(ctx context.Context, providerID int64) error {
	// Clear the persistent pause before auxiliary work, so a primary failure keeps
	// model and runtime cleanup from running on this command.
	if err := s.providerRepo.ClearTempUnschedulable(ctx, providerID); err != nil {
		return err
	}
	// The primary temporary pause has already cleared here. Model cleanup is
	// auxiliary on this command, so log its failure and still reach runtime-block
	// removal.
	if err := s.providerRepo.ClearModelRateLimits(ctx, providerID); err != nil {
		s.options.Warn("clear_model_rate_limits_on_temp_unsched_reset_failed", "provider_id", providerID, "error", err)
	}
	s.clearSchedulingBlock(providerID)
	return nil
}

// hasRecoverableRuntimeState reports recorded window pointers or scoped Extra
// values selecting full cleanup. Nil records fail; expired pointers still
// qualify, and supported empty collections represent absent recorded scope
// state.
func hasRecoverableRuntimeState(provider *Record) bool {
	if provider == nil {
		return false
	}
	if provider.RateLimitedAt != nil || provider.RateLimitResetAt != nil || provider.OverloadUntil != nil || provider.TempUnschedulableUntil != nil {
		return true
	}
	if len(provider.Extra) == 0 {
		return false
	}
	return hasNonEmptyMapValue(provider.Extra, "model_rate_limits") ||
		hasNonEmptyMapValue(provider.Extra, "antigravity_quota_scopes")
}

// hasNonEmptyMapValue tests one Extra value for recoverable scope presence.
// Missing or nil interfaces fail; map[string]any, map[string]string and []any
// use length, while other present representations select cleanup, including
// unsupported typed-nil values.
func hasNonEmptyMapValue(extra map[string]any, key string) bool {
	raw, ok := extra[key]
	if !ok || raw == nil {
		return false
	}
	switch typed := raw.(type) {
	case map[string]any:
		return len(typed) > 0
	case map[string]string:
		return len(typed) > 0
	case []any:
		return len(typed) > 0
	// An unsupported present representation still selects cleanup, letting
	// malformed retained scope data reach the same removal command used for
	// ordinary recorded collections.
	default:
		return true
	}
}

// GetTempUnschedStatus reconstructs display state directly from a future
// database column. Supply a usable service/store; comparisons use Unix-second
// precision.
//
// A JSON reason replaces the initial state, retaining any nonzero encoded
// deadline even when it differs from the column. Zero inherits the checked
// column deadline, and omitted fields retain Go zero values. Unparseable
// reasons become diagnostic text.
func (s *RecoveryService) GetTempUnschedStatus(ctx context.Context, providerID int64) (*TempUnschedState, error) {
	// Compare the column deadline at Unix-second precision; a deadline within
	// this current second is therefore considered elapsed for status display.
	now := s.options.Now().Unix()

	// Check the column deadline before decoding its reason so retained
	// diagnostics alone cannot reconstruct an elapsed pause.
	provider, err := s.providerRepo.GetByID(ctx, providerID)
	if err != nil {
		return nil, err
	}
	if provider.TempUnschedulableUntil == nil {
		return nil, nil
	}
	if provider.TempUnschedulableUntil.Unix() <= now {
		return nil, nil
	}

	state := &TempUnschedState{
		UntilUnix: provider.TempUnschedulableUntil.Unix(),
	}

	if provider.TempUnschedulableReason != "" {
		var parsed TempUnschedState
		if err := json.Unmarshal([]byte(provider.TempUnschedulableReason), &parsed); err == nil {
			// Fill an omitted or zero reason deadline from the checked column. A nonzero
			// encoded deadline remains authoritative for this returned state, while
			// other omitted fields keep Go zero values.
			if parsed.UntilUnix == 0 {
				parsed.UntilUnix = state.UntilUnix
			}
			state = &parsed
		} else {
			// Retain unparseable stored text with the column deadline so older plain
			// reasons remain displayable through the structured status response.
			state.ErrorMessage = provider.TempUnschedulableReason
		}
	}

	return state, nil
}
