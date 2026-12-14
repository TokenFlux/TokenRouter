package composite

import "github.com/TokenFlux/TokenRouter/internal/routing"

// routing_projection.go transfers marketplace
// windows through the combined snapshot.
// Routing settings determine the marketplace
// observation window shown in administrator settings. Their value struct copies
// these scalar fields between the combined Snapshot, administrator reads, and
// the routing normalizer so saved batches and readbacks share one field mapping.

// RoutingAdminSettings returns marketplace window controls
// for routing preparation.
func (s *Snapshot) RoutingAdminSettings() routing.AdminSettings {
	return routing.AdminSettings{
		MarketplaceAvailabilityBucketMinutes: s.MarketplaceAvailabilityBucketMinutes,
		MarketplaceAvailabilityWindowDays:    s.MarketplaceAvailabilityWindowDays,
	}
}

// ApplyRoutingAdminSettings assigns read or normalized
// marketplace observation intervals to the Snapshot.
func (s *Snapshot) ApplyRoutingAdminSettings(value routing.AdminSettings) {
	s.MarketplaceAvailabilityBucketMinutes = value.MarketplaceAvailabilityBucketMinutes
	s.MarketplaceAvailabilityWindowDays = value.MarketplaceAvailabilityWindowDays
}
