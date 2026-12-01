package billing

import (
	"fmt"
	"math"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// plan_validation.go validates plan terms and normalizes group, currency and
// validity inputs.
// Plan creation checks required sale terms, while patches validate
// only the fields they request. Nullable quota and comparison-price
// patches can therefore clear a value or write zero without making
// omitted fields fail creation-style requirements. Price checks enforce
// finiteness and PlanPriceCeiling, while quota and group-rate checks
// apply their stated comparisons directly.
//
// Group normalization first determines the selected positive identities
// and their supplied order, then keeps rates that apply to that
// selection. A bad rate for an unselected group is discarded before
// rate validation, whereas an applicable nonpositive rate is rejected.
// Duration conversion uses fixed seven- and thirty-day units; currency
// normalization keeps an empty unspecified value for callers to
// interpret in their own checkout or display context.

// Plan price bounds limit stored subscription amounts to values that remain
// exact in float64 at three-decimal currency scale and fit DECIMAL(22,4).
const (
	// PlanPriceCeiling is the exclusive upper bound for plan prices and optional
	// comparison prices validated before storage or checkout.
	PlanPriceCeiling = 1e12
)

// ComputeValidityDays converts exact week/weeks and month/months
// unit names to seven- and thirty-day durations. Other unit text
// returns days unchanged, including different casing or whitespace;
// callers validate the count and accepted units separately from this
// unchecked integer arithmetic.
func ComputeValidityDays(days int, unit string) int {
	switch unit {
	case "week", "weeks":
		// Week duration uses seven issued days per configured unit.
		return days * 7
	case "month", "months":
		// Month duration uses thirty issued days per configured unit.
		return days * 30
	default:
		return days
	}
}

// ValidatePlanQuotas rejects a negative supplied quota in daily,
// weekly, then monthly order. Nil pointers and zero are accepted
// for unlimited windows; comparisons are used directly, with no
// separate check rejecting NaN or positive infinity.
func ValidatePlanQuotas(daily, weekly, monthly *float64) error {
	for _, item := range []struct {
		value *float64 // optional USD quota
		code  string   // structured rejection reason
		label string   // quota period label
	}{
		{value: daily, code: "PLAN_DAILY_LIMIT_INVALID", label: "daily limit"},
		{value: weekly, code: "PLAN_WEEKLY_LIMIT_INVALID", label: "weekly limit"},
		{value: monthly, code: "PLAN_MONTHLY_LIMIT_INVALID", label: "monthly limit"},
	} {
		if item.value != nil && *item.value < 0 {
			return apperror.BadRequest(item.code, item.label+" must be >= 0")
		}
	}
	return nil
}

// NormalizePlanCurrency trims and uppercases a three-letter ASCII
// code while keeping empty input unspecified. Invalid length or
// nonletter content returns a structured error; valid syntax does
// not imply lookup in a currency-membership registry.
func NormalizePlanCurrency(raw string) (string, error) {
	currency := strings.ToUpper(strings.TrimSpace(raw))
	if currency == "" {
		return "", nil
	}
	// Check the three-letter ASCII format while retaining an empty
	// unspecified currency above; callers do not obtain registry membership
	// validation from this text normalization.
	if valid := len(currency) == 3; !valid {
		return "", apperror.BadRequest("PLAN_CURRENCY_INVALID", "currency must be a 3-letter ISO currency code")
	}
	for _, r := range currency {
		if r < 'A' || r > 'Z' {
			return "", apperror.BadRequest("PLAN_CURRENCY_INVALID", "currency must be a 3-letter ISO currency code")
		}
	}
	return currency, nil
}

// PlanCurrencyMaxFractionDigits returns the maximum fractional digits accepted
// for subscription plan prices in normalized currency. Zero- and three-decimal
// ISO presets use their respective scales, empty unspecified currencies permit
// up to three decimals for inherited base currencies, and other explicit codes
// use two decimals.
func PlanCurrencyMaxFractionDigits(currency string) int {
	normalized := strings.ToUpper(strings.TrimSpace(currency))
	if normalized == "" {
		return 3
	}
	switch normalized {
	case "BIF", "CLP", "DJF", "GNF", "ISK", "JPY", "KMF", "KRW", "MGA", "PYG", "RWF", "UGX", "VND", "VUV", "XAF", "XOF", "XPF":
		return 0
	case "BHD", "IQD", "JOD", "KWD", "LYD", "OMR", "TND":
		return 3
	default:
		return 2
	}
}

// ValidatePlanCurrencyAmounts checks that price and any positive originalPrice
// are finite, below PlanPriceCeiling, and fit within the accepted fractional
// precision of currency. Zero-decimal currencies such as JPY reject fractional
// amounts before storage or checkout can silently round them.
func ValidatePlanCurrencyAmounts(currency string, price float64, originalPrice *float64) error {
	digits := PlanCurrencyMaxFractionDigits(currency)
	if math.IsNaN(price) || math.IsInf(price, 0) || price <= 0 || price >= PlanPriceCeiling || !fitsDecimalScale(price, digits) {
		return apperror.BadRequest("PLAN_PRICE_INVALID", fmt.Sprintf("price must be positive, less than 1000000000000, and allow at most %d decimal places", digits))
	}
	if originalPrice != nil {
		if math.IsNaN(*originalPrice) || math.IsInf(*originalPrice, 0) || *originalPrice < 0 || *originalPrice >= PlanPriceCeiling || (*originalPrice > 0 && !fitsDecimalScale(*originalPrice, digits)) {
			return apperror.BadRequest("PLAN_ORIGINAL_PRICE_INVALID", fmt.Sprintf("original price must be non-negative, less than 1000000000000, and allow at most %d decimal places", digits))
		}
	}
	return nil
}

// fitsDecimalScale reports whether finite value v has no nonzero digits beyond
// maxFractionDigits places after decimal scaling.
func fitsDecimalScale(v float64, maxFractionDigits int) bool {
	// Multiply by 10^maxFractionDigits in decimal arithmetic before checking truncation.
	scaled := decimal.NewFromFloat(v).Mul(decimal.New(1, int32(maxFractionDigits)))
	return scaled.Equal(scaled.Truncate(0))
}

// NormalizePlanGroupIDs returns a new ordered slice of distinct
// positive group IDs. A positive legacy groupID is first, followed
// by accepted list entries in supplied order; an empty selection
// returns an allocated empty slice.
func NormalizePlanGroupIDs(groupID int64, groupIDs []int64) []int64 {
	seen := make(map[int64]struct{}, len(groupIDs)+1)
	out := make([]int64, 0, len(groupIDs)+1)
	if groupID > 0 {
		seen[groupID] = struct{}{}
		out = append(out, groupID)
	}
	for _, id := range groupIDs {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// NormalizePlanGroupRateMultipliers returns a new map containing
// rates for selected positive group IDs. Entries with nonpositive
// or unselected IDs are discarded before their rate is inspected.
// An applicable rate at or below zero returns a structured error.
//
// The selected identity set and the rate map can come from different
// parts of a create or update request, so filtering determines which
// rate errors affect that request. Empty selection therefore produces
// an empty map even when unused rate entries are invalid. Float
// comparisons here do not separately reject NaN or positive infinity.
func NormalizePlanGroupRateMultipliers(groupIDs []int64, rates map[int64]float64) (map[int64]float64, error) {
	selected := make(map[int64]struct{}, len(groupIDs))
	for _, groupID := range groupIDs {
		if groupID <= 0 {
			continue
		}
		selected[groupID] = struct{}{}
	}

	out := make(map[int64]float64, len(selected))
	for groupID, rate := range rates {
		if groupID <= 0 {
			continue
		}
		if _, ok := selected[groupID]; !ok {
			continue
		}
		if rate <= 0 {
			return nil, apperror.BadRequest("PLAN_GROUP_RATE_INVALID", "plan group rate multiplier must be > 0")
		}
		out[groupID] = rate
	}
	return out, nil
}

// ValidatePlanRequired checks name, price, validity count, unit,
// and optional comparison price in that order, returning the first
// structured error. Empty text, nonfinite or out-of-range prices, and
// nonpositive required values fail; comparison price may be nil or zero.
func ValidatePlanRequired(name string, price float64, validityDays int, validityUnit string, originalPrice *float64) error {
	if strings.TrimSpace(name) == "" {
		return apperror.BadRequest("PLAN_NAME_REQUIRED", "plan name is required")
	}
	if math.IsNaN(price) || math.IsInf(price, 0) || price <= 0 || price >= PlanPriceCeiling {
		return apperror.BadRequest("PLAN_PRICE_INVALID", "price must be positive and less than 1000000000000")
	}
	if validityDays <= 0 {
		return apperror.BadRequest("PLAN_VALIDITY_REQUIRED", "validity days must be > 0")
	}
	if strings.TrimSpace(validityUnit) == "" {
		return apperror.BadRequest("PLAN_VALIDITY_UNIT_REQUIRED", "validity unit is required")
	}
	if originalPrice != nil && (math.IsNaN(*originalPrice) || math.IsInf(*originalPrice, 0) || *originalPrice < 0 || *originalPrice >= PlanPriceCeiling) {
		return apperror.BadRequest("PLAN_ORIGINAL_PRICE_INVALID", "original price must be non-negative and less than 1000000000000")
	}
	return nil
}

// ValidatePlanPatch checks supplied ordinary pointers and a present
// numeric comparison-price patch, then delegates quota-patch checks.
// Omitted fields and explicit nullable clears are accepted; supplied
// prices must be finite and below PlanPriceCeiling. Group and currency
// changes and localization use their owning service or adapter rules.
func ValidatePlanPatch(req UpdatePlanRequest) error {
	if req.Name != nil && strings.TrimSpace(*req.Name) == "" {
		return apperror.BadRequest("PLAN_NAME_REQUIRED", "plan name is required")
	}
	if req.Price != nil && (math.IsNaN(*req.Price) || math.IsInf(*req.Price, 0) || *req.Price <= 0 || *req.Price >= PlanPriceCeiling) {
		return apperror.BadRequest("PLAN_PRICE_INVALID", "price must be positive and less than 1000000000000")
	}
	if req.ValidityDays != nil && *req.ValidityDays <= 0 {
		return apperror.BadRequest("PLAN_VALIDITY_REQUIRED", "validity days must be > 0")
	}
	if req.ValidityUnit != nil && strings.TrimSpace(*req.ValidityUnit) == "" {
		return apperror.BadRequest("PLAN_VALIDITY_UNIT_REQUIRED", "validity unit is required")
	}
	if req.OriginalPrice.Present && req.OriginalPrice.Value != nil && (math.IsNaN(*req.OriginalPrice.Value) || math.IsInf(*req.OriginalPrice.Value, 0) || *req.OriginalPrice.Value < 0 || *req.OriginalPrice.Value >= PlanPriceCeiling) {
		return apperror.BadRequest("PLAN_ORIGINAL_PRICE_INVALID", "original price must be non-negative and less than 1000000000000")
	}
	return ValidatePlanQuotaPatch(req)
}

// ValidatePlanQuotaPatch rejects negative received quota numbers
// in daily, weekly, then monthly order. A missing patch or present
// nil Value is accepted, and zero remains a valid replacement;
// there is no separate finite-value check.
func ValidatePlanQuotaPatch(req UpdatePlanRequest) error {
	for _, item := range []struct {
		field NullableFloat64Patch // received quota number patch
		code  string               // structured rejection reason
		label string               // quota period label
	}{
		{field: req.DailyLimitUSD, code: "PLAN_DAILY_LIMIT_INVALID", label: "daily limit"},
		{field: req.WeeklyLimitUSD, code: "PLAN_WEEKLY_LIMIT_INVALID", label: "weekly limit"},
		{field: req.MonthlyLimitUSD, code: "PLAN_MONTHLY_LIMIT_INVALID", label: "monthly limit"},
	} {
		if item.field.Present && item.field.Value != nil && *item.field.Value < 0 {
			return apperror.BadRequest(item.code, item.label+" must be >= 0")
		}
	}
	return nil
}
