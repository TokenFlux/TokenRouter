package ops

import (
	"context"
	"encoding/json"
	"time"

	"golang.org/x/sync/errgroup"

	infraerrors "github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/pkg/querycache"
)

// dashboard_snapshot.go loads dashboard components concurrently and caches
// complete snapshot generations.
// A dashboard snapshot combines overview, throughput, and error timelines into
// one cached generation. Each component query progresses independently, and the
// snapshot becomes available after all three complete successfully; their
// observations can still represent different database read times. A required
// query error cancels peer contexts and prevents publication after the
// remaining calls finish.
//
// The service cache holds generations for thirty seconds and coalesces
// concurrent misses through querycache.GetOrLoadContext. Preset windows
// (5m, 30m, 1h, 6h, 24h, 7d, 30d) align their cache-key endpoints down to the
// requested bucket width in UTC so rolling preset refreshes share cache entries
// and conditional ETags, while explicit ranges retain subsecond UTC endpoints.
// Cache keys include resolved QueryMode and normalized IgnoredStatusCodes.

const dashboardSnapshotCacheTTL = 30 * time.Second

type explicitDashboardSnapshotRangeKey struct{}

// DashboardSnapshot carries the three completed dashboard query results and
// their assembly timestamp.
type DashboardSnapshot struct {
	// GeneratedAt is set to UTC time after all three queries complete. Cache hits
	// retain that assembly timestamp, so it identifies the cached generation
	// rather than the current read.
	GeneratedAt string `json:"generated_at"` // RFC3339

	// Overview, ThroughputTrend, and ErrorTrend come from independently executed
	// service queries. The snapshot is published after all three return
	// successfully; optional overview diagnostics can still be absent under its
	// own read rules.
	// traffic and optional health overview
	Overview *OpsDashboardOverview `json:"overview"`
	// time-bucketed traffic observation results
	ThroughputTrend *OpsThroughputTrendResponse `json:"throughput_trend"`
	// time-bucketed error observation results
	ErrorTrend *OpsErrorTrendResponse `json:"error_trend"`
}

// opsDashboardSnapshotV2CacheKey encodes the supplied selections and resolved
// query policy used to reuse dashboard snapshots.
type opsDashboardSnapshotV2CacheKey struct {
	// StartTime and EndTime are bucket-aligned RFC3339 timestamps for preset
	// windows and exact UTC RFC3339Nano timestamps for explicit ranges.
	StartTime string `json:"start_time"`
	EndTime   string `json:"end_time"`
	Platform  string `json:"platform"`
	// GroupID is JSON-encoded by value when supplied and as null when nil.
	GroupID            *int64       `json:"group_id"`
	BucketSecond       int          `json:"bucket_second"`
	QueryMode          OpsQueryMode `json:"query_mode"`
	IgnoredStatusCodes []int        `json:"ignored_status_codes"`
}

// WithExplicitDashboardSnapshotRange marks ctx as carrying caller-supplied
// start_time/end_time bounds so CachedDashboardSnapshot preserves subsecond UTC
// cache-key precision even when the elapsed span matches a preset duration.
func WithExplicitDashboardSnapshotRange(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, explicitDashboardSnapshotRangeKey{}, true)
}

// CachedDashboardSnapshot returns a dashboard snapshot and whether a cached
// payload of that type was read. Completed generations are cached for thirty
// seconds and concurrent misses for the same key are coalesced via
// querycache.GetOrLoadContext.
//
// QueryMode and IgnoredStatusCodes are resolved onto an isolated filter copy
// before cache-key construction so policy toggles and custom exclusion lists
// never collide in cache. Preset windows align cache-key endpoints to
// bucketSeconds in UTC while executing queries with the caller's original
// window; explicit ranges (or ranges marked with
// WithExplicitDashboardSnapshotRange) retain RFC3339Nano UTC endpoints.
func (s *OpsService) CachedDashboardSnapshot(ctx context.Context, filter *OpsDashboardFilter, bucketSeconds int) (*DashboardSnapshot, bool, error) {
	if filter == nil {
		return nil, false, infraerrors.BadRequest("OPS_FILTER_REQUIRED", "filter is required")
	}
	s.snapshotOnce.Do(func() { s.snapshotCache = querycache.NewCache(dashboardSnapshotCacheTTL) })

	// Isolate pointer/slice references before resolving policy and entering a
	// shared singleflight load so a departing caller cannot mutate them.
	resolved := *filter
	if filter.GroupID != nil {
		groupID := *filter.GroupID
		resolved.GroupID = &groupID
	}
	s.resolveOpsQueryModeWithIgnoredStatusCodes(ctx, &resolved)

	cacheKey := buildDashboardSnapshotCacheKey(ctx, &resolved, bucketSeconds)
	entry, hit, err := s.snapshotCache.GetOrLoadContext(ctx, cacheKey, func(loadCtx context.Context) (any, error) {
		return s.loadDashboardSnapshot(loadCtx, &resolved, bucketSeconds)
	})
	if err != nil {
		return nil, false, err
	}
	if snapshot, valid := entry.Payload.(*DashboardSnapshot); valid {
		return snapshot, hit, nil
	}
	snapshot, err := s.loadDashboardSnapshot(ctx, &resolved, bucketSeconds)
	if err != nil {
		return nil, false, err
	}
	s.snapshotCache.SetNoReturn(cacheKey, snapshot)
	return snapshot, false, nil
}

func (s *OpsService) loadDashboardSnapshot(ctx context.Context, filter *OpsDashboardFilter, bucketSeconds int) (*DashboardSnapshot, error) {
	var (
		overview *OpsDashboardOverview
		trend    *OpsThroughputTrendResponse
		errTrend *OpsErrorTrendResponse
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		f := *filter
		result, err := s.GetDashboardOverview(gctx, &f)
		if err != nil {
			return err
		}
		overview = result
		return nil
	})
	g.Go(func() error {
		f := *filter
		result, err := s.GetThroughputTrend(gctx, &f, bucketSeconds)
		if err != nil {
			return err
		}
		trend = result
		return nil
	})
	g.Go(func() error {
		f := *filter
		result, err := s.GetErrorTrend(gctx, &f, bucketSeconds)
		if err != nil {
			return err
		}
		errTrend = result
		return nil
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return &DashboardSnapshot{
		GeneratedAt:     time.Now().UTC().Format(time.RFC3339),
		Overview:        overview,
		ThroughputTrend: trend,
		ErrorTrend:      errTrend,
	}, nil
}

func buildDashboardSnapshotCacheKey(ctx context.Context, filter *OpsDashboardFilter, bucketSeconds int) string {
	startUTC := filter.StartTime.UTC()
	endUTC := filter.EndTime.UTC()
	window := endUTC.Sub(startUTC)

	startKey := startUTC.Format(time.RFC3339Nano)
	endKey := endUTC.Format(time.RFC3339Nano)
	if !isExplicitDashboardSnapshotRange(ctx) && bucketSeconds > 0 && isPresetOpsSnapshotWindow(window) {
		align := time.Duration(bucketSeconds) * time.Second
		alignedEnd := endUTC.Truncate(align)
		startKey = alignedEnd.Add(-window).Format(time.RFC3339)
		endKey = alignedEnd.Format(time.RFC3339)
	}

	keyRaw, _ := json.Marshal(opsDashboardSnapshotV2CacheKey{
		StartTime:          startKey,
		EndTime:            endKey,
		Platform:           filter.Platform,
		GroupID:            filter.GroupID,
		BucketSecond:       bucketSeconds,
		QueryMode:          filter.QueryMode,
		IgnoredStatusCodes: filter.IgnoredStatusCodes,
	})
	return string(keyRaw)
}

func isExplicitDashboardSnapshotRange(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	explicit, _ := ctx.Value(explicitDashboardSnapshotRangeKey{}).(bool)
	return explicit
}

func isPresetOpsSnapshotWindow(window time.Duration) bool {
	switch window {
	case 5 * time.Minute, 30 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour, 7 * 24 * time.Hour, 30 * 24 * time.Hour:
		return true
	default:
		return false
	}
}
