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
	// ServiceTiers restricts displayed Fast and Ultrafast token quotes to
	// tiers supported by the caller's routes. Nil leaves all resolved tiers
	// visible.
	ServiceTiers *pricing.ServiceTierSupport
	// BillingSettings optionally supplies pre-fetched group billing settings so
	// group-wide marketplace quoting avoids repeated settings lookups per model.
	BillingSettings *pricing.BillingSettings
}

// GroupPublicQuoteSession binds model and standalone DeepSeek tool display
// quoting for a single group to one shared BillingSettings snapshot.
type GroupPublicQuoteSession struct {
	// QuoteModel quotes one model using the group's shared BillingSettings snapshot.
	QuoteModel func(context.Context, PublicQuoteInput) pricing.ModelDisplayPricing
	// QuoteDeepSeekTool quotes one standalone DeepSeek tool using the same
	// BillingSettings snapshot captured for the group's models.
	QuoteDeepSeekTool func(context.Context, string, float64) pricing.ModelDisplayPricing
}

// PublicQuote resolves model prices and returns display amounts scaled by the
// requested rate multiplier. Call with a resolver that has a calculator; a
// non-nil ServiceTiers filter removes unsupported token service tiers from a
// copied resolution before display formatting.
func (r *PriceResolver) PublicQuote(ctx context.Context, input PublicQuoteInput) pricing.ModelDisplayPricing {
	var resolved *pricing.ResolvedPricing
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

// NewGroupPublicQuoteSession captures one group's BillingSettings snapshot so
// both model cards and standalone DeepSeek tool cards quote against the same
// pricing revision without repeating per-tool settings reads.
//
// Versioned pricing sources reuse the captured settings across models and tools
// under a shared mutex and atomically refresh both settings and model cards
// whenever a newer snapshot identifier appears. Tool-only groups also retry an
// initially unavailable zero snapshot ID, while unversioned custom sources
// resolve fresh settings per call so mutable test fixtures never freeze.
func (r *PriceResolver) NewGroupPublicQuoteSession(
	ctx context.Context,
	groupID int64,
) GroupPublicQuoteSession {
	if r != nil {
		if source, ok := r.pricingConfigs.(groupPricingSnapshotSource); ok {
			var mu sync.Mutex
			cachedSettings, cachedSnapshotID := source.GroupBillingSettingsSnapshot(ctx, groupID)
			return GroupPublicQuoteSession{
				QuoteModel: func(callCtx context.Context, input PublicQuoteInput) pricing.ModelDisplayPricing {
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
				},
				QuoteDeepSeekTool: func(callCtx context.Context, tool string, rateMultiplier float64) pricing.ModelDisplayPricing {
					if r.calculator == nil {
						return pricing.UnknownDisplayPricing()
					}
					mu.Lock()
					settings := cachedSettings
					knownID := cachedSnapshotID
					mu.Unlock()
					if knownID == 0 {
						freshSettings, snapID := source.GroupBillingSettingsSnapshot(callCtx, groupID)
						if snapID > 0 {
							settings = freshSettings
							mu.Lock()
							if snapID >= cachedSnapshotID {
								cachedSettings = freshSettings
								cachedSnapshotID = snapID
							}
							mu.Unlock()
						}
					}
					return r.calculator.DeepSeekToolDisplayPricing(tool, settings, rateMultiplier)
				},
			}
		}
	}

	// Custom price sources without snapshot identifiers may mutate settings
	// independently; resolve fresh BillingSettings per call via PublicQuote.
	return GroupPublicQuoteSession{
		QuoteModel: func(callCtx context.Context, input PublicQuoteInput) pricing.ModelDisplayPricing {
			return r.PublicQuote(callCtx, input)
		},
		QuoteDeepSeekTool: func(callCtx context.Context, tool string, rateMultiplier float64) pricing.ModelDisplayPricing {
			return r.PublicDeepSeekToolQuote(callCtx, groupID, tool, rateMultiplier)
		},
	}
}

// PublicDeepSeekToolQuote resolves public Marketplace display pricing for one
// standalone DeepSeek tool using the group's effective billing settings and
// catalog defaults scaled by rateMultiplier. Nil receivers, missing calculators,
// or unpriced/nonfinite rates return unknownDisplayPricing.
func (r *PriceResolver) PublicDeepSeekToolQuote(ctx context.Context, groupID int64, tool string, rateMultiplier float64) pricing.ModelDisplayPricing {
	if r == nil || r.calculator == nil {
		return pricing.UnknownDisplayPricing()
	}
	settings := r.BillingSettings(ctx, &groupID)
	return r.calculator.DeepSeekToolDisplayPricing(tool, settings, rateMultiplier)
}
