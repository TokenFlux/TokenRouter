package routing

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// admin_settings.go reads stored routing settings for administrative views and
// prepares routing updates for the shared settings service.
// Routing settings persist the supplied observation window fields.
//
// The typed conversion can introduce defaults for omitted values, so those
// generated keys are removed before the participant returns its prepared
// change. This preserves partial-update behavior for unrelated settings while
// still validating the representation of supplied values. Persistence and
// transaction handling belong to the settings service that consumes the
// participant.

// AdminSettings holds the marketplace observation window.
type AdminSettings struct {
	// MarketplaceAvailabilityBucketMinutes and MarketplaceAvailabilityWindowDays
	// are normalized together so the prepared window meets the marketplace's
	// bounded bucket count, including caller-supplied zero values.
	// availability bucket width in minutes
	MarketplaceAvailabilityBucketMinutes int `json:"marketplace_availability_bucket_minutes"`
	// availability window in days
	MarketplaceAvailabilityWindowDays int `json:"marketplace_availability_window_days"`
}

// PrepareAdminSettings encodes routing settings and normalizes observation
// limits on the supplied value. Pass a non-nil settings pointer; its window and
// bucket fields are updated in place, and the returned map includes every
// routing key.
func PrepareAdminSettings(settings *AdminSettings) map[string]string {
	updates := map[string]string{}
	settings.MarketplaceAvailabilityWindowDays, settings.MarketplaceAvailabilityBucketMinutes = NormalizeMarketplaceAvailabilityWindow(
		settings.MarketplaceAvailabilityWindowDays,
		settings.MarketplaceAvailabilityBucketMinutes,
	)
	updates[SettingKeyMarketplaceAvailabilityWindowDays] = strconv.Itoa(settings.MarketplaceAvailabilityWindowDays)
	updates[SettingKeyMarketplaceAvailabilityBucketMinutes] = strconv.Itoa(settings.MarketplaceAvailabilityBucketMinutes)
	return updates
}

// SettingsParticipant registers routing's writable fields with the shared
// settings update service. Its callback accepts partial field maps, converts
// them through AdminSettings, and returns serialization errors before preparing
// stored values.
//
// An empty map produces an empty change. Normalization uses the typed input's
// zero values for omitted fields and does not consult stored settings. For a
// window-only update, the omitted bucket interval therefore uses its default
// while the supplied window is normalized. Generated keys absent from the input
// are then removed, and the settings service persists the supplied keys.
func SettingsParticipant() settings.Participant {
	keys := []string{SettingKeyMarketplaceAvailabilityBucketMinutes, SettingKeyMarketplaceAvailabilityWindowDays}
	return settings.Participant{Module: "routing", Fields: keys, Keys: keys, Prepare: func(_ context.Context, input settings.Fields, _ map[string]string) (settings.PreparedChange, error) {
		if len(input) == 0 {
			return settings.PreparedChange{}, nil
		}
		raw, err := json.Marshal(input)
		if err != nil {
			return settings.PreparedChange{}, err
		}
		var value AdminSettings
		if err = json.Unmarshal(raw, &value); err != nil {
			return settings.PreparedChange{}, err
		}
		values := PrepareAdminSettings(&value)
		// Typed decoding assigns zero values to omitted fields. Remove their prepared
		// keys so this participant updates exactly the supplied settings fields.
		for key := range values {
			if _, ok := input[key]; !ok {
				delete(values, key)
			}
		}
		return settings.PreparedChange{Values: values}, nil
	}}
}

// ReadAdminSettings reads and normalizes the marketplace availability window.
func ReadAdminSettings(values map[string]string) *AdminSettings {
	result := &AdminSettings{}
	result.MarketplaceAvailabilityWindowDays, result.MarketplaceAvailabilityBucketMinutes = ParseMarketplaceAvailabilityWindowSettings(values)
	return result
}
