package payment

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// exchange_rates_test.go covers source transitions at the settings boundary,
// including stale editor values and existing legacy configurations.

// TestAutomaticCurrencyPolicy verifies that only a saved same-pair rate can
// seed an automatic row. Removing the row clears its diagnostics and legacy mirror.
func TestAutomaticCurrencyPolicy(t *testing.T) {
	values := map[string]string{SettingPaymentExchangeRates: `{"USD":6.66,"JPY":0.04}`, SettingSubscriptionUSDToCNYRate: "6.66"}
	cfg := readExchangeRates(values)
	require.Empty(t, cfg.ExchangeRateAutoCurrencies)
	write := func(req UpdatePaymentConfigRequest) *PaymentConfig {
		t.Helper()
		writes, err := PreparePaymentConfigWithCurrent(req, values)
		require.NoError(t, err)
		maps.Copy(values, writes)
		return readExchangeRates(values)
	}
	cfg = write(UpdatePaymentConfigRequest{ExchangeRateAutoCurrencies: []string{"usd", "eur"}, ExchangeRates: ExchangeRateSettings{"USD": 999, "EUR": 10, "JPY": 0.05}})
	require.Equal(t, []string{"EUR", "USD"}, cfg.ExchangeRateAutoCurrencies)
	require.Equal(t, ExchangeRateSettings{"USD": 6.66, "JPY": 0.05}, cfg.ExchangeRates)
	require.Equal(t, "manual", cfg.ExchangeRateSyncState["USD"].Source)
	require.Equal(t, "pending", cfg.ExchangeRateSyncState["EUR"].Source)
	body, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(body), "exchange_rate_auto_currencies")
	require.NotContains(t, string(body), "exchange_rate_sync_state")
	values[SettingPaymentExchangeRates] = `{"USD":7.12345678,"JPY":0.05}`
	cfg = write(UpdatePaymentConfigRequest{ExchangeRates: ExchangeRateSettings{"USD": 6.66, "JPY": 0.041}})
	require.Equal(t, 7.12345678, cfg.ExchangeRates["USD"])
	require.Equal(t, 7.12345678, cfg.SubscriptionUSDToCNYRate)
	legacy := 5.3
	cfg = write(UpdatePaymentConfigRequest{SubscriptionUSDToCNYRate: &legacy})
	require.Equal(t, 7.12345678, cfg.SubscriptionUSDToCNYRate)
	cfg = write(UpdatePaymentConfigRequest{ExchangeRateAutoCurrencies: []string{}, ExchangeRates: ExchangeRateSettings{"USD": 6.5}})
	require.Empty(t, cfg.ExchangeRateSyncState)
	require.Equal(t, 6.5, cfg.SubscriptionUSDToCNYRate)
	write(UpdatePaymentConfigRequest{ExchangeRateAutoCurrencies: []string{"USD"}})
	eur := "eur"
	cfg = write(UpdatePaymentConfigRequest{BaseCurrency: &eur, ExchangeRateAutoCurrencies: []string{"USD"}})
	require.Equal(t, "pending", cfg.ExchangeRateSyncState["USD"].Source)
	require.Empty(t, cfg.ExchangeRates)
	require.Zero(t, cfg.SubscriptionUSDToCNYRate)
	cfg = write(UpdatePaymentConfigRequest{ExchangeRateAutoCurrencies: []string{}, ExchangeRates: ExchangeRateSettings{}})
	require.Empty(t, cfg.ExchangeRateSyncState)
	require.Empty(t, cfg.ExchangeRates)
}

// TestAutomaticCurrenciesParticipant checks normalized keys, partial updates and legacy fallback.
func TestAutomaticCurrenciesParticipant(t *testing.T) {
	participant := SettingsParticipant(nil)
	current := map[string]string{SettingSubscriptionUSDToCNYRate: "7.25"}
	for _, input := range []string{`["usd"," USD "]`, `["CNY"]`, `[""]`, `["US"]`} {
		_, err := participant.Prepare(t.Context(), settings.Fields{"payment_exchange_rate_auto_currencies": json.RawMessage(input)}, current)
		require.Equal(t, "INVALID_PAYMENT_EXCHANGE_RATES", apperror.Reason(err))
	}
	change, err := participant.Prepare(t.Context(), settings.Fields{"payment_exchange_rate_auto_currencies": json.RawMessage(`["usd"]`)}, current)
	require.NoError(t, err)
	require.JSONEq(t, `["USD"]`, change.Values[SettingExchangeRateAutoCurrencies])
	require.JSONEq(t, `{"USD":7.25}`, change.Values[SettingPaymentExchangeRates])
	maps.Copy(current, change.Values)
	change, err = participant.Prepare(t.Context(), settings.Fields{"payment_daily_limit": json.RawMessage(`15`)}, current)
	require.NoError(t, err)
	require.Equal(t, map[string]string{SettingDailyRechargeLimit: "15.00"}, change.Values)
}
