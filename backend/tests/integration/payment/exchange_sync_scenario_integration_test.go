//go:build integration

package payment_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/payment"
	"github.com/TokenFlux/TokenRouter/internal/settings"
	settingspostgres "github.com/TokenFlux/TokenRouter/internal/settings/postgres"
)

// exchange_sync_scenario_integration_test.go exercises real settings batch failure
// and verifies that a rejected quote publication cannot split checkout and legacy rates.

// TestExchangeRateAtomicPublication rejects the diagnostic row at the SQL boundary,
// then retries the same publication successfully without a schema constraint.
func TestExchangeRateAtomicPublication(t *testing.T) {
	ctx := t.Context()
	store := settings.New(settingspostgres.NewSettingRepository(integrationEntClient))
	initial := map[string]string{
		settings.SettingKeyPaymentEnabled: "true", payment.SettingPaymentBaseCurrency: "CNY",
		payment.SettingPaymentExchangeRates: `{"USD":6.66,"EUR":8}`, payment.SettingSubscriptionUSDToCNYRate: "6.66",
		payment.SettingExchangeRateAutoCurrencies: `["USD"]`,
		payment.SettingExchangeRateSyncState:      fmt.Sprintf(`{"USD":{"source":"manual","last_attempt_at":%q}}`, time.Now().UTC().Format(time.RFC3339)),
	}
	var keys []string
	for key := range initial {
		keys = append(keys, key)
	}
	prior, err := store.GetMultiple(ctx, keys)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, dropErr := integrationDB.Exec(`ALTER TABLE settings DROP CONSTRAINT IF EXISTS reject_fx_publication`)
		require.NoError(t, dropErr)
		for _, key := range keys {
			if _, ok := prior[key]; !ok {
				require.NoError(t, store.Delete(context.Background(), key))
			}
		}
		require.NoError(t, store.SetMultiple(context.Background(), prior))
	})
	require.NoError(t, store.SetMultiple(ctx, initial))
	_, err = integrationDB.ExecContext(ctx, `ALTER TABLE settings ADD CONSTRAINT reject_fx_publication CHECK (key <> 'PAYMENT_EXCHANGE_RATE_SYNC_STATE' OR value NOT LIKE '%frankfurter%')`)
	require.NoError(t, err)
	worker := payment.NewExchangeRateSync(store, func(context.Context, string) (map[string]payment.ExchangeQuote, error) {
		return map[string]payment.ExchangeQuote{"USD": {Rate: 7.25, Date: time.Now().UTC().Format(time.DateOnly)}}, nil
	})
	require.NoError(t, worker.Start(ctx))
	t.Cleanup(func() { require.NoError(t, worker.Stop(context.Background())) })
	_, err = worker.Sync(ctx)
	require.ErrorContains(t, err, "reject_fx_publication")
	unchanged, err := store.GetMultiple(ctx, keys)
	require.NoError(t, err)
	require.Equal(t, initial, unchanged)
	_, err = integrationDB.ExecContext(ctx, `ALTER TABLE settings DROP CONSTRAINT reject_fx_publication`)
	require.NoError(t, err)
	_, err = worker.Sync(ctx)
	require.NoError(t, err)
	updated, err := store.GetMultiple(ctx, keys)
	require.NoError(t, err)
	require.JSONEq(t, `{"USD":7.25,"EUR":8}`, updated[payment.SettingPaymentExchangeRates])
	require.Equal(t, "7.25", updated[payment.SettingSubscriptionUSDToCNYRate])
	require.Contains(t, updated[payment.SettingExchangeRateSyncState], "frankfurter")
}
