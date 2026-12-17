package composite

import "github.com/TokenFlux/TokenRouter/internal/routing"

// routing_projection.go transfers marketplace settings through the combined snapshot.
// Both directions preserve zero, which disables the corresponding sample check.

// RoutingAdminSettings returns marketplace controls for routing preparation.
func (s *Snapshot) RoutingAdminSettings() routing.AdminSettings {
	return routing.AdminSettings{
		MarketplaceAvailabilityBucketMinutes: s.MarketplaceAvailabilityBucketMinutes,
		MarketplaceMetricsMinSamples:         s.MarketplaceMetricsMinSamples,
		MarketplaceMetricsMinInputTokens:     s.MarketplaceMetricsMinInputTokens,
		MarketplaceAvailabilityWindowDays:    s.MarketplaceAvailabilityWindowDays,
	}
}

// ApplyRoutingAdminSettings assigns read or normalized
// marketplace settings to the Snapshot.
func (s *Snapshot) ApplyRoutingAdminSettings(value routing.AdminSettings) {
	s.MarketplaceAvailabilityBucketMinutes = value.MarketplaceAvailabilityBucketMinutes
	s.MarketplaceMetricsMinSamples = value.MarketplaceMetricsMinSamples
	s.MarketplaceMetricsMinInputTokens = value.MarketplaceMetricsMinInputTokens
	s.MarketplaceAvailabilityWindowDays = value.MarketplaceAvailabilityWindowDays
}
