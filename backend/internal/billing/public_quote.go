package billing

import (
	"context"
	"sync"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// public_quote.go resolves public marketplace model quotes and applies optional
// route service-tier restrictions. Marketplace listings quote the user charge
// for a group and model while hiding non-standard service tiers that no active
// group route can execute. PublicQuote restricts a local copy of resolved
// token pricing before formatting display amounts, keeping shared catalog and
// card records unchanged for settlement.

// PublicQuoteInput selects a model quote, user rate multiplier, and optional
// route-level service-tier filter.
type PublicQuoteInput struct {
	PricingInput           // model and group selection
	RateMultiplier float64 // user pricing multiplier
	// ServiceTiers restricts displayed Fast, Flex, and Ultrafast token quotes to
	// tiers supported by the caller's routes. Nil leaves all resolved tiers
	// visible.
	ServiceTiers *pricing.ServiceTierSupport
	// BillingSettings optionally supplies pre-fetched group billing settings so
	// group-wide marketplace quoting avoids repeated settings lookups per model.
	BillingSettings *pricing.BillingSettings
}

// PublicQuote resolves model prices and returns display amounts scaled by the
// requested rate multiplier. Call with a resolver that has a calculator; a
// non-nil ServiceTiers filter removes unsupported token service tiers from a
// copied resolution before display formatting.
func (r *PriceResolver) PublicQuote(ctx context.Context, input PublicQuoteInput) ModelDisplayPricing {
	var resolved *ResolvedPricing
	if input.BillingSettings != nil {
		resolved = r.ResolveWithBillingSettings(ctx, input.PricingInput, *input.BillingSettings)
	} else {
		resolved = r.Resolve(ctx, input.PricingInput)
	}
	if input.ServiceTiers != nil && resolved != nil {
		resolved = resolved.RestrictServiceTiers(*input.ServiceTiers)
	}
	return r.calculator.DisplayPricingWithResolvedMultipliers(input.Model, input.RateMultiplier, resolved)
}

// GroupPublicQuoter prepares a reusable quoting closure for one group that
// reuses BillingSettings while the underlying pricing snapshot stays unchanged
// and atomically refreshes both BillingSettings and model cards together when
// a newer pricing snapshot is published mid-listing. Unversioned custom price
// sources delegate each call to PublicQuote so mutable settings never freeze.
func (r *PriceResolver) GroupPublicQuoter(
	ctx context.Context,
	groupID int64,
) func(context.Context, PublicQuoteInput) ModelDisplayPricing {
	if r != nil {
		if source, ok := r.pricingConfigs.(groupPricingSnapshotSource); ok {
			var mu sync.Mutex
			cachedSettings, cachedSnapshotID := source.GroupBillingSettingsSnapshot(ctx, groupID)
			return func(callCtx context.Context, input PublicQuoteInput) ModelDisplayPricing {
				if input.BillingSettings != nil || input.GroupID == nil || *input.GroupID != groupID {
					return r.PublicQuote(callCtx, input)
				}
				mu.Lock()
				settings := cachedSettings
				knownID := cachedSnapshotID
				mu.Unlock()

				lookupModel, card, freshSettings, snapID, changed := source.ResolveGroupModelPricingSnapshot(callCtx, groupID, input.Model, knownID)
				if changed {
					settings = freshSettings
					mu.Lock()
					if snapID == 0 || snapID >= cachedSnapshotID {
						cachedSettings = freshSettings
						cachedSnapshotID = snapID
					}
					mu.Unlock()
				}

				resolved := r.resolveFromSelectedCard(input.Model, lookupModel, card, settings)
				if input.ServiceTiers != nil && resolved != nil {
					resolved = resolved.RestrictServiceTiers(*input.ServiceTiers)
				}
				return r.calculator.DisplayPricingWithResolvedMultipliers(input.Model, input.RateMultiplier, resolved)
			}
		}
	}

	// Custom price sources without snapshot identifiers may mutate settings
	// independently; resolve fresh BillingSettings per model via PublicQuote.
	return func(callCtx context.Context, input PublicQuoteInput) ModelDisplayPricing {
		return r.PublicQuote(callCtx, input)
	}
}
