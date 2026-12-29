//go:build integration

package payment_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/payment"
	paymentpostgres "github.com/TokenFlux/TokenRouter/internal/payment/postgres"
)

// recharge_summary_integration_test.go verifies caller-scoped purchase flags and decimal totals in PostgreSQL.

// TestRechargeSummaryUsesCompletionBoundary includes old orders that fulfilled late and more than a page of purchases.
func TestRechargeSummaryUsesCompletionBoundary(t *testing.T) {
	store := paymentpostgres.NewOrderStore(integrationEntClient)
	const owner = 999011
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t.Cleanup(func() {
		_, err := integrationDB.ExecContext(context.Background(), "DELETE FROM payment_orders WHERE user_id=$1", owner)
		require.NoError(t, err)
	})
	_, err := integrationDB.ExecContext(t.Context(), `INSERT INTO payment_orders
 (user_id,amount,pay_amount,expires_at,order_type,status,created_at,paid_at,completed_at,out_trade_no)
 SELECT $1,1.25,0.10,now(),CASE WHEN n=60 THEN 'subscription' ELSE 'balance' END,
 CASE WHEN n=59 THEN 'PAID' ELSE 'COMPLETED' END,
 $2::timestamptz-INTERVAL '10 days',$2::timestamptz-INTERVAL '5 days',
 CASE WHEN n=59 THEN NULL WHEN n=1 THEN $2::timestamptz-INTERVAL '1 second' ELSE $2 END, 'test-summary-'||n
 FROM generate_series(1,60) n`, owner, start)
	require.NoError(t, err)
	summary, err := store.RechargeSummary(t.Context(), owner, start)
	require.NoError(t, err)
	require.Equal(t, payment.RechargeSummary{
		HasRecharged: true, Credited: "71.25", HasSubscribed: true, SubscriptionMonthlyLimitTotal: "0",
	}, summary)
	summary, err = store.RechargeSummary(t.Context(), owner, start.Add(time.Second))
	require.NoError(t, err)
	require.True(t, summary.HasRecharged)
	require.True(t, summary.HasSubscribed)
	require.Equal(t, "0", summary.Credited)
	summary, err = store.RechargeSummary(t.Context(), owner+1, start)
	require.NoError(t, err)
	require.Equal(t, payment.RechargeSummary{Credited: "0", SubscriptionMonthlyLimitTotal: "0"}, summary)
}

// TestSubscriptionPurchaseSummary uses distinct sale prices and quota snapshots.
// Each renewal contributes once even when it buys multiple months or is later refunded.
func TestSubscriptionPurchaseSummary(t *testing.T) {
	store := paymentpostgres.NewOrderStore(integrationEntClient)
	const owner = 999013
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t.Cleanup(func() {
		_, err := integrationDB.ExecContext(context.Background(), "DELETE FROM payment_orders WHERE user_id=$1", owner)
		require.NoError(t, err)
	})
	add := func(name, kind, status, snapshot string, pay int, paid, completed bool, at time.Time) {
		t.Helper()
		_, err := integrationDB.ExecContext(t.Context(), `INSERT INTO payment_orders
 (user_id,amount,pay_amount,expires_at,order_type,status,paid_at,completed_at,out_trade_no,plan_snapshot)
 VALUES ($1,19.99,$2,now(),$3,$4,CASE WHEN $5 THEN $7::timestamptz END,
         CASE WHEN $6 THEN $7::timestamptz END,$8,$9::jsonb)`,
			owner, pay, kind, status, paid, completed, at, "test-subscription-summary-"+name, snapshot)
		require.NoError(t, err)
	}
	check := func(since time.Time, want payment.RechargeSummary) {
		t.Helper()
		got, err := store.RechargeSummary(t.Context(), owner, since)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	const quota = `{"monthly_limit_usd":500}`
	add("unfulfilled", "subscription", "PAID", quota, 1, true, false, start)
	add("cancelled", "subscription", "CANCELLED", quota, 1, true, true, start)
	add("free", "subscription", "COMPLETED", quota, 0, true, true, start)
	add("unpaid", "subscription", "COMPLETED", quota, 1, false, true, start)
	want := payment.RechargeSummary{Credited: "0", SubscriptionMonthlyLimitTotal: "0"}
	check(start, want)

	add("before", "subscription", "COMPLETED", quota, 1, true, true, start.Add(-time.Second))
	want.HasSubscribed = true
	check(start, want)
	add("missing", "subscription", "COMPLETED", `{"daily_limit_usd":10}`, 1, true, true, start)
	add("unlimited", "subscription", "COMPLETED", `{"monthly_limit_usd":0}`, 1, true, true, start)
	add("negative", "subscription", "COMPLETED", `{"monthly_limit_usd":-1}`, 1, true, true, start)
	add("malformed", "subscription", "COMPLETED", `{"monthly_limit_usd":"invalid"}`, 1, true, true, start)
	check(start, want)
	add("exact", "subscription", "COMPLETED", `{"monthly_limit_usd":500.00000001,"validity_days":90}`, 1, true, true, start)
	add("renewal", "subscription", "REFUNDED", `{"monthly_limit_usd":1200.1}`, 2, true, true, start.Add(time.Second))
	want.SubscriptionMonthlyLimitTotal = "1700.10000001"
	check(start, want)
	add("balance", "balance", "COMPLETED", quota, 3, true, true, start)
	want.HasRecharged = true
	want.Credited = "19.99"
	check(start, want)
	check(start, want)
	want.SubscriptionMonthlyLimitTotal = "2200.10000001"
	check(time.Unix(0, 0), want)
}
