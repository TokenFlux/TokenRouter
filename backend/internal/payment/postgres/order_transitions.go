package postgres

import (
	"context"
	"strconv"
	"time"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	"github.com/TokenFlux/TokenRouter/ent/paymentauditlog"
	"github.com/TokenFlux/TokenRouter/ent/paymentorder"
	"github.com/TokenFlux/TokenRouter/internal/payment"
)

// order_transitions.go applies conditional payment-state updates and claims
// fulfillment using status and timestamp predicates.
// Payment observations and fulfillment owners can update the same order, so
// transitions compare accepted current status and optional timestamp version
// before staging changes. Failure clearing and supplied detail writes occur in
// the same conditional update, and Ent mutation time can invalidate an earlier
// completion observation.
//
// Fulfillment admission records RECHARGING and a claim time for paid/failed or
// stale recharging rows, returning an affected count before grant work begins.
// The core rereads that time for later conditional completion rather than
// retaining a row lock during entitlement delivery. Ordinary audit presence
// checks propagate query errors so callers can distinguish missing history from
// failed reads; financial recovery claims use their transaction-specific methods.

// IsNotFound reports whether Ent classified an order lookup as missing.
func (s *OrderStore) IsNotFound(err error) bool { return dbent.IsNotFound(err) }

// OrderByTradeNumber reads one exact stored merchant number and converts the
// order. Notification processing owns any later legacy numeric lookup, so this
// storage query retains exact number identity.
func (s *OrderStore) OrderByTradeNumber(ctx context.Context, no string) (*payment.Order, error) {
	o, e := s.client.PaymentOrder.Query().Where(paymentorder.OutTradeNo(no)).Only(ctx)
	return OrderFromEntity(o), e
}

// TransitionOrder returns the affected count for the addressed row in an
// accepted From state, optionally matching its UpdatedAt version. It stages
// target status and supplied pointer/nonempty details in one Ent update.
//
// ClearFailure clears old failure time and text before optional replacement
// failure fields are added. Empty trade/invoice strings retain their existing
// columns, while nonnil scalar/time pointers stage their values. Ent supplies
// update time when it was not provided, making later timestamp-conditioned
// claims sensitive to intervening writes. Zero count leaves callers to reread
// competing state; this method does not decide which observed outcome wins.
func (s *OrderStore) TransitionOrder(ctx context.Context, c payment.OrderTransition) (int, error) {
	// Keep status, optional version, and detail changes in one conditional
	// update. A zero match reports lost expected state before any caller chooses
	// recovery from a reread.
	u := s.client.PaymentOrder.Update().Where(paymentorder.IDEQ(c.ID), paymentorder.StatusIn(c.From...)).SetStatus(c.Status)
	if c.Version != nil {
		u.Where(paymentorder.UpdatedAtEQ(*c.Version))
	}
	// Clear prior failure fields before staging replacement pointers. The same
	// transition can reset old diagnostics and still write its chosen new failure
	// time or reason.
	if c.ClearFailure {
		u.ClearFailedAt().ClearFailedReason()
	}
	if c.TradeNo != "" {
		u.SetPaymentTradeNo(c.TradeNo)
	}
	if c.PayAmount != nil {
		u.SetPayAmount(*c.PayAmount)
	}
	if c.PaidAt != nil {
		u.SetPaidAt(*c.PaidAt)
	}
	if c.CompletedAt != nil {
		u.SetCompletedAt(*c.CompletedAt)
	}
	if c.FailedAt != nil {
		u.SetFailedAt(*c.FailedAt)
	}
	if c.FailedReason != nil {
		u.SetFailedReason(*c.FailedReason)
	}
	if c.InvoiceID != "" {
		u.SetPaymentInvoiceID(c.InvoiceID)
	}
	if c.InvoiceURL != "" {
		u.SetPaymentInvoiceURL(c.InvoiceURL)
	}
	if c.InvoicePDF != "" {
		u.SetPaymentInvoicePdfURL(c.InvoicePDF)
	}
	if c.InvoiceStatus != "" {
		u.SetPaymentInvoiceStatus(c.InvoiceStatus)
	}
	return u.Save(ctx)
}

// ClaimFulfillment conditionally writes RECHARGING, the supplied claim time,
// and cleared failure fields for paid, failed, or sufficiently stale
// recharging orders, returning the stored updated_at value via RETURNING so
// callers avoid a second racy read.
func (s *OrderStore) ClaimFulfillment(ctx context.Context, id int64, now, stale time.Time) (time.Time, bool, error) {
	const query = `
		UPDATE payment_orders
		SET status = $1, updated_at = $2, failed_at = NULL, failed_reason = NULL
		WHERE id = $3
		  AND (status IN ($4, $5) OR (status = $1 AND updated_at <= $6))
		RETURNING updated_at
	`
	rows, err := s.client.QueryContext(ctx, query,
		payment.OrderStatusRecharging,
		now,
		id,
		payment.OrderStatusPaid,
		payment.OrderStatusFailed,
		stale,
	)
	if err != nil {
		return time.Time{}, false, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return time.Time{}, false, err
		}
		return time.Time{}, false, nil
	}
	var updatedAt time.Time
	if err := rows.Scan(&updatedAt); err != nil {
		return time.Time{}, false, err
	}
	if err := rows.Err(); err != nil {
		return time.Time{}, false, err
	}
	return updatedAt, true, nil
}

// HasAudit reports whether at least one audit row exists for the order and
// action, returning any Ent count error to the caller instead of treating a
// failed read as absent history.
func (s *OrderStore) HasAudit(ctx context.Context, id int64, action string) (bool, error) {
	count, err := s.client.PaymentAuditLog.Query().Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(id, 10)), paymentauditlog.ActionEQ(action)).Limit(1).Count(ctx)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}
