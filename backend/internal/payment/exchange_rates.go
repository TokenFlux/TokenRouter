package payment

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// exchange_rates.go reconciles manual edits with server-owned quotes. Both
// settings entry points publish the same effective table consumed by checkout.

const (
	// Exchange-rate policy and diagnostics are private to administrators.
	SettingExchangeRateAutoCurrencies = "PAYMENT_EXCHANGE_RATE_AUTO_CURRENCIES"
	SettingExchangeRateSyncState      = "PAYMENT_EXCHANGE_RATE_SYNC_STATE"
)

// exchangeRateKeys form one consistent read for scheduling and publication.
var exchangeRateKeys = []string{
	settings.SettingKeyPaymentEnabled, SettingPaymentBaseCurrency, SettingPaymentExchangeRates,
	SettingSubscriptionUSDToCNYRate, SettingExchangeRateAutoCurrencies, SettingExchangeRateSyncState,
}

// ExchangeRateStatus distinguishes the age of a quote from the last successful check.
// Error is a stable category, never an upstream payload or transport message.
type ExchangeRateStatus struct {
	Source        string    `json:"source"`                   // pending, manual fallback, or frankfurter
	QuoteDate     string    `json:"quote_date,omitempty"`     // provider calendar day
	LastAttemptAt time.Time `json:"last_attempt_at,omitzero"` // last completed attempt
	LastSuccessAt time.Time `json:"last_success_at,omitzero"` // last accepted response
	Error         string    `json:"error,omitempty"`          // failure category
}

// readExchangeRates keeps a missing table distinct from an explicitly empty one.
func readExchangeRates(values map[string]string) *PaymentConfig {
	base, err := NormalizePaymentCurrency(values[SettingPaymentBaseCurrency])
	if err != nil {
		base = DefaultPaymentCurrency
	}
	cfg := &PaymentConfig{
		Enabled:                  values[settings.SettingKeyPaymentEnabled] == "true",
		BaseCurrency:             base,
		SubscriptionUSDToCNYRate: NormalizeSubscriptionUSDToCNYRate(ConfigPcParseFloat(values[SettingSubscriptionUSDToCNYRate], 0)),
		ExchangeRateSyncState:    make(map[string]ExchangeRateStatus),
	}
	if raw := strings.TrimSpace(values[SettingPaymentExchangeRates]); raw != "" {
		cfg.ExchangeRates = ConfigParseExchangeRateSettings(raw, base)
	}
	var codes []string
	if json.Unmarshal([]byte(values[SettingExchangeRateAutoCurrencies]), &codes) != nil {
		codes = nil
	}
	cfg.ExchangeRateAutoCurrencies, err = normalizeAutoCurrencies(codes, base)
	if err != nil {
		cfg.ExchangeRateAutoCurrencies = []string{}
	}
	var state map[string]ExchangeRateStatus
	if json.Unmarshal([]byte(values[SettingExchangeRateSyncState]), &state) != nil {
		state = nil
	}
	for _, code := range cfg.ExchangeRateAutoCurrencies {
		status := state[code]
		if status.Source == "" {
			status.Source = fallbackSource(cfg.ExchangeRates[code])
		}
		cfg.ExchangeRateSyncState[code] = status
	}
	return cfg
}

// normalizeAutoCurrencies rejects duplicate, empty and self-referential subscriptions.
func normalizeAutoCurrencies(codes []string, base string) ([]string, error) {
	result := make([]string, 0, len(codes))
	seen := make(map[string]bool, len(codes))
	for _, raw := range codes {
		code, err := NormalizePaymentCurrency(raw)
		if err != nil || strings.TrimSpace(raw) == "" || code == base || seen[code] {
			return nil, apperror.BadRequest("INVALID_PAYMENT_EXCHANGE_RATES", "automatic currencies must be distinct foreign currency codes")
		}
		seen[code] = true
		result = append(result, code)
	}
	slices.Sort(result)
	return result, nil
}

// fallbackSource labels the stored value until the first network quote arrives.
func fallbackSource(rate float64) string {
	if rate > 0 {
		return "manual"
	}
	return "pending"
}

// prepareExchangeRates never trusts a draft value for an automatic currency,
// including on manual-to-auto transitions. A new base invalidates every fallback.
// @project-doc docs/domains/payments_and_entitlements.md#automatic_exchange_rates
func prepareExchangeRates(req UpdatePaymentConfigRequest, current, writes map[string]string, base string) error {
	if req.BaseCurrency == nil && req.ExchangeRates == nil && req.ExchangeRateAutoCurrencies == nil && req.SubscriptionUSDToCNYRate == nil {
		return nil
	}
	prev := readExchangeRates(current)
	changedBase := base != prev.BaseCurrency
	auto := prev.ExchangeRateAutoCurrencies
	saved := prev.EffectiveExchangeRates()
	if changedBase {
		auto = []string{}
		saved = ExchangeRateSettings{}
	}
	if req.ExchangeRateAutoCurrencies != nil {
		var err error
		auto, err = normalizeAutoCurrencies(req.ExchangeRateAutoCurrencies, base)
		if err != nil {
			return err
		}
	}
	if changedBase || !slices.Equal(auto, prev.ExchangeRateAutoCurrencies) {
		state := make(map[string]ExchangeRateStatus, len(auto))
		for _, code := range auto {
			status, ok := prev.ExchangeRateSyncState[code]
			if changedBase || !ok {
				status = ExchangeRateStatus{Source: fallbackSource(saved[code])}
			}
			state[code] = status
		}
		encoded, err := json.Marshal(state)
		if err != nil {
			return err
		}
		writes[SettingExchangeRateSyncState] = string(encoded)
		codes, err := json.Marshal(auto)
		if err != nil {
			return err
		}
		writes[SettingExchangeRateAutoCurrencies] = string(codes)
	}
	rates := saved
	if req.ExchangeRates != nil {
		rates = normalizeExchangeRates(req.ExchangeRates, base)
		for _, code := range auto {
			delete(rates, code)
			if saved[code] > 0 {
				rates[code] = saved[code]
			}
		}
	} else if req.SubscriptionUSDToCNYRate != nil && base == DefaultPaymentCurrency && !slices.Contains(auto, "USD") {
		if prev.ExchangeRates == nil && len(auto) == 0 && !changedBase {
			writes[SettingSubscriptionUSDToCNYRate] = ConfigFormatPositiveFloatExact(req.SubscriptionUSDToCNYRate)
			return nil
		}
		rates["USD"] = *req.SubscriptionUSDToCNYRate
	}
	if req.ExchangeRates != nil || changedBase || len(auto) > 0 || req.SubscriptionUSDToCNYRate != nil {
		writeExchangeRates(writes, base, rates)
	}
	return nil
}

// writeExchangeRates keeps rollback readers aligned with the same rounded pivot table.
func writeExchangeRates(writes map[string]string, base string, rates ExchangeRateSettings) {
	raw := ConfigFormatExchangeRateSettings(rates, base)
	writes[SettingPaymentExchangeRates] = raw
	var usd float64
	if base == DefaultPaymentCurrency {
		usd = roundExchangeRate(rates["USD"])
	}
	writes[SettingSubscriptionUSDToCNYRate] = ConfigFormatPositiveFloatExact(&usd)
}
