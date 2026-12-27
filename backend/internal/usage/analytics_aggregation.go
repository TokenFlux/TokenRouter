package usage

import (
	"context"
	"time"
)

// analytics_aggregation.go defines multidimensional usage-aggregation progress
// and the repository operations that maintain its buckets.
// Multidimensional usage rollups keep UTC live progress separate from reverse
// historical backfill. Their repository interface exposes hourly rebuilding,
// daily rebuilding, and field-specific progress publication, allowing the
// scheduler to save a completed cursor only after the corresponding bucket work
// succeeds.

// UsageAnalyticsAggregationState tracks the live watermark and historical
// coverage of usage rollups.
type UsageAnalyticsAggregationState struct {
	// observedManualStart and observedManualCursor capture the request pair
	// returned by readAnalyticsState or updateAnalyticsState. They remain the
	// expected pair while a worker prepares its next manual progress change.
	observedManualStart, observedManualCursor *time.Time // last-read manual target and cursor
	LiveWatermark                             time.Time  // last live scan endpoint
	// CoverageStart, BackfillCursor, and SourceOldestAt relate recorded coverage
	// to retained input. Automatic backfill scans backward from BackfillCursor
	// toward the UTC hour containing SourceOldestAt.
	// CoverageStart is nil until continuous coverage is recorded. The
	// multidimensional analytics query planner then declines a covered range.
	CoverageStart *time.Time // continuous historical coverage start
	// BackfillCursor is nil before a scan endpoint is recorded. Automatic
	// backfill starts at the current UTC hour in that case.
	BackfillCursor *time.Time // next automatic reverse-scan endpoint
	// SourceOldestAt remains nil until a retained raw timestamp is found;
	// automatic backfill skips work when the raw source is empty.
	SourceOldestAt *time.Time // oldest recorded source instant
	// PerformanceCoverageStart is also the next exclusive reverse-scan bound.
	// Existing hourly rows can predate the timing columns.
	PerformanceCoverageStart *time.Time // earliest continuous performance hour
	// ModelMetricsCoverageStart and ModelMetricsBackfillCursor track coverage
	// and reverse backfill progress for usage_group_model_metrics_hourly
	// independently so existing deployments catch up without rebuilding
	// usage_analytics_hourly.
	ModelMetricsCoverageStart  *time.Time // continuous model-metrics coverage start
	ModelMetricsBackfillCursor *time.Time // next model-metrics reverse-scan endpoint
	// ManualBackfillStart and ManualBackfillCursor form a persisted administrator
	// request. Workers retain their observed pair so a later request can supersede
	// an in-flight progress update instead of being cleared by it.
	ManualBackfillStart  *time.Time // administrator reverse-scan target instant
	ManualBackfillCursor *time.Time // administrator next scan endpoint
	Phase                string     // current aggregation status label
	LastRunAt            *time.Time // latest run start instant
	LastSuccessAt        *time.Time // latest successful run instant
	LastErrorAt          *time.Time // latest failed run instant
	LastError            string     // latest aggregation failure text
	LastDurationMS       int64      // milliseconds
}

// AggregationStateReader exposes progress without granting a dashboard
// any responsibility for running aggregation jobs.
type AggregationStateReader interface {
	GetUsageAnalyticsAggregationState(ctx context.Context) (*UsageAnalyticsAggregationState, error)
}

// UsageAnalyticsAggregationRepository persists multidimensional usage rollups
// and their progress.
type UsageAnalyticsAggregationRepository interface {
	AggregationStateReader
	// AggregateUsageAnalyticsRange rebuilds UTC hours touched by [start, end)
	// and their derived dates. PostgreSQL treats an empty or reversed range as a
	// successful no-op; the final live hour is scanned only through end so its
	// raw tail can supply later records.
	AggregateUsageAnalyticsRange(ctx context.Context, start, end time.Time) error
	// AggregateUsageAnalyticsHourlyRange rebuilds UTC hour buckets for live or
	// reverse backfill work, scanning raw records before end. PostgreSQL accepts
	// empty or reversed ranges as no-ops. The caller rebuilds daily data after the
	// required hourly work succeeds.
	AggregateUsageAnalyticsHourlyRange(ctx context.Context, start, end time.Time) error
	// RebuildUsageAnalyticsDailyRange rebuilds complete UTC dates touched by
	// [start, end) from hourly rollups. Callers finish the required hourly work
	// first; PostgreSQL returns successfully for an empty or reversed range.
	RebuildUsageAnalyticsDailyRange(ctx context.Context, start, end time.Time) error
	// RecomputeUsageAnalyticsRange repairs complete UTC buckets touched by a
	// positive-width inclusive cleanup range. PostgreSQL returns successfully
	// when end does not follow start, so equal endpoints request no repair.
	// Rescanning through the final bucket's end keeps retained records outside
	// the deletion represented.
	RecomputeUsageAnalyticsRange(ctx context.Context, start, end time.Time) error
	// RepairUsageAnalyticsDay fills missing buckets on one closed UTC day.
	// The caller guarantees the full day is within hourly retention and
	// indicates whether raw history also covers it.
	RepairUsageAnalyticsDay(ctx context.Context, day time.Time, rawRetained bool) error
	// ApplyUsageAnalyticsState merges a field-specific change into the latest
	// progress row and returns that row. Manual progress returns
	// ErrAnalyticsRequestSuperseded when its expected request pair differs from
	// the stored pair.
	ApplyUsageAnalyticsState(ctx context.Context, change AnalyticsStateChange) (*UsageAnalyticsAggregationState, error)
	// GetOldestUsageLogTime returns the oldest retained raw usage timestamp, or
	// nil for an empty source. Automatic backfill uses that instant to stop
	// reverse scanning after its oldest hour.
	GetOldestUsageLogTime(ctx context.Context) (*time.Time, error)
	// CleanupUsageAnalytics removes hourly and daily rollups older than their
	// supplied cutoffs. These deletions reduce retained report history; callers
	// coordinate their cutoff values with raw-record retention and query coverage.
	CleanupUsageAnalytics(ctx context.Context, hourlyCutoff, dailyCutoff time.Time) error
}
