package payment_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/payment"
)

// orderLifecycleAuditStoreStub overrides HasAudit and TouchPending for
// audit-error handling tests.
type orderLifecycleAuditStoreStub struct {
	payment.FulfillmentStore
	hasAuditErr error // injected audit lookup error
	touchCalls  int   // recorded TouchPending calls
}

// HasAudit returns the configured error for any audit lookup.
func (s *orderLifecycleAuditStoreStub) HasAudit(context.Context, int64, string) (bool, error) {
	return false, s.hasAuditErr
}

// TouchPending counts cooldown timestamp refreshes and succeeds.
func (s *orderLifecycleAuditStoreStub) TouchPending(context.Context, int64, time.Time) error {
	s.touchCalls++
	return nil
}

// TestOrderLifecycleHasAuditErrors verifies that audit lookup failures are logged,
// defer timed-out order retries, and avoid emitting duplicate cancel-failure or
// stale-processing audits while still refreshing pending timestamps.
func TestOrderLifecycleHasAuditErrors(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	store := &orderLifecycleAuditStoreStub{hasAuditErr: errors.New("audit query failed")}
	var logged []string
	auditWrites := 0
	core := payment.NewFulfillment(store, nil, nil, nil, nil, payment.FulfillmentRuntime{
		Now:   func() time.Time { return now },
		Log:   func(level, msg string, _ ...any) { logged = append(logged, level+":"+msg) },
		Audit: func(context.Context, int64, string, string, map[string]any) { auditWrites++ },
	})
	lifecycle := payment.NewOrderLifecycle(core, nil, nil)
	order := &payment.Order{ID: 77, UpdatedAt: now.Add(-48 * time.Hour)}

	require.False(t, lifecycle.ShouldRetryTimedOutOrder(t.Context(), order, now))
	lifecycle.RecordPaymentCancelFailure(t.Context(), order, nil, "ref", errors.New("cancel failed"), nil)
	lifecycle.MaybeAuditStaleProcessingOrder(t.Context(), order, now, payment.ProviderStatusProcessing)

	require.Zero(t, auditWrites)
	require.Equal(t, 1, store.touchCalls)
	require.Equal(t, []string{
		"warn:check timed-out order retry audit failed",
		"warn:check payment cancellation failure audit failed",
		"warn:check stale processing order audit failed",
	}, logged)
}
