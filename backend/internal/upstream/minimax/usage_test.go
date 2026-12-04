package minimax

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/upstream/usagecontract"
	"github.com/TokenFlux/TokenRouter/internal/upstream/usageview"
)

// MiniMax M Plan responses carry rolling five-hour and weekly percentages under
// a general model entry, while legacy Coding Plan responses omit percentage
// fields and report remaining counts inside *_usage_count fields. These tests
// verify general-entry precedence, percentage clamping, legacy count fallback,
// and base_resp error classification.

// TestParseMinimaxUsageTiers_SelectsGeneralEntryAndPercentages places a
// model-specific entry before the general M Plan entry with zero legacy counts.
// It checks that the parser selects the general entry and derives used
// percentages from remaining percentages rather than zero counts.
func TestParseMinimaxUsageTiers_SelectsGeneralEntryAndPercentages(t *testing.T) {
	t.Parallel()
	body := []byte(`{
		"model_remains": [
			{
				"model_name": "MiniMax-M2",
				"current_interval_remaining_percent": 10,
				"current_weekly_remaining_percent": 20,
				"end_time": 1796392000000,
				"weekly_end_time": 1796918000000
			},
			{
				"model_name": "general",
				"current_interval_total_count": 0,
				"current_interval_usage_count": 0,
				"current_interval_remaining_percent": 95,
				"end_time": 1796392048921,
				"current_weekly_total_count": 0,
				"current_weekly_usage_count": 0,
				"current_weekly_remaining_percent": 97,
				"weekly_end_time": 1796918684317
			}
		],
		"base_resp": {"status_code": 0, "status_msg": "success"}
	}`)
	tiers := ParseMinimaxUsageTiers(body)
	require.Len(t, tiers, 2)
	require.Equal(t, "5h", tiers[0].Window)
	// Use an absolute tolerance when checking floating-point percentage subtraction.
	require.InDelta(t, 5.0, tiers[0].UsedPercent, 1e-9)
	require.NotEmpty(t, tiers[0].ResetAt)
	require.Equal(t, "7d", tiers[1].Window)
	// Compare the weekly utilization with the same floating-point tolerance.
	require.InDelta(t, 3.0, tiers[1].UsedPercent, 1e-9)
	require.NotEmpty(t, tiers[1].ResetAt)
}

// TestParseMinimaxUsageTiers_LegacyCountFallback omits remaining-percentage
// fields and supplies remaining allowances inside *_usage_count fields. It
// checks that used percentages are computed by subtracting remaining counts
// from total allowances.
func TestParseMinimaxUsageTiers_LegacyCountFallback(t *testing.T) {
	t.Parallel()
	body := []byte(`{
		"model_remains": [
			{
				"model_name": "MiniMax-M2.5",
				"current_interval_total_count": 1500,
				"current_interval_usage_count": 1200,
				"end_time": 1796392048000,
				"current_weekly_total_count": 10000,
				"current_weekly_usage_count": 2500,
				"weekly_end_time": 1796918684000
			}
		]
	}`)
	tiers := ParseMinimaxUsageTiers(body)
	require.Len(t, tiers, 2)
	require.Equal(t, "5h", tiers[0].Window)
	// Check five-hour count conversion with an absolute floating-point tolerance.
	require.InDelta(t, 20.0, tiers[0].UsedPercent, 1e-9)
	require.Equal(t, "7d", tiers[1].Window)
	// Check weekly count conversion with the same floating-point tolerance.
	require.InDelta(t, 75.0, tiers[1].UsedPercent, 1e-9)
}

// TestParseMinimaxUsageTiers_NullPercentageFallsBackToLegacyCounts supplies
// explicit JSON null values on remaining-percent fields alongside valid legacy
// counts. It checks that null percentage fields fall through to count-based
// utilization instead of failing window validation.
func TestParseMinimaxUsageTiers_NullPercentageFallsBackToLegacyCounts(t *testing.T) {
	t.Parallel()
	body := []byte(`{
		"model_remains": [
			{
				"model_name": "MiniMax-M2.5",
				"current_interval_remaining_percent": null,
				"current_interval_total_count": 1000,
				"current_interval_usage_count": 700,
				"current_weekly_remaining_percent": null,
				"current_weekly_total_count": 5000,
				"current_weekly_usage_count": 4000
			}
		]
	}`)
	tiers := ParseMinimaxUsageTiers(body)
	require.Len(t, tiers, 2)
	// Check five-hour fallback utilization within floating-point tolerance.
	require.InDelta(t, 30.0, tiers[0].UsedPercent, 1e-9)
	// Check weekly fallback utilization within floating-point tolerance.
	require.InDelta(t, 20.0, tiers[1].UsedPercent, 1e-9)
}

// TestParseMinimaxUsageTiers_ClampsHighRemainderAndPreservesOveruse supplies a
// remaining percentage above one hundred and a negative weekly remainder. It
// checks that excess remainder floors utilization at zero while negative
// remainder preserves over-100% utilization for threshold evaluation.
func TestParseMinimaxUsageTiers_ClampsHighRemainderAndPreservesOveruse(t *testing.T) {
	t.Parallel()
	body := []byte(`{
		"model_remains": [
			{
				"model_name": "general",
				"current_interval_remaining_percent": 108,
				"current_weekly_remaining_percent": -12
			}
		]
	}`)
	tiers := ParseMinimaxUsageTiers(body)
	require.Len(t, tiers, 2)
	// Floor derived utilization at zero within floating-point comparison tolerance.
	require.InDelta(t, 0.0, tiers[0].UsedPercent, 1e-9)
	// Preserve overuse above one hundred percent within floating-point tolerance.
	require.InDelta(t, 112.0, tiers[1].UsedPercent, 1e-9)
}

// TestMinimaxCodingUsageAdapter_QueryStatusCodes exercises HTTP 200 responses
// carrying MiniMax base_resp status codes across credential, plan-type, rate-limit,
// and malformed payloads. It checks that each error code maps to the expected
// shared usage error and strips /v1 or /anthropic suffixes onto /v1/coding_plan/remains.
func TestMinimaxCodingUsageAdapter_QueryStatusCodes(t *testing.T) {
	t.Parallel()
	adapter := &MinimaxCodingUsageAdapter{}
	require.Equal(t, usageview.UpstreamUsageAdapterMinimaxCoding, adapter.Name())

	tests := []struct {
		name       string // scenario name
		baseURL    string // configured provider base URL
		httpStatus int    // upstream HTTP status code
		body       string // upstream JSON response payload
		wantErr    error  // expected classified usage error
	}{
		{
			name:       "payg key rejected with 2057",
			baseURL:    "https://api.minimaxi.com/v1",
			httpStatus: http.StatusOK,
			body:       `{"base_resp":{"status_code":2057,"status_msg":"not token plan token"}}`,
			wantErr:    usageview.ErrUpstreamUsageAuthFailed,
		},
		{
			name:       "invalid api key 2049 on anthropic root",
			baseURL:    "https://api.minimax.io/anthropic",
			httpStatus: http.StatusOK,
			body:       `{"base_resp":{"status_code":2049,"status_msg":"invalid api key"}}`,
			wantErr:    usageview.ErrUpstreamUsageAuthFailed,
		},
		{
			name:       "missing auth 1004",
			baseURL:    "https://api.minimaxi.com/v1",
			httpStatus: http.StatusOK,
			body:       `{"base_resp":{"status_code":1004,"status_msg":"login fail"}}`,
			wantErr:    usageview.ErrUpstreamUsageAuthFailed,
		},
		{
			name:       "rate limited 1002",
			baseURL:    "https://api.minimaxi.com/v1",
			httpStatus: http.StatusOK,
			body:       `{"base_resp":{"status_code":1002,"status_msg":"rate limit"}}`,
			wantErr:    usageview.ErrUpstreamUsageRateLimited,
		},
		{
			name:       "missing base_resp status_code",
			baseURL:    "https://api.minimaxi.com/v1",
			httpStatus: http.StatusOK,
			body:       `{"model_remains":[]}`,
			wantErr:    usageview.ErrUpstreamUsageInvalidResponse,
		},
		{
			name:       "empty model_remains on success status",
			baseURL:    "https://api.minimaxi.com/v1",
			httpStatus: http.StatusOK,
			body:       `{"model_remains":[],"base_resp":{"status_code":0,"status_msg":"success"}}`,
			wantErr:    usageview.ErrUpstreamUsageInvalidResponse,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var gotPath, gotAuth string
			req := &usagecontract.Request{
				BaseURL:      tt.baseURL,
				APIKey:       "test-cp-token",
				Context:      func(ctx context.Context) context.Context { return ctx },
				ApplyHeaders: func(h http.Header) {},
				Do: func(r *http.Request) (*http.Response, error) {
					gotPath = r.URL.Path
					gotAuth = r.Header.Get("Authorization")
					return &http.Response{
						StatusCode: tt.httpStatus,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(tt.body)),
					}, nil
				},
			}
			_, err := adapter.Query(context.Background(), req)
			require.ErrorIs(t, err, tt.wantErr)
			require.Equal(t, "/v1/coding_plan/remains", gotPath)
			require.Equal(t, "Bearer test-cp-token", gotAuth)
		})
	}
}
