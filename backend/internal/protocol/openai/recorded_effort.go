package openai

import (
	"strings"
)

// recorded_effort.go normalizes request reasoning effort labels for
// usage-record reporting.
// Request reasoning values and recorded effort use different vocabularies.
// A request can supply none or minimal even though recorded effort keeps only
// low, medium, high, xhigh, and max.

// NormalizeRecordedReasoningEffort returns the reporting label for a supplied
// effort after trimming, lowercasing, and removing separators. None, minimal,
// blank, and unsupported labels return empty; extrahigh and separated x-high
// spellings normalize to xhigh.
func NormalizeRecordedReasoningEffort(raw string) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return ""
	}

	// Reporting accepts equivalent client spellings such as x-high, x_high,
	// and x high, so separator removal precedes the recognized-label lookup.
	value = strings.NewReplacer("-", "", "_", "", " ", "").Replace(value)

	switch value {
	case "none", "minimal":
		return ""
	case "low", "medium", "high":
		return value
	case "xhigh", "extrahigh":
		return "xhigh"
	case "max":
		return value
	default:
		// An unknown client label cannot supply a recognized reporting effort.
		// Return an empty value while the request reader retains whether the
		// string field existed.
		return ""
	}
}
