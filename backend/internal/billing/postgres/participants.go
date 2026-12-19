package postgres

import (
	"context"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	"github.com/TokenFlux/TokenRouter/internal/billing"
)

// participants.go binds billing entitlement operations to caller-owned Ent
// transactions.
// Payment, promotion and identity flows can change billing entitlements inside
// an Ent transaction they already own. These participants bind balance and
// subscription operations to that transaction client, leaving commit, rollback
// and post-commit publication with the outer use case.
//
// Refund deductions cap the requested amount at positive raw balance, and
// compensation uses the balance-only credit path so restoring previously held
// money does not increase the cumulative recharge total.

// BalanceInTx returns a balance store bound to the non-nil transaction client.
// The caller owns commit, rollback and post-commit effects; a later context
// transaction can still take precedence in BalanceStore methods.
func BalanceInTx(tx *dbent.Tx) *BalanceStore {
	return NewBalanceStore(tx.Client())
}

// SubscriptionsInTx constructs subscription reads, writes and mutation support
// from a non-nil transaction client. Group reads and the supplied clock remain
// injected dependencies, while the caller owns commit, rollback and
// post-commit entitlement effects.
func SubscriptionsInTx(tx *dbent.Tx, groups billing.SubscriptionGroupReader, clock billing.DateRuntime) *billing.SubscriptionService {
	return billing.NewSubscriptionService(groups, NewUserSubscriptionRepository(tx.Client()), SubscriptionMutationsInTx(tx), clock)
}

// DeductRefundBalance returns the amount deducted from positive raw user
// balance through the context-selected client. The caller supplies a
// nonnegative finite amount and owns any transaction; existing nonpositive
// funds yield no deduction.
func (r *BalanceStore) DeductRefundBalance(ctx context.Context, id int64, amount float64) (float64, error) {
	_, deducted, err := DeductAvailableBalance(ctx, clientFromContext(ctx, r.client), id, amount)
	return deducted, err
}

// CompensateRefundBalance restores the previously deducted amount without changing
// the recharge total. It uses the context-selected transaction, whose owner
// commits the restoration together with the refund state.
func (r *BalanceStore) CompensateRefundBalance(ctx context.Context, id int64, amount float64) error {
	return r.AddBalance(ctx, id, amount)
}
