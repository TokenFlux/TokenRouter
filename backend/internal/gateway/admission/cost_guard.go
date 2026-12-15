package admission

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
)

// cost_guard.go enforces pre-flight single-request cost caps and acquires
// per-request soft holds for chat attempts.
// ChatCostGuard sits directly after model pricing preflight on every text and
// WebSocket attempt. When enabled, it computes an approximate user charge from
// the resolved pricing record and raw request body, checks the global
// single-request ceiling at the initially selected rate, and passes the
// base estimate to billing for allocation across Redis funding buckets.
//
// Rejections are wrapped with ErrChatCostRejected so the gateway failover loop
// terminates immediately without switching providers or penalizing provider
// health. Failover retries reuse the same request ID so CostHoldManager replaces
// overlapping buckets in place while CostHoldHandle immediately releases any
// bucket dropped by a cheaper retry, free model, or disabled guard.

// ErrChatCostRejected marks a pre-flight cost limit or affordability rejection
// so gateway failover loops stop immediately without penalizing providers.
var ErrChatCostRejected = errors.New("chat cost guard rejected")

// ChatCostGuardInput carries the already-resolved attempt facts needed to
// estimate and hold one chat request or WebSocket turn.
type ChatCostGuardInput struct {
	RequestID       string                    // unique request or turn identifier
	Key             *apikey.APIKey            // authenticated API Key with payer and group
	Subscription    *billing.UserSubscription // optional resolved active/preferred subscription
	ResolvedPricing *pricing.ResolvedPricing  // pricing resolved by ModelPricing preflight
	BillingModel    string                    // effective billing model name
	Body            []byte                    // raw client request payload
	ServiceTier     string                    // effective service tier (fast, ultrafast, or empty)
	ReasoningEffort string                    // effective reasoning effort label
}

// ChatCostGuard evaluates global request cost caps and acquires in-flight holds.
// @project-doc docs/domains/routing_and_billing.md#chat_cost_guard
type ChatCostGuard struct {
	holds    *billing.CostHoldManager          // coordinates balance and subscription soft holds
	settings *billing.CostGuardSettingsRuntime // cached global runtime settings reader
	now      func() time.Time                  // clock for time-of-day pricing; nil uses time.Now
}

// NewChatCostGuard constructs a ChatCostGuard backed by holds and settings.
// Either dependency may be nil: nil settings fall back to default values, and
// nil holds skip balance/subscription checks while still enforcing global caps.
func NewChatCostGuard(holds *billing.CostHoldManager, settings *billing.CostGuardSettingsRuntime) *ChatCostGuard {
	return &ChatCostGuard{
		holds:    holds,
		settings: settings,
		now:      time.Now,
	}
}

// Enabled reports whether a caller needs to prepare fresh funding data.
// CheckAndHold still reads the current settings so a disabled guard can
// release reservations from an earlier attempt.
func (g *ChatCostGuard) Enabled(ctx context.Context) bool {
	return g != nil && g.settings.Get(ctx).Enabled
}

// CheckAndHold estimates the attempt's expected cost, enforces the global
// single-request cap, and acquires an in-flight hold when enabled.
//
// Any rejection wraps ErrChatCostRejected alongside the underlying domain error
// (ErrRequestCostLimitExceeded, ErrInsufficientBalance,
// ErrPreferredSubscriptionInsufficient, ErrConcurrentCostLimitExceeded, or
// ErrBillingServiceUnavailable). When the request context carries a
// CostHoldHandle, the acquired lease's release function is registered on it and
// free/disabled retries release any earlier failover hold. The cap uses
// the initial funding rate. Holding the unmultiplied estimate lets each
// later plan and the wallet price their own share independently.
func (g *ChatCostGuard) CheckAndHold(ctx context.Context, input ChatCostGuardInput) error {
	if g == nil || input.Key == nil || input.ResolvedPricing == nil {
		return nil
	}
	cfg := g.settings.Get(ctx)
	handle, _ := requeststate.CostHoldHandleFromContext(ctx)
	if !cfg.Enabled {
		// Release any hold left by an earlier failover attempt when the guard is
		// disabled at runtime.
		handle.SetHolds(ctx, nil)
		return nil
	}

	nowFn := g.now
	if nowFn == nil {
		nowFn = time.Now
	}

	// Estimate at unit rate so later subscription charges use the same base
	// as settlement even when the first plan overrides the group rate.
	baseEstimate := EstimateChatRequestCost(
		input.ResolvedPricing,
		input.BillingModel,
		input.Body,
		1,
		input.ServiceTier,
		input.ReasoningEffort,
		nowFn(),
	)
	req := billing.CostHoldRequest{
		RequestID:          input.RequestID,
		PayerID:            input.Key.UserID,
		BillingMode:        input.Key.BillingMode,
		Subscription:       input.Subscription,
		EstimatedCost:      baseEstimate * cfg.EstimateMultiplier,
		OverdraftTolerance: cfg.OverdraftTolerance,
	}
	if input.Key.User != nil {
		req.PayerID = input.Key.User.ID
	}
	if input.Key.GroupID != nil {
		req.GroupID = *input.Key.GroupID
	}
	if input.Key.Group != nil {
		req.GroupRateMultiplier = &input.Key.Group.RateMultiplier
	}
	estimatedCost := req.EstimatedCharge()
	if cfg.MaxRequestCost > 0 && estimatedCost > cfg.MaxRequestCost {
		handle.Release(ctx)
		return rejectChatCost(billing.ErrRequestCostLimitExceeded, input.Key, estimatedCost, cfg)
	}
	if g.holds == nil || estimatedCost <= 0 || math.IsNaN(estimatedCost) || math.IsInf(estimatedCost, 0) {
		// Clear any hold left by an earlier failover attempt when this attempt is
		// free or no hold manager is configured.
		handle.SetHolds(ctx, nil)
		return nil
	}

	lease, err := g.holds.Acquire(ctx, req)
	if err != nil {
		handle.Release(ctx)
		return rejectChatCost(err, input.Key, estimatedCost, cfg)
	}
	if lease != nil {
		// Register per-bucket release callbacks so overlapping buckets retain the
		// fresh reservation while any bucket dropped by this retry releases now.
		handle.SetHolds(ctx, lease.BucketReleases())
	} else {
		handle.SetHolds(ctx, nil)
	}
	return nil
}

// IsChatCostRejected reports whether err came from ChatCostGuard preflight
// rejection so gateway execution loops can abort failover immediately.
func IsChatCostRejected(err error) bool {
	return errors.Is(err, ErrChatCostRejected)
}
