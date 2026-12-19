package payment

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// checkout_draft_test.go checks the price currency retained when checkout
// prepares a subscription order. The fixtures separate channel configuration,
// optional plan labels, and enabled conversion so later order rendering can
// use saved facts after global settings change.

// TestOrderDailyLimitAmountInBaseCurrency_ExcludesFeeForSameCurrency ensures
// legacy same-currency balance orders without a base_amount snapshot deduct
// FeeAmount just like foreign-currency balance orders.
func TestOrderDailyLimitAmountInBaseCurrency_ExcludesFeeForSameCurrency(t *testing.T) {
	got, err := orderDailyLimitAmountInBaseCurrency(&Order{
		OrderType: OrderTypeBalance,
		PayAmount: 103.50,
		FeeAmount: 3.50,
	}, "CNY", nil)
	require.NoError(t, err)
	require.InDelta(t, 100.0, got, 1e-12)
}

// TestBuildCheckoutDraftCapturesSubscriptionPriceCurrency prepares subscriptions
// with explicit and unspecified price labels across single-currency and
// cross-currency settlements. Unlabeled plans record legacy USD when only
// SubscriptionUSDToCNYRate is set and otherwise inherit the configured base currency.
func TestBuildCheckoutDraftCapturesSubscriptionPriceCurrency(t *testing.T) {
	for _, tc := range []struct {
		name          string               // named checkout currency case
		planCurrency  string               // optional plan price label
		baseCurrency  string               // configured pricing base currency
		exchangeRates ExchangeRateSettings // configured pivot exchange rates
		paidCurrency  string               // selected channel currency code
		legacyRate    float64              // legacy CNY per USD rate
		wantSnapshot  string               // saved subscription currency label
		wantDisplay   string               // resolved amount display currency
	}{
		{"explicit price", "USD", "CNY", nil, "CNY", 7, "USD", "USD"},
		{"unlabeled legacy converted price", "", "CNY", nil, "CNY", 7, "USD", "USD"},
		{"unlabeled direct price", "", "CNY", nil, "CNY", 0, "CNY", "CNY"},
		{"unlabeled CNY plan paid in USD", "", "CNY", ExchangeRateSettings{"USD": 7.25}, "USD", 0, "CNY", "CNY"},
		{"non-CNY direct price", "NZD", "CNY", nil, "NZD", 7, "NZD", "NZD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := &billing.SubscriptionPlan{ID: 1, Name: "Plan", Price: 10, Currency: tc.planCurrency, ValidityDays: 30}
			draft := BuildCheckoutDraft(
				CreateOrderRequest{OrderType: OrderTypeSubscription, PaymentType: TypeStripe, Locale: "en"},
				&Buyer{ID: 1}, plan, &PaymentConfig{
					BaseCurrency:             tc.baseCurrency,
					ExchangeRates:            tc.exchangeRates,
					SubscriptionUSDToCNYRate: tc.legacyRate,
				}, 10, 10,
				FeeBreakdown{PayAmount: 70},
				&InstanceSelection{ProviderKey: TypeStripe, Config: map[string]string{"currency": tc.paidCurrency}},
			)
			if got := draft.Order.PlanSnapshot.Currency; got != tc.wantSnapshot {
				t.Fatalf("saved price currency = %q, want %q", got, tc.wantSnapshot)
			}
			if got := PaymentOrderAmountCurrency(&draft.Order); got != tc.wantDisplay {
				t.Fatalf("display currency = %q, want %q", got, tc.wantDisplay)
			}
			if plan.Currency != tc.planCurrency {
				t.Fatal("checkout changed the current plan currency")
			}
		})
	}
}

// TestValidateCheckoutDailyInBaseCurrency combines paid CNY and USD orders
// against a CNY daily purchase ceiling. Snapshot base amounts and fallback FX
// conversions must sum in the base currency rather than adding raw USD to CNY.
func TestValidateCheckoutDailyInBaseCurrency(t *testing.T) {
	rates := ExchangeRateSettings{"USD": 7.25}
	paidOrders := []*Order{
		{
			OrderType:        OrderTypeBalance,
			Amount:           100,
			PayAmount:        100,
			ProviderSnapshot: map[string]any{"currency": "CNY", "base_currency": "CNY", "base_amount": 100.0},
		},
		{
			OrderType:        OrderTypeBalance,
			Amount:           100,
			PayAmount:        13.79,
			ProviderSnapshot: map[string]any{"currency": "USD", "base_currency": "CNY", "base_amount": 100.0},
		},
		{
			OrderType:        OrderTypeSubscription,
			Amount:           10,
			PayAmount:        10,
			ProviderSnapshot: map[string]any{"currency": "USD"},
			PlanSnapshot:     billing.SubscriptionPlanSnapshot{Currency: "USD"},
		},
	}

	// Paid total in CNY is 100 + 100 + (10 * 7.25) = 272.50 CNY.
	require.NoError(t, ValidateCheckoutDailyInBaseCurrency(paidOrders, 25, 300, "CNY", rates))
	err := ValidateCheckoutDailyInBaseCurrency(paidOrders, 30, 300, "CNY", rates)
	require.Error(t, err)
	appErr := apperror.FromError(err)
	require.Equal(t, "DAILY_LIMIT_EXCEEDED", appErr.Reason)
	require.Equal(t, "27.50", appErr.Metadata["remaining"])

	// Historical foreign orders without a matching base_amount snapshot fail closed
	// when their conversion rate is missing rather than adding raw USD to CNY.
	missingErr := ValidateCheckoutDailyInBaseCurrency(paidOrders, 10, 500, "CNY", ExchangeRateSettings{})
	require.Error(t, missingErr)
	require.Equal(t, CodePaymentCurrencyRateMissing, apperror.Reason(missingErr))
}
