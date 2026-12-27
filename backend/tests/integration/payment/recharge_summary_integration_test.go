//go:build integration

package payment_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	paymentpostgres "github.com/TokenFlux/TokenRouter/internal/payment/postgres"
)

// recharge_summary_integration_test.go verifies caller-only balance aggregates against real decimal payment amounts.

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
	paid, total, err := store.RechargeSummary(t.Context(), owner, start)
	require.NoError(t, err)
	require.True(t, paid)
	require.Equal(t, "71.25", total)
	paid, total, err = store.RechargeSummary(t.Context(), owner, start.Add(time.Second))
	require.NoError(t, err)
	require.True(t, paid)
	require.Equal(t, "0", total)
	paid, total, err = store.RechargeSummary(t.Context(), owner+1, start)
	require.NoError(t, err)
	require.False(t, paid)
	require.Equal(t, "0", total)
}
