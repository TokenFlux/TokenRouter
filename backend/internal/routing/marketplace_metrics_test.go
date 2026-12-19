package routing

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
)

// marketplace_metrics_test.go verifies opt-in per-group runtime metric policy
// parsing, group visibility enforcement, model membership checks, model mapping
// candidate expansion, metric masking, and low-sample flagging.

// stubMarketplaceMetricsGroups serves static active groups for metrics tests.
type stubMarketplaceMetricsGroups struct {
	groups []Group
}

// stubMarketplaceMetricsModels resolves fixed requestable models per group.
type stubMarketplaceMetricsModels struct {
	byGroup map[int64][]RequestableModel
}

// stubMarketplaceRuntimeMetricsReader captures the resolved query and returns a
// fixed snapshot.
type stubMarketplaceRuntimeMetricsReader struct {
	lastQuery MarketplaceRuntimeMetricsQuery
	snapshot  *MarketplaceRuntimeMetricsSnapshot
}

// stubMetricThresholds simulates settings reads between requests for a cached snapshot.
type stubMetricThresholds map[string]string

// ListActive returns the configured static groups.
func (s stubMarketplaceMetricsGroups) ListActive(_ context.Context) ([]Group, error) {
	return s.groups, nil
}

// Prefetch reports that shared provider prefetch is unused in this double.
func (s stubMarketplaceMetricsModels) Prefetch(_ context.Context) ([]CatalogueProvider, bool, error) {
	return nil, false, nil
}

// ResolveRequestableModels returns the fixture models for the requested group.
func (s stubMarketplaceMetricsModels) ResolveRequestableModels(_ context.Context, groupID *int64, _ string) RequestableModelsResult {
	if groupID == nil {
		return RequestableModelsResult{}
	}
	return RequestableModelsResult{Models: s.byGroup[*groupID]}
}

// GetGroupModelMetrics records the incoming query and returns the fixture
// snapshot.
func (s *stubMarketplaceRuntimeMetricsReader) GetGroupModelMetrics(_ context.Context, query MarketplaceRuntimeMetricsQuery) (*MarketplaceRuntimeMetricsSnapshot, error) {
	s.lastQuery = query
	return s.snapshot, nil
}

// TestEnabledMarketplaceRuntimeMetricsDefaultsToDisabled checks that missing,
// empty, or malformed feature configs enable zero metrics while valid boolean
// entries preserve canonical display order.
func TestEnabledMarketplaceRuntimeMetricsDefaultsToDisabled(t *testing.T) {
	require.Empty(t, EnabledMarketplaceRuntimeMetrics(nil))
	require.Empty(t, EnabledMarketplaceRuntimeMetrics(map[string]any{}))
	require.Empty(t, EnabledMarketplaceRuntimeMetrics(map[string]any{
		FeatureKeyMarketplaceRuntimeMetrics: "invalid",
	}))
	require.Empty(t, EnabledMarketplaceRuntimeMetrics(map[string]any{
		FeatureKeyMarketplaceRuntimeMetrics: map[string]any{
			"ttft": "true",
			"tps":  false,
		},
	}))

	enabled := EnabledMarketplaceRuntimeMetrics(map[string]any{
		FeatureKeyMarketplaceRuntimeMetrics: map[string]any{
			"avg_duration":   true,
			"ttft":           true,
			"tps":            false,
			"cache_hit_rate": true,
			"unknown_metric": true,
		},
	})
	require.Equal(t, []MarketplaceRuntimeMetric{
		MarketplaceMetricTTFT,
		MarketplaceMetricCacheHitRate,
		MarketplaceMetricAvgDuration,
	}, enabled)
}

// TestMarketplaceGetVisibleModelRuntimeMetricsEnforcesAccessAndMasking verifies
// that exclusive groups require grants, disabled metrics are stripped from
// summary and points, group model mappings add their target to query candidates,
// and small non-empty windows set LowSample without exposing raw counts.
func TestMarketplaceGetVisibleModelRuntimeMetricsEnforcesAccessAndMasking(t *testing.T) {
	ttft := 510.2
	tps := 72.4
	hit := 81.5
	dur := 3200.0
	reader := &stubMarketplaceRuntimeMetricsReader{
		snapshot: &MarketplaceRuntimeMetricsSnapshot{
			Summary: MarketplaceRuntimeMetricsSummary{
				SampleCount: 6, TTFTSampleCount: 5, TPSSampleCount: 3, DurationSampleCount: 6, TotalInputTokens: 10000,
				AvgTTFTMs:       &ttft,
				AvgTPS:          &tps,
				AvgCacheHitRate: &hit,
				AvgDurationMs:   &dur,
			},
			Points: []MarketplaceRuntimeMetricsPoint{
				{
					Bucket: "2026-12-07 10:00",
					MarketplaceRuntimeMetricsSummary: MarketplaceRuntimeMetricsSummary{
						SampleCount: 4, TTFTSampleCount: 4, TPSSampleCount: 2, DurationSampleCount: 4, TotalInputTokens: 8489,
						AvgTTFTMs:       &ttft,
						AvgTPS:          &tps,
						AvgCacheHitRate: &hit,
						AvgDurationMs:   &dur,
					},
				},
			},
		},
	}

	groups := stubMarketplaceMetricsGroups{
		groups: []Group{
			{
				ID:                  10,
				Name:                "PublicMapped",
				Status:              StatusActive,
				ActiveProviderCount: 1,
				RoutingPolicy: accessview.GroupRoutingPolicy{
					Enabled:      true,
					ModelMapping: map[string]string{"public-alias": "internal-target"},
					FeaturesConfig: map[string]any{
						FeatureKeyMarketplaceRuntimeMetrics: map[string]any{
							"ttft":           true,
							"cache_hit_rate": true,
						},
					},
				},
			},
			{
				ID:                  11,
				Name:                "DisabledGroup",
				Status:              StatusActive,
				ActiveProviderCount: 1,
			},
			{
				ID:                  12,
				Name:                "ExclusiveGroup",
				Status:              StatusActive,
				IsExclusive:         true,
				ActiveProviderCount: 1,
				RoutingPolicy: accessview.GroupRoutingPolicy{
					FeaturesConfig: map[string]any{
						FeatureKeyMarketplaceRuntimeMetrics: map[string]bool{
							"tps": true,
						},
					},
				},
			},
		},
	}
	models := stubMarketplaceMetricsModels{
		byGroup: map[int64][]RequestableModel{
			10: {{ID: "public-alias"}},
			11: {{ID: "m1"}},
			12: {{ID: "secret-model"}},
		},
	}

	mkt := NewMarketplace(groups, nil, models, RequestableResolver{}, nil, nil, nil, MarketplaceOptions{
		Timezone:       "UTC",
		RuntimeMetrics: reader,
	})
	start := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	// Unconfigured group has runtime metrics disabled by default.
	_, err := mkt.GetPublicModelRuntimeMetrics(context.Background(), MarketplaceRuntimeMetricsRequest{
		GroupID: 11, Model: "m1", StartTime: start, EndTime: end, Granularity: "hour",
	})
	require.Error(t, err)

	// Exclusive group is denied on public access.
	_, err = mkt.GetPublicModelRuntimeMetrics(context.Background(), MarketplaceRuntimeMetricsRequest{
		GroupID: 12, Model: "secret-model", StartTime: start, EndTime: end, Granularity: "hour",
	})
	require.Error(t, err)

	// Unknown model inside an enabled group is rejected.
	_, err = mkt.GetPublicModelRuntimeMetrics(context.Background(), MarketplaceRuntimeMetricsRequest{
		GroupID: 10, Model: "unlisted-model", StartTime: start, EndTime: end, Granularity: "hour",
	})
	require.Error(t, err)

	// Public group with mapping queries both alias and mapped target and masks disabled metrics.
	res, err := mkt.GetPublicModelRuntimeMetrics(context.Background(), MarketplaceRuntimeMetricsRequest{
		GroupID: 10, Model: "public-alias", StartTime: start, EndTime: end, Granularity: "hour", Timezone: "Asia/Shanghai",
	})
	require.NoError(t, err)
	require.Equal(t, []string{"public-alias", "internal-target"}, reader.lastQuery.Models)
	require.Equal(t, []MarketplaceRuntimeMetric{MarketplaceMetricTTFT, MarketplaceMetricCacheHitRate}, res.EnabledMetrics)
	require.False(t, res.LowSample)
	require.Empty(t, res.Summary.LowSampleMetrics)
	require.Zero(t, res.Summary.SampleCount)
	require.NotNil(t, res.Summary.AvgTTFTMs)
	require.NotNil(t, res.Summary.AvgCacheHitRate)
	require.Nil(t, res.Summary.AvgTPS)
	require.Nil(t, res.Summary.AvgDurationMs)
	require.Len(t, res.Points, 1)
	require.Nil(t, res.Points[0].AvgTPS)
	require.NotNil(t, res.Points[0].AvgTTFTMs)
	require.Equal(t, res.EnabledMetrics, res.Points[0].LowSampleMetrics)
	require.Zero(t, res.Points[0].SampleCount)
	require.Zero(t, res.Points[0].TotalInputTokens)
	require.Zero(t, res.Points[0].TPSSampleCount)

	// Authorized exclusive group succeeds with personal access.
	exRes, err := mkt.GetVisibleModelRuntimeMetrics(context.Background(), MarketplaceAccess{
		AllowedGroups: []int64{12},
	}, MarketplaceRuntimeMetricsRequest{
		GroupID: 12, Model: "secret-model", StartTime: start, EndTime: end, Granularity: "day",
	})
	require.NoError(t, err)
	require.Equal(t, []MarketplaceRuntimeMetric{MarketplaceMetricTPS}, exRes.EnabledMetrics)
	require.NotNil(t, exRes.Summary.AvgTPS)
	require.Nil(t, exRes.Summary.AvgTTFTMs)
	require.Equal(t, []MarketplaceRuntimeMetric{MarketplaceMetricTPS}, exRes.Summary.LowSampleMetrics)

	// Reuse the exact same snapshot while changing the site settings.
	values := stubMetricThresholds{SettingKeyMarketplaceMetricsMinSamples: "7", SettingKeyMarketplaceMetricsMinInputTokens: "0"}
	mkt.settings = values
	request := MarketplaceRuntimeMetricsRequest{GroupID: 10, Model: "public-alias", StartTime: start, EndTime: end}
	raised, err := mkt.GetPublicModelRuntimeMetrics(t.Context(), request)
	require.NoError(t, err)
	require.True(t, raised.LowSample)
	require.Equal(t, raised.EnabledMetrics, raised.Summary.LowSampleMetrics)
	values[SettingKeyMarketplaceMetricsMinSamples] = "0"
	off, err := mkt.GetPublicModelRuntimeMetrics(t.Context(), request)
	require.NoError(t, err)
	require.False(t, off.LowSample)
	require.Empty(t, off.Summary.LowSampleMetrics)
	require.Empty(t, off.Points[0].LowSampleMetrics)
	require.Equal(t, res.Summary.AvgCacheHitRate, off.Summary.AvgCacheHitRate)
}

// GetMultiple supplies only the requested keys.
func (s stubMetricThresholds) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	result := map[string]string{}
	for _, k := range keys {
		result[k] = s[k]
	}
	return result, nil
}

// TestMarketplaceMetricSampleThresholds covers exact limits, measured zeros,
// unavailable data, independently disabled limits and the two observed dips.
func TestMarketplaceMetricSampleThresholds(t *testing.T) {
	zero := 0.0
	raw := MarketplaceRuntimeMetricsSummary{
		SampleCount: 12, TotalInputTokens: 8489, TTFTSampleCount: 5, TPSSampleCount: 4, DurationSampleCount: 3,
		AvgTTFTMs: &zero, AvgTPS: &zero, AvgCacheHitRate: &zero, AvgDurationMs: &zero,
	}
	limits := ReadAdminSettings(nil)
	masked := limits.maskRuntimeMetrics(raw, marketplaceRuntimeMetricOrder)
	require.Equal(t, []MarketplaceRuntimeMetric{MarketplaceMetricTPS, MarketplaceMetricCacheHitRate, MarketplaceMetricAvgDuration}, masked.LowSampleMetrics)
	require.NotNil(t, masked.AvgCacheHitRate)
	raw.SampleCount = 5
	raw.TotalInputTokens = 10000
	raw.AvgTPS = nil
	raw.DurationSampleCount = 5
	require.Empty(t, limits.maskRuntimeMetrics(raw, marketplaceRuntimeMetricOrder).LowSampleMetrics)
	raw.SampleCount = 1
	raw.TotalInputTokens = 324098
	limits.MarketplaceMetricsMinInputTokens = 0
	require.Equal(t, []MarketplaceRuntimeMetric{MarketplaceMetricCacheHitRate}, limits.maskRuntimeMetrics(raw, marketplaceRuntimeMetricOrder).LowSampleMetrics)
	limits.MarketplaceMetricsMinSamples = 0
	limits.MarketplaceMetricsMinInputTokens = 400000
	require.Equal(t, []MarketplaceRuntimeMetric{MarketplaceMetricCacheHitRate}, limits.maskRuntimeMetrics(raw, marketplaceRuntimeMetricOrder).LowSampleMetrics)
	raw.AvgCacheHitRate = nil
	require.Empty(t, limits.maskRuntimeMetrics(raw, marketplaceRuntimeMetricOrder).LowSampleMetrics)
}
