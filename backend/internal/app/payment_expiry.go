package app

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/TokenFlux/TokenRouter/internal/infra/lease"
	"github.com/TokenFlux/TokenRouter/internal/payment"
)

// payment_expiry.go binds scheduled order maintenance to singleton leasing and
// phase-specific diagnostics. Payment maintenance reconciles pending,
// processing, and fulfillment work before expiring old orders through
// OrderLifecycle. Assembly supplies a one-minute runner and singleton lease
// identity, while step-specific diagnostics report positive work counts and the
// error severity chosen for each phase.

// providePaymentExpiry constructs one-minute order maintenance using the
// assembled order lifecycle. A generated owner identifies lease attempts; the
// Redis leader capability and optional SQL advisory callback are supplied to
// the common singleton helper before each cycle.
func providePaymentExpiry(runtime *payment.Runtime, cache lease.LeaderLocker, db *sql.DB) *payment.OrderExpiry {
	owner := uuid.NewString()
	opts := singletonLeaseOptions(cache, db)
	runner := payment.NewOrderExpiry(runtime.OrderLifecycle, time.Minute, payment.ExpiryRuntime{Acquire: func(ctx context.Context) (func(), bool) {
		return lease.AcquireSingletonLease(ctx, payment.OrderExpiryLeaderKey, owner, payment.OrderExpiryLeaderTTL, opts)
	}, Observe: observePaymentExpiryRuntime})
	return runner
}

// observePaymentExpiryRuntime reports recognized maintenance steps and their
// outcome. Errors suppress count reporting, nonpositive successful counts
// produce no log, and unrecognized step names are ignored by both diagnostic
// switches.
func observePaymentExpiryRuntime(step string, count int, err error) {
	if err != nil {
		switch step {
		case "pending":
			slog.Warn("[PaymentOrderExpiry] failed to reconcile pending payment orders", "error", err)
		case "processing":
			slog.Warn("[PaymentOrderExpiry] failed to reconcile processing payment orders", "error", err)
		case "fulfillment":
			slog.Warn("[PaymentOrderExpiry] failed to reconcile paid order fulfillment", "error", err)
		case "expire":
			slog.Error("[PaymentOrderExpiry] failed to expire orders", "error", err)
		}
		return
	}
	if count <= 0 {
		return
	}
	switch step {
	case "pending":
		slog.Info("[PaymentOrderExpiry] reconciled paid orders", "count", count)
	case "processing":
		slog.Info("[PaymentOrderExpiry] reconciled paid processing orders", "count", count)
	case "fulfillment":
		slog.Info("[PaymentOrderExpiry] reconciled paid order fulfillment", "count", count)
	case "expire":
		slog.Info("[PaymentOrderExpiry] expired timed-out orders", "count", count)
	}
}
