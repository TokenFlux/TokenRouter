package admission

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
)

// cost_rejection.go formats client-safe messages only for known preflight
// denials. Billing keeps the original failure identity for status selection,
// while HTTP, SSE and WebSocket clients share the same amount and advice.

const noChargeNotice = "No charges were incurred."

// APICostRejection describes a turn that failed the cost guard before dispatch.
// @project-doc docs/interfaces/http_api.md#api_cost_errors
type APICostRejection struct {
	retry   bool
	Code    string // protocol-independent reason
	Message string // full text for JSON, SSE or a WebSocket error event
	cause   error  // billing failure used by admission classifiers
}

// Error returns the public explanation without the raw billing failure.
func (e *APICostRejection) Error() string { return e.Message }

// Unwrap preserves billing error identity.
func (e *APICostRejection) Unwrap() error { return e.cause }

// CloseReason fits the WS control-frame budget even for long or multibyte units.
// A separate text event carries the amounts and recovery advice.
func (e *APICostRejection) CloseReason() string {
	if e.retry {
		return e.Code
	}
	return e.Code + ". " + noChargeNotice
}

// rejectAPICost limits the no-charge assurance to preflight denials with
// known amounts. Service and eligibility errors keep their original presentation.
func rejectAPICost(cause error, input APICostGuardInput, cfg billing.APICostGuardSettings) error {
	key := input.Key
	advice := "shorten your conversation"
	if input.image {
		advice = "reduce the number, resolution or quality of images"
	}
	denial, ok := errors.AsType[*billing.CostHoldRejection](cause)
	if !ok {
		return fmt.Errorf("%w: %w", ErrAPICostRejected, cause)
	}
	estimate := denial.Estimated
	var code, message string
	if errors.Is(cause, billing.ErrRequestCostLimitExceeded) {
		cost, limit := costAmounts(estimate, cfg.MaxRequestCost, cfg.BalanceUnitName)
		code = "request_cost_limit_exceeded"
		message = fmt.Sprintf("Estimated request cost (%s) exceeds the per-request limit (%s). Please %s or use a less expensive model.", cost, limit, advice)
	} else {
		cost, available := costAmounts(estimate, denial.Available, cfg.BalanceUnitName)
		switch {
		case errors.Is(cause, billing.ErrConcurrentCostLimitExceeded):
			code = "concurrent_quota_exceeded"
			message = fmt.Sprintf("Insufficient available quota due to other ongoing requests. Estimated cost: %s. Currently available: %s. Please wait for other requests to finish and try again.", cost, available)
		case errors.Is(cause, billing.ErrInsufficientBalance):
			code = "insufficient_estimated_quota"
			message = fmt.Sprintf("Insufficient quota for the estimated request cost. Estimated cost: %s. Available quota: %s. ", cost, available)
			if apikey.APIKeyEffectiveBillingMode(key) == billing.APIKeyBillingModeBalance {
				message += "Please " + advice + " or recharge your account."
			} else {
				message += "Please " + advice + ", recharge your account, or purchase a subscription."
			}
		case errors.Is(cause, billing.ErrPreferredSubscriptionInsufficient):
			code = "insufficient_subscription_quota"
			message = fmt.Sprintf("Insufficient remaining quota on the selected subscription. Estimated cost: %s. Remaining subscription quota: %s. Please %s or switch to another subscription.", cost, available, advice)
			if denial.CanSelfRevoke && actorIsPayer(key) {
				message += " You can also revoke this subscription from the dashboard."
			}
		}
	}
	if code != "" {
		if !input.retry {
			message += " " + noChargeNotice
		}
		cause = &APICostRejection{Code: code, Message: message, cause: cause, retry: input.retry}
	}
	return fmt.Errorf("%w: %w", ErrAPICostRejected, cause)
}

// actorIsPayer distinguishes the team member using a credential from the
// owner funding it. Missing team identity cannot establish dashboard access.
func actorIsPayer(key *apikey.APIKey) bool {
	if key == nil || key.UserID <= 0 {
		return false
	}
	if key.ActorUser != nil && key.ActorUser.ID != key.UserID {
		return false
	}
	if key.User == nil {
		return key.TeamID == nil
	}
	return key.User.ID == key.UserID
}

// costAmounts normally uses two places. Sub-unit amounts and close comparisons
// retain up to the stored quota precision, hiding binary subtraction noise.
func costAmounts(estimate, available float64, unit string) (string, string) {
	unit = " " + billing.NormalizeBalanceUnitName(unit)
	cost := formatCostAmount(estimate, false)
	quota := formatCostAmount(available, false)
	if cost == quota && estimate != available {
		cost = formatCostAmount(estimate, true)
		quota = formatCostAmount(available, true)
	}
	return cost + unit, quota + unit
}

// formatCostAmount keeps at least two decimals and never displays a positive
// estimate as zero, including amounts below a stored quota increment.
func formatCostAmount(amount float64, precise bool) string {
	if amount == 0 || (amount >= 1 && !precise) {
		return strconv.FormatFloat(amount, 'f', 2, 64)
	}
	if amount < 1e-10 || math.IsNaN(amount) || math.IsInf(amount, 0) {
		return strconv.FormatFloat(amount, 'f', -1, 64)
	}
	value := strconv.FormatFloat(amount, 'f', 10, 64)
	minimum := strings.IndexByte(value, '.') + 3
	return value[:minimum] + strings.TrimRight(value[minimum:], "0")
}
