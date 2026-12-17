package routing

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// admin_settings.go reads stored routing settings for administrative views and
// prepares routing updates for the shared settings service.
// The marketplace and administrator views use the same stored values and
// distinguish a disabled threshold (zero) from an absent or invalid setting.
//
// The typed conversion can introduce defaults for omitted values, so those
// generated keys are removed before the participant returns its prepared
// change. This preserves partial-update behavior for unrelated settings while
// still validating the representation of supplied values. Persistence and
// transaction handling belong to the settings service that consumes the
// participant.

const (
	// Marketplace thresholds apply independently to each displayed measurement.
	SettingKeyMarketplaceMetricsMinSamples     = "marketplace_metrics_min_samples"
	SettingKeyMarketplaceMetricsMinInputTokens = "marketplace_metrics_min_input_tokens"
	defaultMarketplaceMetricsMinSamples        = 5
	defaultMarketplaceMetricsMinInputTokens    = 10_000

	// Both limits round-trip through JSON numbers in the administrator console.
	maxMarketplaceThreshold = 1<<53 - 1
)

// AdminSettings holds marketplace availability and sample controls.
type AdminSettings struct {
	// MarketplaceAvailabilityBucketMinutes and MarketplaceAvailabilityWindowDays
	// are normalized together so the prepared window meets the marketplace's
	// bounded bucket count, including caller-supplied zero values.
	// availability bucket width in minutes
	MarketplaceAvailabilityBucketMinutes int `json:"marketplace_availability_bucket_minutes"`
	// availability window in days
	MarketplaceAvailabilityWindowDays int `json:"marketplace_availability_window_days"`
	MarketplaceMetricsMinSamples      int `json:"marketplace_metrics_min_samples"`      // minimum eligible observations
	MarketplaceMetricsMinInputTokens  int `json:"marketplace_metrics_min_input_tokens"` // minimum cache denominator
}

// PrepareAdminSettings encodes routing settings and normalizes observation
// limits on the supplied value. Pass a non-nil settings pointer; its window and
// bucket fields are updated in place, and the returned map includes every
// routing key.
func PrepareAdminSettings(settings *AdminSettings) (map[string]string, error) {
	if !validMarketplaceThreshold(settings.MarketplaceMetricsMinSamples) || !validMarketplaceThreshold(settings.MarketplaceMetricsMinInputTokens) {
		return nil, apperror.BadRequest("INVALID_MARKETPLACE_METRICS_THRESHOLD", "Marketplace sample thresholds must be integers between 0 and "+strconv.FormatInt(maxMarketplaceThreshold, 10))
	}
	updates := map[string]string{}
	settings.MarketplaceAvailabilityWindowDays, settings.MarketplaceAvailabilityBucketMinutes = NormalizeMarketplaceAvailabilityWindow(
		settings.MarketplaceAvailabilityWindowDays,
		settings.MarketplaceAvailabilityBucketMinutes,
	)
	updates[SettingKeyMarketplaceAvailabilityWindowDays] = strconv.Itoa(settings.MarketplaceAvailabilityWindowDays)
	updates[SettingKeyMarketplaceAvailabilityBucketMinutes] = strconv.Itoa(settings.MarketplaceAvailabilityBucketMinutes)
	updates[SettingKeyMarketplaceMetricsMinSamples] = strconv.Itoa(settings.MarketplaceMetricsMinSamples)
	updates[SettingKeyMarketplaceMetricsMinInputTokens] = strconv.Itoa(settings.MarketplaceMetricsMinInputTokens)
	return updates, nil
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
	keys := []string{
		SettingKeyMarketplaceAvailabilityBucketMinutes, SettingKeyMarketplaceAvailabilityWindowDays,
		SettingKeyMarketplaceMetricsMinSamples, SettingKeyMarketplaceMetricsMinInputTokens,
	}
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
		values, err := PrepareAdminSettings(&value)
		if err != nil {
			return settings.PreparedChange{}, err
		}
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

// ReadAdminSettings reads availability and sample settings with per-field fallbacks.
func ReadAdminSettings(values map[string]string) *AdminSettings {
	result := &AdminSettings{
		MarketplaceMetricsMinSamples:     marketplaceThreshold(values[SettingKeyMarketplaceMetricsMinSamples], defaultMarketplaceMetricsMinSamples),
		MarketplaceMetricsMinInputTokens: marketplaceThreshold(values[SettingKeyMarketplaceMetricsMinInputTokens], defaultMarketplaceMetricsMinInputTokens),
	}
	result.MarketplaceAvailabilityWindowDays, result.MarketplaceAvailabilityBucketMinutes = ParseMarketplaceAvailabilityWindowSettings(values)
	return result
}

// marketplaceThreshold preserves explicit zero so either check can be disabled.
func marketplaceThreshold(raw string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || !validMarketplaceThreshold(n) {
		return fallback
	}
	return n
}

// validMarketplaceThreshold matches the console's nonnegative safe-integer check
// for new writes and values read from existing installations.
func validMarketplaceThreshold(n int) bool {
	return n >= 0 && int64(n) <= maxMarketplaceThreshold
}
