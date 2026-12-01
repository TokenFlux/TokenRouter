package payment

import (
	"math"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/pkg/locale"
)

// checkout_draft.go builds order snapshots and validates pending-count and
// daily-purchase limits before persistence.
// Checkout stores the credited or plan Amount separately from gateway
// PayAmount and the pricing-currency principal used by purchase-limit checks.
// Draft construction records buyer, provider, pricing-to-settlement currency
// conversion, display, billing, and optional plan facts before the local order
// transaction allocates persistent identifiers.
//
// Plan snapshots retain resolved pricing currency, duration, and quota terms
// that later fulfillment reads, and the returned order clone detaches the
// recognized mutable values before persistence. Daily-limit validation
// normalizes both historical paid orders and the incoming principal into the
// configured base currency through snapshot base amounts or current exchange
// rates. Pending-order validation applies its configured or default count
// ceiling, while timeout normalization supplies the expiration duration for
// the store.

// BuildCheckoutDraft returns the order snapshots and persistence limits
// prepared for checkout. Supply the buyer and configuration; amount is the
// entitlement or plan amount, limitAmount is the purchase principal in its
// pricing currency, and fee supplies the gateway payment breakdown.
//
// Provider identity, pricing/settlement currency audit facts, and display
// locale/subject are recorded together with optional billing details. A plan
// contributes its display fields, resolved pricing currency, converted day
// duration, and quota pointers. Order.Clone detaches recognized mutable
// snapshot shapes and quota pointers before the value is returned.
func BuildCheckoutDraft(req CreateOrderRequest, user *Buyer, plan *SubscriptionPlan, cfg *PaymentConfig, amount, limitAmount float64, fee FeeBreakdown, sel *InstanceSelection) CheckoutDraft {
	order := Order{
		UserID:           req.UserID,
		UserEmail:        user.Email,
		UserName:         user.Username,
		UserNotes:        NilIfEmpty(user.Notes),
		Amount:           amount,
		PayAmount:        fee.PayAmount,
		FeeRate:          fee.FeeRate,
		FeeFixed:         fee.FixedFee,
		FeeRateAmount:    fee.FeeRateAmount,
		FeeAmount:        fee.FeeAmount,
		PaymentType:      req.PaymentType,
		OrderType:        req.OrderType,
		ClientIP:         req.ClientIP,
		SrcHost:          req.SrcHost,
		SrcURL:           NilIfEmpty(req.SrcURL),
		ProviderSnapshot: BuildPaymentOrderProviderSnapshot(sel, req),
		BillingSnapshot:  BillingInfoSnapshot(req.BillingInfo),
	}
	if order.ProviderSnapshot == nil {
		order.ProviderSnapshot = map[string]any{}
	}
	baseCurrency := cfg.EffectiveBaseCurrency()
	exchangeRates := cfg.EffectiveExchangeRates()
	pricingCurrency, pricingErr := ResolveOrderPricingCurrency(req.OrderType, plan, cfg)
	// Invalid plan currency codes fall back to baseCurrency during standalone draft
	// construction; CreateOrder separately validates and rejects malformed codes first.
	if pricingErr != nil {
		pricingCurrency = baseCurrency
	}
	settlementCurrency := DefaultPaymentCurrency
	if sel != nil {
		settlementCurrency = ProviderConfigCurrency(sel.ProviderKey, sel.Config)
	}
	order.ProviderSnapshot["pricing_currency"] = pricingCurrency
	order.ProviderSnapshot["pricing_amount"] = limitAmount
	if settlementBase, appliedRate, convErr := ConvertCurrencyAmount(limitAmount, pricingCurrency, settlementCurrency, baseCurrency, exchangeRates); convErr == nil {
		order.ProviderSnapshot["settlement_base_amount"] = settlementBase
		order.ProviderSnapshot["exchange_rate"] = appliedRate
	}
	baseAmount := limitAmount
	if pricingCurrency != baseCurrency {
		if convertedBase, _, baseErr := ConvertCurrencyAmount(limitAmount, pricingCurrency, baseCurrency, baseCurrency, exchangeRates); baseErr == nil {
			baseAmount = convertedBase
		}
	}
	order.ProviderSnapshot["base_currency"] = baseCurrency
	order.ProviderSnapshot["base_amount"] = baseAmount

	order.ProviderSnapshot["display_locale"] = locale.Negotiate(req.Locale, locale.Default())
	order.ProviderSnapshot["display_subject"] = PaymentSubject(plan, limitAmount, cfg, sel, req.Locale)
	if sel != nil {
		order.ProviderInstanceID = NilIfEmpty(strings.TrimSpace(sel.InstanceID))
		order.ProviderKey = NilIfEmpty(strings.TrimSpace(sel.ProviderKey))
	}
	// Record the sale terms used for this order before later plan edits. Always
	// persist the resolved pricing currency so display and refund consumers retain
	// the exact plan unit even when the settlement channel uses another currency.
	if plan != nil {
		id := plan.ID
		order.PlanID = &id
		order.PlanSnapshot = billing.SubscriptionPlanSnapshot{
			Locale:          locale.Negotiate(req.Locale, locale.Default()),
			ProductName:     plan.ProductName,
			Name:            plan.Name,
			Price:           plan.Price,
			Currency:        pricingCurrency,
			ValidityDays:    billing.ComputeValidityDays(plan.ValidityDays, plan.ValidityUnit),
			DailyLimitUSD:   plan.DailyLimitUSD,
			WeeklyLimitUSD:  plan.WeeklyLimitUSD,
			MonthlyLimitUSD: plan.MonthlyLimitUSD,
		}
	}
	timeout := ConfigDefaultOrderTimeoutMin
	if cfg != nil && cfg.OrderTimeoutMin > 0 {
		timeout = cfg.OrderTimeoutMin
	}
	var maxPending int
	var dailyLimit float64
	if cfg != nil {
		maxPending = cfg.MaxPendingOrders
		dailyLimit = cfg.DailyLimit
	}
	// Clone recognized mutable order data before publishing the draft so plan
	// quota pointers and assembled snapshot maps are detached from their input
	// objects.
	return CheckoutDraft{
		Order:          *order.Clone(),
		MaxPending:     maxPending,
		DailyLimit:     dailyLimit,
		LimitAmount:    baseAmount,
		BaseCurrency:   baseCurrency,
		ExchangeRates:  exchangeRates,
		TimeoutMinutes: timeout,
	}
}

// ResolveOrderPricingCurrency determines the three-letter ISO currency in which
// an order's input principal or plan price is denominated. Balance orders use
// cfg.EffectiveBaseCurrency(); subscription orders prefer plan.Currency, honor
// legacy unlabeled USD conversion when applicable, and otherwise inherit the
// configured base currency.
func ResolveOrderPricingCurrency(orderType string, plan *SubscriptionPlan, cfg *PaymentConfig) (string, error) {
	if orderType == OrderTypeSubscription && plan != nil {
		if raw := strings.TrimSpace(plan.Currency); raw != "" {
			return NormalizePaymentCurrency(raw)
		}
		if cfg.UsesLegacyImplicitUSDPlanCurrency() {
			return "USD", nil
		}
	}
	return cfg.EffectiveBaseCurrency(), nil
}

// ValidateCheckoutPending rejects a pending/provider-processing count at or
// above the effective ceiling. A nonpositive ceiling selects
// ConfigDefaultMaxPendingOrders, and the error metadata reports that effective
// maximum to the checkout caller.
func ValidateCheckoutPending(count, max int) error {
	if max <= 0 {
		max = ConfigDefaultMaxPendingOrders
	}
	if count >= max {
		return apperror.TooManyRequests("TOO_MANY_PENDING", "too_many_pending").WithMetadata(map[string]string{"max": strconv.Itoa(max)})
	}
	return nil
}

// ValidateCheckoutDaily compares the supplied purchase amount with prior paid
// purchase values and the ceiling. Supply nonnil order entries; CreateCheckout
// invokes this check when its daily ceiling is positive.
//
// Balance history contributes PayAmount, including fees, while other order
// types contribute Amount. The current amount comes from
// CheckoutDraft.LimitAmount, so balance credit multipliers and subscription
// gateway conversion do not replace that current principal here. The
// comparison uses the unrounded floating total; exceeding the ceiling returns
// remaining allowance clamped at zero and formatted to two decimals.
func ValidateCheckoutDaily(orders []*Order, amount, limit float64) error {
	return ValidateCheckoutDailyInBaseCurrency(orders, amount, limit, DefaultPaymentCurrency, nil)
}

// ValidateCheckoutDailyInBaseCurrency compares the current base-currency
// purchase amount against today's paid orders normalized into baseCurrency.
// Orders carrying a matching recorded base_amount snapshot use that immutable
// value; older or rebased rows convert their order or gateway amount through
// rates and fail closed with CodePaymentCurrencyRateMissing when a foreign
// currency lacks a positive conversion rate.
func ValidateCheckoutDailyInBaseCurrency(orders []*Order, amount, limit float64, baseCurrency string, rates ExchangeRateSettings) error {
	base, err := NormalizePaymentCurrency(baseCurrency)
	if err != nil {
		base = DefaultPaymentCurrency
	}
	var used float64
	for _, o := range orders {
		contrib, contribErr := orderDailyLimitAmountInBaseCurrency(o, base, rates)
		if contribErr != nil {
			return contribErr
		}
		used += contrib
	}
	if used+amount > limit {
		// Format the remaining allowance at the base currency's precision while comparing unrounded totals.
		remaining := math.Max(0, limit-used)
		return apperror.TooManyRequests("DAILY_LIMIT_EXCEEDED", "daily_limit_exceeded").
			WithMetadata(map[string]string{"remaining": FormatAmountForCurrency(remaining, base)})
	}
	return nil
}

// orderDailyLimitAmountInBaseCurrency extracts one paid order's contribution in
// normalized base currency, preferring recorded snapshot values before
// converting legacy or rebased order amounts through rates. When a foreign
// order has no matching base_amount snapshot and cannot be converted, it
// returns CodePaymentCurrencyRateMissing rather than summing mismatched units.
func orderDailyLimitAmountInBaseCurrency(o *Order, base string, rates ExchangeRateSettings) (float64, error) {
	if o == nil {
		return 0, nil
	}
	if o.ProviderSnapshot != nil && strings.EqualFold(PsSnapshotStringValue(o.ProviderSnapshot["base_currency"]), base) {
		if snapAmt, ok := snapshotFloatValue(o.ProviderSnapshot["base_amount"]); ok && snapAmt >= 0 {
			return snapAmt, nil
		}
	}
	if o.OrderType == OrderTypeBalance {
		orderCcy := PaymentOrderCurrency(o)
		if orderCcy == "" || strings.EqualFold(orderCcy, base) {
			return o.PayAmount, nil
		}
		principal := math.Max(0, o.PayAmount-o.FeeAmount)
		converted, _, err := ConvertCurrencyAmount(principal, orderCcy, base, base, rates)
		if err != nil {
			return 0, apperror.BadRequest(CodePaymentCurrencyRateMissing, "exchange rate is not configured for daily limit evaluation").
				WithMetadata(map[string]string{
					"from_currency": orderCcy,
					"to_currency":   base,
					"base_currency": base,
				})
		}
		return converted, nil
	}
	planCcy := PaymentOrderAmountCurrency(o)
	if planCcy == "" || strings.EqualFold(planCcy, base) {
		return o.Amount, nil
	}
	converted, _, err := ConvertCurrencyAmount(o.Amount, planCcy, base, base, rates)
	if err != nil {
		return 0, apperror.BadRequest(CodePaymentCurrencyRateMissing, "exchange rate is not configured for daily limit evaluation").
			WithMetadata(map[string]string{
				"from_currency": planCcy,
				"to_currency":   base,
				"base_currency": base,
			})
	}
	return converted, nil
}

// snapshotFloatValue parses numeric or decimal-string snapshot values into a
// finite float64. Absent, unparseable, NaN, or infinite values return false so
// callers fall back to order-level currency conversion.
func snapshotFloatValue(v any) (float64, bool) {
	var parsed float64
	switch typed := v.(type) {
	case float64:
		parsed = typed
	case float32:
		parsed = float64(typed)
	case int:
		parsed = float64(typed)
	case int64:
		parsed = float64(typed)
	case string:
		n, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return 0, false
		}
		parsed = n
	default:
		return 0, false
	}
	if math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return 0, false
	}
	return parsed, true
}

// RefundStringValue returns the pointed-to string, or empty text for nil.
func RefundStringValue(v *string) string { return refundStringValue(v) }
