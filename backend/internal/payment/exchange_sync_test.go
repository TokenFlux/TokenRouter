package payment

import (
	"context"
	"errors"
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// exchange_sync_test.go tests the scheduler with virtual time, isolated storage
// and a controllable network boundary, including edits made during a fetch.

// rateRepo supplies atomic reads and writes to the real update coordinator.
type rateRepo struct {
	settings.Repository                   // unused storage methods
	mu                  sync.Mutex        // protects persisted snapshots
	values              map[string]string // current raw settings
}

// GetMultiple detaches the current fixture values from the repository.
func (r *rateRepo) GetMultiple(context.Context, []string) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.values), nil
}

// SetMultiple commits one batch under the fixture mutex.
func (r *rateRepo) SetMultiple(_ context.Context, writes map[string]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	maps.Copy(r.values, writes)
	return nil
}

// TestExchangeSyncLifecycle exercises opt-in, periodic refresh, partial failures,
// stale quote rejection, recovery and restart before the next due time.
func TestExchangeSyncLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := settings.New(&rateRepo{values: map[string]string{settings.SettingKeyPaymentEnabled: "true", SettingPaymentExchangeRates: `{"USD":6.66,"JPY":0.045}`}})
		config := NewConfigService(nil, store, nil, nil, ConfigurationRuntime{})
		var calls atomic.Int32
		var feed sync.Mutex
		quotes := map[string]ExchangeQuote{}
		fetchErr := errors.New("offline")
		fetch := func(context.Context, string) (map[string]ExchangeQuote, error) {
			calls.Add(1)
			feed.Lock()
			defer feed.Unlock()
			return maps.Clone(quotes), fetchErr
		}
		worker := NewExchangeRateSync(store, fetch)
		require.NoError(t, worker.Start(t.Context()))
		synctest.Wait()
		time.Sleep(12 * time.Hour)
		require.Zero(t, int(calls.Load()))
		_, err := worker.Sync(t.Context())
		require.Equal(t, "PAYMENT_SYNC_DISABLED", apperror.Reason(err))
		require.NoError(t, config.UpdatePaymentConfig(t.Context(), UpdatePaymentConfigRequest{ExchangeRateAutoCurrencies: []string{"USD", "EUR"}}))
		synctest.Wait()
		require.Equal(t, 1, int(calls.Load()))
		read := func() *PaymentConfig {
			t.Helper()
			raw, err := store.GetMultiple(t.Context(), exchangeRateKeys)
			require.NoError(t, err)
			return readExchangeRates(raw)
		}
		cfg := read()
		require.Equal(t, "unavailable", cfg.ExchangeRateSyncState["USD"].Error)
		require.Equal(t, 6.66, cfg.ExchangeRates["USD"])
		require.NotContains(t, cfg.ExchangeRates, "EUR")
		feed.Lock()
		fetchErr = nil
		today := time.Now().UTC().Format(time.DateOnly)
		quotes["USD"] = ExchangeQuote{Rate: 7.2, Date: today}
		quotes["JPY"] = ExchangeQuote{Rate: 999, Date: today}
		feed.Unlock()
		time.Sleep(6 * time.Hour)
		synctest.Wait()
		require.Equal(t, 2, int(calls.Load()))
		cfg = read()
		require.Equal(t, ExchangeRateSettings{"USD": 7.2, "JPY": 0.045}, cfg.ExchangeRates)
		require.Equal(t, "missing", cfg.ExchangeRateSyncState["EUR"].Error)
		require.Empty(t, cfg.ExchangeRateSyncState["USD"].Error)
		success := cfg.ExchangeRateSyncState["USD"].LastSuccessAt
		feed.Lock()
		quotes["USD"] = ExchangeQuote{Rate: 1, Date: "1990-01-01"}
		quotes["EUR"] = ExchangeQuote{Rate: 8, Date: today}
		feed.Unlock()
		result, err := worker.Sync(t.Context())
		require.NoError(t, err)
		require.Equal(t, "older", result.ExchangeRateSyncState["USD"].Error)
		require.Equal(t, 8.0, result.ExchangeRates["EUR"])
		for _, quote := range []ExchangeQuote{{Rate: 0, Date: today}, {Rate: -1, Date: today}, {Rate: 1e-12, Date: today}, {Rate: 1, Date: "not-a-date"}, {Rate: 1, Date: "2099-12-01"}} {
			feed.Lock()
			quotes["USD"] = quote
			feed.Unlock()
			result, err = worker.Sync(t.Context())
			require.NoError(t, err)
			require.Equal(t, "invalid", result.ExchangeRateSyncState["USD"].Error)
			require.Equal(t, 7.2, result.ExchangeRates["USD"])
		}
		feed.Lock()
		fetchErr = errors.New("offline")
		feed.Unlock()
		time.Sleep(8 * 24 * time.Hour)
		synctest.Wait()
		require.Equal(t, success, read().ExchangeRateSyncState["USD"].LastSuccessAt)
		require.Equal(t, 7.2, read().SubscriptionUSDToCNYRate)
		require.NoError(t, worker.Stop(t.Context()))
		prior := int(calls.Load())
		worker = NewExchangeRateSync(store, fetch)
		require.NoError(t, worker.Start(t.Context()))
		synctest.Wait()
		require.Equal(t, prior, int(calls.Load()))
		time.Sleep(6 * time.Hour)
		synctest.Wait()
		require.Equal(t, prior+1, int(calls.Load()))
		require.NoError(t, worker.Stop(t.Context()))
	})
}

// TestExchangeSyncInFlightEdit prevents an old fetch from overwriting a new
// manual rate, even when multiple callers are waiting on the scheduled round.
func TestExchangeSyncInFlightEdit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := settings.New(&rateRepo{values: map[string]string{settings.SettingKeyPaymentEnabled: "true", SettingExchangeRateAutoCurrencies: `["USD"]`}})
		config := NewConfigService(nil, store, nil, nil, ConfigurationRuntime{})
		calls := 0
		release := make(chan struct{})
		worker := NewExchangeRateSync(store, func(ctx context.Context, base string) (map[string]ExchangeQuote, error) {
			calls++
			select {
			case <-release:
				return map[string]ExchangeQuote{"USD": {Rate: 7, Date: time.Now().UTC().Format(time.DateOnly)}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		require.NoError(t, worker.Start(t.Context()))
		synctest.Wait()
		results := make(chan error, 2)
		for range 2 {
			go func() { _, err := worker.Sync(t.Context()); results <- err }()
		}
		synctest.Wait()
		require.Equal(t, 1, calls)
		require.NoError(t, config.UpdatePaymentConfig(t.Context(), UpdatePaymentConfigRequest{ExchangeRateAutoCurrencies: []string{}, ExchangeRates: ExchangeRateSettings{"USD": 6.66}}))
		close(release)
		for range 2 {
			require.Equal(t, "PAYMENT_SYNC_CONFIG_CHANGED", apperror.Reason(<-results))
		}
		synctest.Wait()
		values, err := store.GetMultiple(t.Context(), exchangeRateKeys)
		require.NoError(t, err)
		require.Equal(t, "6.66", values[SettingSubscriptionUSDToCNYRate])
		require.Equal(t, 1, calls)
		require.NoError(t, worker.Stop(t.Context()))
	})
}

// TestExchangeSyncTimeoutAndStop distinguishes an expired fetch from shutdown.
func TestExchangeSyncTimeoutAndStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := settings.New(&rateRepo{values: map[string]string{settings.SettingKeyPaymentEnabled: "true", SettingExchangeRateAutoCurrencies: `["USD"]`}})
		worker := NewExchangeRateSync(store, func(ctx context.Context, _ string) (map[string]ExchangeQuote, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		require.NoError(t, worker.Start(t.Context()))
		synctest.Wait()
		result, err := worker.Sync(t.Context())
		require.NoError(t, err)
		require.Equal(t, "unavailable", result.ExchangeRateSyncState["USD"].Error)
		time.Sleep(6 * time.Hour)
		synctest.Wait()
		start := time.Now()
		require.NoError(t, worker.Stop(t.Context()))
		require.Equal(t, start, time.Now())
		_, err = worker.Sync(t.Context())
		require.Equal(t, "PAYMENT_SYNC_STOPPED", apperror.Reason(err))
	})
}
