package minimax

import (
	"context"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/upstream/internal/usageclient"
	"github.com/TokenFlux/TokenRouter/internal/upstream/usagecontract"
	"github.com/TokenFlux/TokenRouter/internal/upstream/usageview"
)

// usage.go queries MiniMax M Plan quota windows and converts them into shared
// percentage limits.
// MiniMax subscription plans expose rolling five-hour and seven-day allowances
// through /v1/coding_plan/remains. Time-based M Plan responses report remaining
// percentages under a general model entry, whereas legacy count-based coding
// plans omit percentage fields and place remaining request counts inside fields
// named *_usage_count alongside positive *_total_count limits. Selecting the
// general entry first and falling back to count math only when percentage
// fields are absent keeps both plan generations on one normalized representation.
//
// Upstream remains endpoints return HTTP 200 for credential and plan-type
// rejections, carrying numeric error codes inside base_resp.status_code. Query
// checks those status codes before reading model_remains so invalid keys,
// pay-as-you-go keys misconfigured as M Plan, and rate-limited requests map to
// shared usage errors instead of empty quota failures.

// DefaultTestModel selects the MiniMax model used for provider connection
// probes independently of M Plan quota queries.
const DefaultTestModel = "MiniMax-M3.1-Flash"

// MinimaxCodingUsageAdapter reads MiniMax M Plan quota windows as normalized
// percentage limits for provider queries and periodic monitoring.
type MinimaxCodingUsageAdapter struct{}

// Name returns the registry identifier for MiniMax M Plan usage queries.
func (*MinimaxCodingUsageAdapter) Name() string {
	return usageview.UpstreamUsageAdapterMinimaxCoding
}

// Query reads the fixed /v1/coding_plan/remains endpoint with bearer API-key
// authentication and returns normalized five-hour and weekly percentage windows.
// It requires a stable nonnil request with usable transport and header
// callbacks; HTTP errors, nonzero base_resp status codes, and missing windows
// return shared usage errors.
func (*MinimaxCodingUsageAdapter) Query(ctx context.Context, input *usagecontract.Request) (*usageview.UpstreamUsageInfo, error) {
	client := usageclient.New(input)
	endpoint, err := usageclient.FixedUsageEndpoint(client.BaseURL, "/v1/coding_plan/remains", false)
	if err != nil {
		return nil, usageview.ErrUpstreamUsageConfigInvalid.WithCause(err)
	}
	body, status, err := client.GetURL(ctx, endpoint, true)
	if err != nil {
		return nil, err
	}
	if err := usageclient.UpstreamUsageHTTPError(status, true); err != nil {
		return nil, err
	}
	statusCode := gjson.GetBytes(body, "base_resp.status_code")
	if !statusCode.Exists() || statusCode.Type != gjson.Number {
		return nil, usageview.ErrUpstreamUsageInvalidResponse
	}
	// MiniMax remains endpoints return HTTP 200 with base_resp status codes for
	// missing credentials (1004), invalid API keys (2049), pay-as-you-go keys
	// rejected on plan endpoints (2057), and upstream rate limits (1002).
	switch statusCode.Int() {
	case 0:
	case 1004, 2049, 2057:
		return nil, usageview.ErrUpstreamUsageAuthFailed
	case 1002:
		return nil, usageview.ErrUpstreamUsageRateLimited
	default:
		return nil, usageview.ErrUpstreamUsageInvalidResponse
	}
	tiers := ParseMinimaxUsageTiers(body)
	return usageclient.PercentageUsageLimits("minimax", tiers)
}

// ParseMinimaxUsageTiers extracts five-hour and weekly percentage observations
// from model_remains. It prefers the entry whose model_name is "general" and
// falls back to the first object entry when no general entry is present.
//
// Remaining-percentage fields take precedence over legacy count fields so zero
// counts on time-based M Plan tiers do not mask active percentage allowances.
// Overuse (negative remaining percentage) is preserved as usage above one
// hundred percent, while remaining percentages above one hundred floor derived
// usage at zero. Missing or malformed entries return nil for the caller to
// reject.
func ParseMinimaxUsageTiers(body []byte) []usageview.PercentageQuotaWindow {
	remains := gjson.GetBytes(body, "model_remains")
	if !remains.Exists() || !remains.IsArray() {
		return nil
	}
	var (
		selected gjson.Result
		hasAny   bool
	)
	remains.ForEach(func(_, item gjson.Result) bool {
		if !item.IsObject() {
			return true
		}
		if !hasAny {
			selected = item
			hasAny = true
		}
		if strings.EqualFold(strings.TrimSpace(item.Get("model_name").String()), "general") {
			selected = item
			return false
		}
		return true
	})
	if !hasAny {
		return nil
	}

	var tiers []usageview.PercentageQuotaWindow
	if fiveHour, ok := parseMinimaxWindow(
		selected,
		"5h",
		"current_interval_remaining_percent",
		"current_interval_total_count",
		"current_interval_usage_count",
		"end_time",
	); ok {
		tiers = append(tiers, fiveHour)
	}
	if weekly, ok := parseMinimaxWindow(
		selected,
		"7d",
		"current_weekly_remaining_percent",
		"current_weekly_total_count",
		"current_weekly_usage_count",
		"weekly_end_time",
	); ok {
		tiers = append(tiers, weekly)
	}
	return tiers
}

// parseMinimaxWindow derives one named percentage window from remaining-percent
// or legacy count fields on a selected model_remains object. Null percentage
// fields fall through to legacy counts, while unparseable or nonfinite numbers
// return false so damaged payloads fail validation.
func parseMinimaxWindow(
	item gjson.Result,
	window, remPercentField, totalCountField, remCountField, resetField string,
) (usageview.PercentageQuotaWindow, bool) {
	resetISO := usageclient.NormalizeResetTime(item.Get(resetField).Value())
	if rawPercent := item.Get(remPercentField); rawPercent.Exists() && rawPercent.Type != gjson.Null {
		remPercent, ok := usageclient.ParseFloat64(rawPercent.Value())
		if !ok || !usageview.ValidFiniteNumber(remPercent) {
			return usageview.PercentageQuotaWindow{}, false
		}
		// Remaining percentages above 100 imply negative consumption; floor
		// derived used percent at zero while preserving negative remainders as
		// over-100% utilization.
		usedPercent := max(0, 100-remPercent)
		return usageview.PercentageQuotaWindow{
			Window:      window,
			UsedPercent: usedPercent,
			ResetAt:     resetISO,
		}, true
	}

	rawTotal := item.Get(totalCountField)
	rawRemaining := item.Get(remCountField)
	if !rawTotal.Exists() || !rawRemaining.Exists() {
		return usageview.PercentageQuotaWindow{}, false
	}
	total, totalOK := usageclient.ParseFloat64(rawTotal.Value())
	remaining, remOK := usageclient.ParseFloat64(rawRemaining.Value())
	if !totalOK || !remOK || !usageview.ValidFiniteNumber(total) || !usageview.ValidFiniteNumber(remaining) || total <= 0 {
		return usageview.PercentageQuotaWindow{}, false
	}
	// Legacy count-based MiniMax Coding Plan responses store remaining allowance
	// in *_usage_count rather than consumed count; subtract from total and floor
	// at zero before converting to percent.
	used := max(0, total-remaining)
	return usageview.PercentageQuotaWindow{
		Window:      window,
		UsedPercent: used / total * 100,
		ResetAt:     resetISO,
	}, true
}
