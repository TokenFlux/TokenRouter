package routing

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// marketplace_metrics.go enforces per-group metric visibility, group access,
// and model membership before loading on-demand runtime metric curves for the
// model marketplace.
// Administrators opt each group into specific metrics (TTFT, TPS, cache hit
// rate, and average duration) via routing_policy.features_config. Unconfigured
// groups expose no runtime metrics by default so existing groups never publish
// latency or cache statistics without explicit approval.
//
// Querying a group's model metrics validates group visibility under the
// caller's MarketplaceAccess, confirms the requested public model belongs to
// that group's requestable catalog or enabled standalone DeepSeek tools,
// resolves any configured group model mapping target into candidate internal
// model names, and masks disabled metrics before returning weighted averages.
// Exact sample counts remain internal and surface only as low-sample hints.

const (
	// FeatureKeyMarketplaceRuntimeMetrics stores per-group boolean switches for
	// marketplace runtime metrics under routing_policy.features_config.
	FeatureKeyMarketplaceRuntimeMetrics = "marketplace_runtime_metrics"

	// MarketplaceMetricTTFT selects average streaming time-to-first-token (ms).
	MarketplaceMetricTTFT MarketplaceRuntimeMetric = "ttft"
	// MarketplaceMetricTPS selects average streaming output tokens per second.
	MarketplaceMetricTPS MarketplaceRuntimeMetric = "tps"
	// MarketplaceMetricCacheHitRate selects token-weighted input cache hit rate.
	MarketplaceMetricCacheHitRate MarketplaceRuntimeMetric = "cache_hit_rate"
	// MarketplaceMetricAvgDuration selects average total request duration (ms).
	MarketplaceMetricAvgDuration MarketplaceRuntimeMetric = "avg_duration"
)

// marketplaceRuntimeMetricOrder defines canonical display and serialization
// order for per-group runtime metric keys.
var marketplaceRuntimeMetricOrder = []MarketplaceRuntimeMetric{
	MarketplaceMetricTTFT,
	MarketplaceMetricTPS,
	MarketplaceMetricCacheHitRate,
	MarketplaceMetricAvgDuration,
}

// MarketplaceRuntimeMetric identifies one runtime quality metric exposed on
// marketplace model cards and detail dialogs.
type MarketplaceRuntimeMetric string

// MarketplaceRuntimeMetricsQuery identifies one group, candidate internal
// models, UTC bounds, bucket granularity, and reporting timezone for storage
// lookup.
type MarketplaceRuntimeMetricsQuery struct {
	GroupID     int64     // visible group identifier
	Models      []string  // normalized candidate internal model names
	StartTime   time.Time // inclusive UTC window start
	EndTime     time.Time // exclusive UTC window end
	Granularity string    // hour or day bucket precision
	Timezone    string    // reporting IANA timezone name
}

// MarketplaceRuntimeMetricsRequest holds validated caller inputs for one
// marketplace model metrics lookup.
type MarketplaceRuntimeMetricsRequest struct {
	GroupID     int64     // target visible group ID
	Model       string    // public marketplace model ID
	StartTime   time.Time // inclusive UTC window start
	EndTime     time.Time // exclusive UTC window end
	Granularity string    // hour or day bucket precision
	Timezone    string    // reporting IANA timezone name
}

// MarketplaceRuntimeMetricsSummary covers a single bucket or the whole window.
// Only the unmasked storage snapshot carries counts and token weights.
type MarketplaceRuntimeMetricsSummary struct {
	SampleCount         int64                      // matching user requests
	TTFTSampleCount     int64                      // eligible first-token observations
	TPSSampleCount      int64                      // eligible streaming speed observations
	DurationSampleCount int64                      // non-null durations
	TotalInputTokens    int64                      // ordinary input plus cache writes and reads
	LowSampleMetrics    []MarketplaceRuntimeMetric // enabled measurements with insufficient data
	AvgTTFTMs           *float64                   // sample-weighted TTFT average in ms
	AvgTPS              *float64                   // sample-weighted TPS average
	AvgCacheHitRate     *float64                   // token-weighted cache hit percentage
	AvgDurationMs       *float64                   // sample-weighted total duration in ms
}

// MarketplaceRuntimeMetricsPoint holds one local-timezone bucket's weighted
// averages; absent measurements remain nil.
type MarketplaceRuntimeMetricsPoint struct {
	Bucket                           string // formatted local bucket timestamp key
	MarketplaceRuntimeMetricsSummary        // weighted observations for this bucket
}

// MarketplaceRuntimeMetricsSnapshot carries raw unmasked storage averages for
// one group-model metrics lookup.
type MarketplaceRuntimeMetricsSnapshot struct {
	Summary MarketplaceRuntimeMetricsSummary // unmasked period averages
	Points  []MarketplaceRuntimeMetricsPoint // unmasked ordered bucket averages
}

// MarketplaceRuntimeMetricsResult carries masked public runtime metrics for one
// visible group and model.
type MarketplaceRuntimeMetricsResult struct {
	GroupID        int64                            // authorized group identifier
	Model          string                           // public marketplace model identifier
	StartTime      time.Time                        // applied inclusive UTC start
	EndTime        time.Time                        // applied exclusive UTC end
	Granularity    string                           // applied bucket precision
	Timezone       string                           // applied reporting IANA timezone
	EnabledMetrics []MarketplaceRuntimeMetric       // group-enabled metrics in display order
	LowSample      bool                             // nonempty window below the site request minimum
	Summary        MarketplaceRuntimeMetricsSummary // masked period weighted averages
	Points         []MarketplaceRuntimeMetricsPoint // masked ordered bucket averages
}

// MarketplaceRuntimeMetricsReader loads unmasked runtime-metric snapshots for
// authorized marketplace queries.
type MarketplaceRuntimeMetricsReader interface {
	// GetGroupModelMetrics returns cached or queried runtime averages for one
	// group and candidate internal model list. Implementations return independent
	// copies so routing can mask disabled metrics without mutating shared cache
	// entries.
	GetGroupModelMetrics(ctx context.Context, query MarketplaceRuntimeMetricsQuery) (*MarketplaceRuntimeMetricsSnapshot, error)
}

// EnabledMarketplaceRuntimeMetrics returns the group's explicitly enabled
// runtime metric keys in canonical order. Missing configuration, nil maps,
// unknown keys, and non-boolean values remain disabled by default so groups opt
// in explicitly.
func EnabledMarketplaceRuntimeMetrics(features map[string]any) []MarketplaceRuntimeMetric {
	if len(features) == 0 {
		return nil
	}
	raw, exists := features[FeatureKeyMarketplaceRuntimeMetrics]
	if !exists || raw == nil {
		return nil
	}
	var out []MarketplaceRuntimeMetric
	switch typed := raw.(type) {
	case map[string]bool:
		for _, metric := range marketplaceRuntimeMetricOrder {
			if typed[string(metric)] {
				out = append(out, metric)
			}
		}
	case map[string]any:
		for _, metric := range marketplaceRuntimeMetricOrder {
			if enabled, ok := typed[string(metric)].(bool); ok && enabled {
				out = append(out, metric)
			}
		}
	}
	return out
}

// GetPublicModelRuntimeMetrics loads runtime metrics for a publicly visible,
// non-exclusive group and requestable model. Zero-value access ensures public
// callers cannot inspect exclusive groups.
func (s *Marketplace) GetPublicModelRuntimeMetrics(ctx context.Context, req MarketplaceRuntimeMetricsRequest) (*MarketplaceRuntimeMetricsResult, error) {
	return s.GetVisibleModelRuntimeMetrics(ctx, MarketplaceAccess{}, req)
}

// GetVisibleModelRuntimeMetrics verifies group visibility, enabled metrics, and
// model membership before reading and masking runtime metrics for one group and
// model. Callers populate access from trusted account permissions; zero access
// restricts lookups to public non-exclusive groups.
//
// Ineligible groups, disabled group metrics, and models absent from the group's
// requestable catalog all return NotFound so callers cannot distinguish hidden
// exclusive groups from unavailable models. Group model mappings add their
// mapped target to the candidate query list so aliased models match recorded
// usage logs.
func (s *Marketplace) GetVisibleModelRuntimeMetrics(ctx context.Context, access MarketplaceAccess, req MarketplaceRuntimeMetricsRequest) (*MarketplaceRuntimeMetricsResult, error) {
	if s == nil || s.groups == nil {
		return nil, apperror.NotFound("MARKETPLACE_METRICS_UNAVAILABLE", "Runtime metrics are unavailable")
	}
	modelID := strings.TrimSpace(req.Model)
	if req.GroupID <= 0 || modelID == "" || !req.EndTime.After(req.StartTime) {
		return nil, apperror.BadRequest("INVALID_METRICS_QUERY", "Invalid runtime metrics query")
	}

	group, err := s.findVisibleGroup(ctx, access, req.GroupID)
	if err != nil {
		return nil, err
	}
	if group == nil {
		return nil, apperror.NotFound("MARKETPLACE_METRICS_UNAVAILABLE", "Runtime metrics are unavailable")
	}

	enabled := EnabledMarketplaceRuntimeMetrics(group.RoutingPolicy.FeaturesConfig)
	if len(enabled) == 0 {
		return nil, apperror.NotFound("MARKETPLACE_METRICS_DISABLED", "Runtime metrics are disabled for this group")
	}

	admitted, err := s.isMarketplaceModelAdmitted(ctx, group, modelID)
	if err != nil {
		return nil, err
	}
	if !admitted {
		return nil, apperror.NotFound("MARKETPLACE_MODEL_NOT_FOUND", "Model is not available in this group")
	}

	candidates := resolveGroupMetricModelCandidates(group, modelID)
	tz := strings.TrimSpace(req.Timezone)
	if tz == "" {
		tz = strings.TrimSpace(s.options.Timezone)
	}
	if tz == "" {
		tz = "UTC"
	}
	granularity := strings.TrimSpace(strings.ToLower(req.Granularity))
	if granularity != "day" {
		granularity = "hour"
	}

	result := &MarketplaceRuntimeMetricsResult{
		GroupID:        group.ID,
		Model:          modelID,
		StartTime:      req.StartTime.UTC(),
		EndTime:        req.EndTime.UTC(),
		Granularity:    granularity,
		Timezone:       tz,
		EnabledMetrics: enabled,
		Points:         []MarketplaceRuntimeMetricsPoint{},
	}
	if s.options.RuntimeMetrics == nil {
		return result, nil
	}

	snapshot, err := s.options.RuntimeMetrics.GetGroupModelMetrics(ctx, MarketplaceRuntimeMetricsQuery{
		GroupID:     group.ID,
		Models:      candidates,
		StartTime:   result.StartTime,
		EndTime:     result.EndTime,
		Granularity: granularity,
		Timezone:    tz,
	})
	if err != nil {
		return nil, fmt.Errorf("load marketplace runtime metrics: %w", err)
	}
	if snapshot == nil {
		return result, nil
	}

	// Read thresholds once after loading the cached, policy-independent snapshot.
	thresholds := s.runtimeMetricThresholds(ctx)
	result.LowSample = snapshot.Summary.SampleCount > 0 && snapshot.Summary.SampleCount < int64(thresholds.MarketplaceMetricsMinSamples)
	result.Summary = thresholds.maskRuntimeMetrics(snapshot.Summary, enabled)
	result.Points = make([]MarketplaceRuntimeMetricsPoint, 0, len(snapshot.Points))
	for _, point := range snapshot.Points {
		result.Points = append(result.Points, MarketplaceRuntimeMetricsPoint{
			Bucket:                           point.Bucket,
			MarketplaceRuntimeMetricsSummary: thresholds.maskRuntimeMetrics(point.MarketplaceRuntimeMetricsSummary, enabled),
		})
	}
	return result, nil
}

// findVisibleGroup locates groupID among active groups that have active
// providers and satisfy access visibility rules. Absent or unauthorized groups
// return nil without error so callers emit a uniform NotFound response.
func (s *Marketplace) findVisibleGroup(ctx context.Context, access MarketplaceAccess, groupID int64) (*Group, error) {
	groups, err := s.groups.ListActive(ctx)
	if err != nil {
		return nil, fmt.Errorf("list active groups: %w", err)
	}
	allowed := make(map[int64]struct{}, len(access.AllowedGroups))
	for _, id := range access.AllowedGroups {
		allowed[id] = struct{}{}
	}
	disabledPublic := make(map[int64]struct{}, len(access.DisabledPublicGroups))
	for _, id := range access.DisabledPublicGroups {
		disabledPublic[id] = struct{}{}
	}
	for i := range groups {
		group := &groups[i]
		if group.ID != groupID {
			continue
		}
		if group.ActiveProviderCount <= 0 {
			return nil, nil
		}
		if group.IsExclusive {
			if _, ok := allowed[group.ID]; !ok {
				return nil, nil
			}
		} else {
			if _, denied := disabledPublic[group.ID]; denied {
				return nil, nil
			}
		}
		copyGroup := *group
		return &copyGroup, nil
	}
	return nil, nil
}

// isMarketplaceModelAdmitted reports whether modelID appears in group's
// requestable model catalog or enabled standalone DeepSeek tool cards.
func (s *Marketplace) isMarketplaceModelAdmitted(ctx context.Context, group *Group, modelID string) (bool, error) {
	if s.requestable.Attributes != nil && ModelAttributesFromContext(ctx) == nil {
		ctx = WithModelAttributes(ctx, s.requestable.Attributes)
	}
	models, err := s.resolveGroupModels(ctx, group)
	if err != nil {
		return false, err
	}
	for i := range models {
		if models[i].ID == modelID {
			return true, nil
		}
	}
	toolSpecs := enabledDeepSeekToolSpecs(s.groupWithPolicyForTools(ctx, group), s.groupProvidersForTools(ctx, group.ID))
	for i := range toolSpecs {
		if toolSpecs[i].ID == modelID {
			return true, nil
		}
	}
	return false, nil
}

// resolveGroupMetricModelCandidates returns the public model ID and, when group
// model mapping rewrites it, the mapped internal model name recorded in
// usage_logs.model.
func resolveGroupMetricModelCandidates(group *Group, modelID string) []string {
	candidates := []string{modelID}
	if group == nil {
		return candidates
	}
	policy := &GroupPolicyView{GroupRoutingPolicy: group.RoutingPolicy}
	if mapped := strings.TrimSpace(policy.ResolveModel(modelID)); mapped != "" && mapped != modelID {
		candidates = append(candidates, mapped)
	}
	return candidates
}

// runtimeMetricThresholds reads both limits together. Unavailable settings
// fall back to the same defaults as the administrator form.
func (s *Marketplace) runtimeMetricThresholds(ctx context.Context) *AdminSettings {
	if s.settings == nil {
		return ReadAdminSettings(nil)
	}
	values, err := s.settings.GetMultiple(ctx, []string{SettingKeyMarketplaceMetricsMinSamples, SettingKeyMarketplaceMetricsMinInputTokens})
	if err != nil {
		if s.options.Warn != nil {
			s.options.Warn("failed to read marketplace sample thresholds", "error", err)
		}
		return ReadAdminSettings(nil)
	}
	return ReadAdminSettings(values)
}

// maskRuntimeMetrics evaluates each enabled value against its own denominator.
// The result never retains raw weights, hidden metrics or flags for absent data.
// @project-doc docs/interfaces/model_catalog_and_marketplace.md#marketplace_runtime_metrics
func (s *AdminSettings) maskRuntimeMetrics(raw MarketplaceRuntimeMetricsSummary, enabled []MarketplaceRuntimeMetric) MarketplaceRuntimeMetricsSummary {
	var out MarketplaceRuntimeMetricsSummary
	minSamples := int64(s.MarketplaceMetricsMinSamples)
	for _, metric := range enabled {
		var low bool
		switch metric {
		case MarketplaceMetricTTFT:
			out.AvgTTFTMs = raw.AvgTTFTMs
			low = raw.AvgTTFTMs != nil && raw.TTFTSampleCount < minSamples
		case MarketplaceMetricTPS:
			out.AvgTPS = raw.AvgTPS
			low = raw.AvgTPS != nil && raw.TPSSampleCount < minSamples
		case MarketplaceMetricCacheHitRate:
			out.AvgCacheHitRate = raw.AvgCacheHitRate
			low = raw.AvgCacheHitRate != nil && (raw.SampleCount < minSamples || raw.TotalInputTokens < int64(s.MarketplaceMetricsMinInputTokens))
		case MarketplaceMetricAvgDuration:
			out.AvgDurationMs = raw.AvgDurationMs
			low = raw.AvgDurationMs != nil && raw.DurationSampleCount < minSamples
		}
		if low {
			out.LowSampleMetrics = append(out.LowSampleMetrics, metric)
		}
	}
	return out
}
