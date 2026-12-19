package httpapi

import (
	"github.com/TokenFlux/TokenRouter/internal/billing"
	billingdto "github.com/TokenFlux/TokenRouter/internal/billing/httpapi/dto"
)

// subscription_response.go prepares subscription response values with optional
// localized plan text.
// User subscription responses can resolve plan display text in a selected
// language while retaining granted validity and quotas. The wrapper localizes
// a shallow plan view before DTO conversion, and administrator/batch wrappers
// retain the assignment data selected by their DTO mappers.

// DefaultSubscriptionSetting is the HTTP JSON representation of a default subscription plan.
type DefaultSubscriptionSetting struct {
	PlanID int64 `json:"plan_id"` // default signup plan identifier
}

// UserSubscriptionFromService builds a user response, returning nil for nil
// input. When a language is supplied, its first value localizes a shallow plan
// view on a subscription copy; the DTO mapper then applies its selective
// collection copies and shared-pointer rules.
func UserSubscriptionFromService(sub *billing.UserSubscription, language ...string) *billingdto.UserSubscription {
	if sub != nil && len(language) > 0 {
		copy := *sub
		copy.Plan = billing.LocalizePlan(sub.Plan, language[0])
		return billingdto.UserSubscriptionFromService(&copy)
	}
	return billingdto.UserSubscriptionFromService(sub)
}
