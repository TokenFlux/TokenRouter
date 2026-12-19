package app

import (
	"time"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
)

// gateway_billing_rates.go constructs and expires the shared rate cache used by
// gateway completion recorders.
// Forward and OpenAI completion recording share one user-group rate resolver
// backed by the same repository and TTL, so invalidation and cached overrides
// stay consistent across both execution families. Timing-wheel cleanup sweeps
// the shared cache once per periodic tick.

// gatewayBillingRates holds the rate resolvers selected by completion recording.
type gatewayBillingRates struct {
	// Forward and OpenAI point to the same resolver instance so overrides,
	// singleflight coalescing, and active invalidations remain unified across
	// completion families.
	Forward *billing.GroupRateResolver // general completion rates
	OpenAI  *billing.GroupRateResolver // OpenAI completion rates
}

// provideGatewayBillingRates constructs a shared user-group rate resolver for
// both completion families with one repository and TTL setting. Missing or
// nonpositive TTL configuration selects the billing default; a nil repository
// leaves the resolver using each caller's supplied group-default multiplier.
func provideGatewayBillingRates(repo billing.UserGroupRateRepository, cfg *config.Config) *gatewayBillingRates {
	ttl := gatewayGroupRateCacheTTL(cfg)
	shared := billing.NewGroupRateResolver(repo, nil, ttl, nil, "service.gateway", logging.LegacyPrintf)
	return &gatewayBillingRates{
		Forward: shared,
		OpenAI:  shared,
	}
}

// gatewayGroupRateCacheTTL returns the configured rate-cache lifetime as a
// duration. A nil configuration or a nonpositive seconds value selects the
// billing default lifetime used when constructing both completion resolvers.
func gatewayGroupRateCacheTTL(cfg *config.Config) time.Duration {
	if cfg == nil || cfg.Billing.GroupRateCacheTTLSeconds <= 0 {
		return billing.DefaultGroupRateCacheTTL
	}
	// Resolver duration units come from the deployment field's configured seconds.
	return time.Duration(cfg.Billing.GroupRateCacheTTLSeconds) * time.Second
}

// Expire sweeps elapsed entries from the completion rate resolver for the
// application timing wheel. A nil receiver has no effect; when Forward and
// OpenAI share one resolver instance it is swept only once.
func (r *gatewayBillingRates) Expire() {
	if r != nil {
		r.Forward.DeleteExpired()
		if r.OpenAI != r.Forward {
			r.OpenAI.DeleteExpired()
		}
	}
}
