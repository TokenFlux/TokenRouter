package usage

import (
	"context"
	"slices"
	"strings"
	"time"
)

// group_model_metrics.go defines per-group model runtime-metric queries, results,
// and shared snapshot caching for marketplace performance charts.
// Marketplace clients inspect latency, throughput, cache efficiency, and total
// duration trends for one visible group and model across a caller-selected time
// range. Results summarize weighted averages over the full window alongside
// local-timezone hourly or daily buckets while omitting exact request counts
// from public HTTP consumers.
//
// Cache keys normalize candidate model names and truncate UTC range endpoints to
// whole minutes so concurrent visitors viewing the same group model share a
// sixty-second querycache snapshot and singleflight load. Missing reader
// capabilities return an empty zero-sample result rather than failing callers
// wired with lightweight repositories.

const (
	// groupModelMetricsCacheTTL bounds how long shared marketplace runtime-metric
	// snapshots remain reusable before querycache reloads them.
	groupModelMetricsCacheTTL = 60 * time.Second
)

// GroupModelMetricsQuery specifies the group, candidate internal models, time
// window, bucket granularity, and reporting timezone for a runtime-metrics read.
type GroupModelMetricsQuery struct {
	GroupID int64 // target routing group identifier
	// Models holds deduplicated internal model names associated with one public
	// marketplace model card, including any group-mapped target name.
	Models      []string  // candidate normalized model names
	StartTime   time.Time // inclusive range start instant
	EndTime     time.Time // exclusive range end instant
	Granularity string    // requested bucket granularity: hour or day
	Timezone    string    // reporting IANA timezone name
}

// GroupModelMetricsSummary holds weighted averages and internal
// sample counts for a time bucket or the entire window.
type GroupModelMetricsSummary struct {
	// SampleCount records matching user requests for this interval. Public
	// marketplace adapters convert it to a low-sample flag without exposing the
	// numeric count.
	SampleCount         int64    // total matching user requests
	TTFTSampleCount     int64    // eligible first-token observations
	TPSSampleCount      int64    // eligible streaming speed observations
	DurationSampleCount int64    // non-null durations
	TotalInputTokens    int64    // ordinary input plus cache writes and reads
	AvgTTFTMs           *float64 // sample-weighted TTFT average in ms
	AvgTPS              *float64 // sample-weighted TPS average
	AvgCacheHitRate     *float64 // token-weighted cache hit percentage
	AvgDurationMs       *float64 // sample-weighted total duration in ms
}

// GroupModelMetricsPoint holds one local-timezone bucket's weighted runtime
// averages. Absent measurements stay nil so charts distinguish idle periods from
// measured zeros.
type GroupModelMetricsPoint struct {
	Bucket                   string // formatted local bucket timestamp key
	GroupModelMetricsSummary        // averages and weights for this bucket
}

// GroupModelMetricsResult pairs period-wide weighted averages with ordered
// bucket points for one group and model query.
type GroupModelMetricsResult struct {
	Summary GroupModelMetricsSummary // period-wide weighted averages
	Points  []GroupModelMetricsPoint // ordered local-timezone bucket averages
}

// GroupModelMetricsReader loads hourly or daily runtime-metric trends for one
// group and candidate model list from persistent usage storage.
type GroupModelMetricsReader interface {
	// GetGroupModelMetrics returns period-wide and per-bucket weighted averages
	// over [query.StartTime, query.EndTime) in query.Timezone. Implementations
	// prefer hourly rollups when covered and fall back to bounded raw scans for
	// uncovered edges.
	GetGroupModelMetrics(ctx context.Context, query GroupModelMetricsQuery) (*GroupModelMetricsResult, error)
}

// GroupModelMetricsAggregationRepository refreshes hourly group-model metric
// rollups independently during reverse historical backfill.
type GroupModelMetricsAggregationRepository interface {
	// AggregateGroupModelMetricsHourlyRange replaces affected UTC hourly rows in
	// usage_group_model_metrics_hourly for [start, end). Empty or reversed ranges
	// return nil without modifying stored rows.
	AggregateGroupModelMetricsHourlyRange(ctx context.Context, start, end time.Time) error
}

// groupModelMetricsCacheKey identifies one shared marketplace runtime-metric
// query in querycache.
type groupModelMetricsCacheKey struct {
	GroupID     int64    `json:"group_id"`    // target routing group identifier
	Models      []string `json:"models"`      // sorted deduplicated candidate models
	StartTime   string   `json:"start_time"`  // UTC start rounded to minute
	EndTime     string   `json:"end_time"`    // UTC end rounded to minute
	Granularity string   `json:"granularity"` // hour or day bucket label
	Timezone    string   `json:"timezone"`    // reporting IANA timezone name
}

// GetGroupModelMetricsCached returns shared-loaded runtime metrics for one group
// and candidate model list using a sixty-second querycache snapshot. Callers
// validate group visibility and time bounds before invoking this method.
//
// Model names are trimmed, deduplicated, and sorted so equivalent model sets
// reuse the same cache entry, while UTC bounds truncate to whole minutes to
// coalesce nearby sliding-window requests. An empty model list, nonincreasing
// range, or repository without GroupModelMetricsReader support returns an empty
// result without error. Returned structs and slices are independently cloned by
// querycache so callers can mask disabled metrics safely.
func (h *DashboardService) GetGroupModelMetricsCached(ctx context.Context, query GroupModelMetricsQuery) (*GroupModelMetricsResult, bool, error) {
	models := normalizeGroupModelNames(query.Models)
	if h == nil || query.GroupID <= 0 || len(models) == 0 || !query.EndTime.After(query.StartTime) {
		return &GroupModelMetricsResult{Points: []GroupModelMetricsPoint{}}, false, nil
	}
	reader, ok := h.usageRepo.(GroupModelMetricsReader)
	if !ok {
		return &GroupModelMetricsResult{Points: []GroupModelMetricsPoint{}}, false, nil
	}
	granularity := strings.TrimSpace(strings.ToLower(query.Granularity))
	if granularity != "day" {
		granularity = "hour"
	}
	tz := strings.TrimSpace(query.Timezone)
	if tz == "" {
		tz = h.calendar.Location().String()
	}
	normalized := GroupModelMetricsQuery{
		GroupID:     query.GroupID,
		Models:      models,
		StartTime:   query.StartTime.UTC(),
		EndTime:     query.EndTime.UTC(),
		Granularity: granularity,
		Timezone:    tz,
	}
	// Truncate UTC bounds to minute precision in the cache key so concurrent
	// sliding-window marketplace requests share one snapshot and singleflight load.
	key := mustMarshalDashboardCacheKey(groupModelMetricsCacheKey{
		GroupID:     normalized.GroupID,
		Models:      normalized.Models,
		StartTime:   normalized.StartTime.Truncate(time.Minute).Format(time.RFC3339),
		EndTime:     normalized.EndTime.Truncate(time.Minute).Format(time.RFC3339),
		Granularity: normalized.Granularity,
		Timezone:    normalized.Timezone,
	})
	entry, hit, err := h.queryCaches.groupModelMetrics.GetOrLoadContext(ctx, key, func(shared context.Context) (any, error) {
		return reader.GetGroupModelMetrics(shared, normalized)
	})
	if err != nil {
		return nil, hit, err
	}
	result, err := snapshotPayloadAs[*GroupModelMetricsResult](entry.Payload)
	if err != nil {
		return nil, hit, err
	}
	if result == nil {
		return &GroupModelMetricsResult{Points: []GroupModelMetricsPoint{}}, hit, nil
	}
	return result, hit, nil
}

// normalizeGroupModelNames trims whitespace, drops empty strings, deduplicates,
// and sorts model identifiers so equivalent query sets produce identical cache
// keys and deterministic SQL arguments.
func normalizeGroupModelNames(models []string) []string {
	if len(models) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(models))
	out := make([]string, 0, len(models))
	for _, raw := range models {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	slices.Sort(out)
	return out
}
