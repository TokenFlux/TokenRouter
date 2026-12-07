package postgres

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// group_model_metrics_repo.go aggregates hourly per-group model performance
// rollups and serves hybrid marketplace metric queries across rollups and raw
// usage edges.
// Marketplace cards display TTFT, TPS, cache hit rate, and average duration for
// one group and model over user-selected windows up to ninety days. Storing
// additive sums and sample counts in usage_group_model_metrics_hourly keeps
// multi-week queries to small index range scans while preserving exact weighted
// averages across arbitrary local-timezone hourly or daily buckets.
//
// Live refreshes and deletion repairs replace affected UTC hours inside the
// analytics transaction, while independent reverse backfill populates older
// history on upgraded installations. Reads combine covered rollup hours with
// bounded raw edges, giving each edge its own two-second timeout and skipping
// multi-day uncovered heads while backfill catches up. When a local edge budget
// expires after rollups succeed, including lib/pq statement-cancellation errors
// that do not wrap context.DeadlineExceeded, the read degrades to rollup data
// while still propagating caller cancellation.

const (
	// groupModelMetricsRawEdgeTimeout bounds each unaggregated raw usage_logs
	// edge query so public marketplace browsing cannot wedge database connections.
	groupModelMetricsRawEdgeTimeout = 2 * time.Second
	// groupModelMetricsMaxRawHeadSpan caps how much uncovered history before
	// model_metrics_coverage_start a hybrid read scans from raw usage_logs.
	// Multi-day backfill gaps skip raw head scans rather than stalling each
	// uncached marketplace request.
	groupModelMetricsMaxRawHeadSpan = 24 * time.Hour
)

// groupModelMetricAccumulator sums additive quantities for one bucket or an
// entire period before deriving weighted averages.
type groupModelMetricAccumulator struct {
	sampleCount         int64   // matching completed user requests
	inputTokens         int64   // measured input tokens
	cacheCreationTokens int64   // measured cache-creation tokens
	cacheReadTokens     int64   // measured cache-read tokens
	ttftSumMs           int64   // sum of eligible TTFT observations in ms
	ttftSampleCount     int64   // count of eligible TTFT observations
	tpsSum              float64 // sum of eligible streaming TPS values
	tpsSampleCount      int64   // count of eligible TPS observations
	durationSumMs       int64   // sum of nonnull duration_ms values
	durationSampleCount int64   // count of nonnull duration_ms values
}

// add merges another accumulator's additive sums and sample counts into a.
func (a *groupModelMetricAccumulator) add(other groupModelMetricAccumulator) {
	a.sampleCount += other.sampleCount
	a.inputTokens += other.inputTokens
	a.cacheCreationTokens += other.cacheCreationTokens
	a.cacheReadTokens += other.cacheReadTokens
	a.ttftSumMs += other.ttftSumMs
	a.ttftSampleCount += other.ttftSampleCount
	a.tpsSum += other.tpsSum
	a.tpsSampleCount += other.tpsSampleCount
	a.durationSumMs += other.durationSumMs
	a.durationSampleCount += other.durationSampleCount
}

// toPoint derives rounded weighted averages for one formatted bucket label.
// Metrics without eligible samples remain nil so idle or non-streaming periods
// stay distinct from measured zeros.
func (a groupModelMetricAccumulator) toPoint(bucket string) usage.GroupModelMetricsPoint {
	return usage.GroupModelMetricsPoint{
		Bucket:          bucket,
		AvgTTFTMs:       weightedAverageFloatPtr(float64(a.ttftSumMs), a.ttftSampleCount),
		AvgTPS:          weightedAverageFloatPtr(a.tpsSum, a.tpsSampleCount),
		AvgCacheHitRate: cacheHitRateFloatPtr(a.inputTokens, a.cacheCreationTokens, a.cacheReadTokens),
		AvgDurationMs:   weightedAverageFloatPtr(float64(a.durationSumMs), a.durationSampleCount),
	}
}

// toSummary derives period-wide weighted averages and internal sample count
// from accumulated sums across all matching buckets.
func (a groupModelMetricAccumulator) toSummary() usage.GroupModelMetricsSummary {
	return usage.GroupModelMetricsSummary{
		SampleCount:     a.sampleCount,
		AvgTTFTMs:       weightedAverageFloatPtr(float64(a.ttftSumMs), a.ttftSampleCount),
		AvgTPS:          weightedAverageFloatPtr(a.tpsSum, a.tpsSampleCount),
		AvgCacheHitRate: cacheHitRateFloatPtr(a.inputTokens, a.cacheCreationTokens, a.cacheReadTokens),
		AvgDurationMs:   weightedAverageFloatPtr(float64(a.durationSumMs), a.durationSampleCount),
	}
}

// AggregateGroupModelMetricsHourlyRange replaces UTC hourly rows in
// usage_group_model_metrics_hourly for [start, end). Nil storage and
// nonincreasing ranges succeed without modifying stored rows.
//
// Database pool handles wrap deletion and insertion in a single transaction so
// readers never observe deleted hours without their replacement rows; supplied
// executors retain caller-owned transaction boundaries.
func (r *AggregationStore) AggregateGroupModelMetricsHourlyRange(ctx context.Context, start, end time.Time) error {
	if r == nil || r.sql == nil || !end.After(start) {
		return nil
	}
	hourStart := start.UTC().Truncate(time.Hour)
	endUTC := end.UTC()
	hourEnd := endUTC.Truncate(time.Hour)
	if endUTC.After(hourEnd) {
		hourEnd = hourEnd.Add(time.Hour)
	}
	if !hourEnd.After(hourStart) {
		return nil
	}
	scanEnd := endUTC
	if scanEnd.After(hourEnd) {
		scanEnd = hourEnd
	}
	if db, ok := r.sql.(*sql.DB); ok {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		txRepo := NewAggregationStoreWithSQL(tx, r.calendar)
		if err := txRepo.replaceGroupModelMetricsHourlyInTx(ctx, hourStart, hourEnd, scanEnd); err != nil {
			// Roll back partial deletion when replacement fails; preserve the primary
			// write error for the caller even if rollback also fails.
			_ = tx.Rollback()
			return err
		}
		return tx.Commit()
	}
	return r.replaceGroupModelMetricsHourlyInTx(ctx, hourStart, hourEnd, scanEnd)
}

// replaceGroupModelMetricsHourlyInTx deletes and recomputes UTC hourly rows in
// usage_group_model_metrics_hourly across [hourStart, hourEnd) by scanning user
// requests in [hourStart, scanEnd). Only user requests with a positive group ID
// and non-empty normalized model name enter the rollup table.
//
// Materializing per-row TTFT and TPS inside scoped ensures PostgreSQL evaluates
// JSONB timing paths once per row before summing and counting eligible samples.
func (r *AggregationStore) replaceGroupModelMetricsHourlyInTx(ctx context.Context, hourStart, hourEnd, scanEnd time.Time) error {
	// Remove every affected hourly bucket first so deleted usage rows cannot
	// leave stale model metrics behind.
	if _, err := r.sql.ExecContext(ctx, `
		DELETE FROM usage_group_model_metrics_hourly
		WHERE bucket_start >= $1 AND bucket_start < $2
	`, hourStart, hourEnd); err != nil {
		return err
	}
	_, err := r.sql.ExecContext(ctx, `
		WITH scoped AS MATERIALIZED (
			SELECT
				date_trunc('hour', ul.created_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket_start,
				ul.group_id,
				COALESCE(NULLIF(TRIM(ul.model), ''), NULLIF(TRIM(ul.requested_model), ''), '') AS model,
				ul.input_tokens,
				ul.output_tokens,
				ul.cache_creation_tokens,
				ul.cache_read_tokens,
				ul.duration_ms,
				`+usageModelMetricsTTFTSQL("ul")+` AS ttft_ms,
				`+usageModelMetricsTPSSQL("ul")+` AS tps
			FROM usage_logs ul
			WHERE ul.created_at >= $1 AND ul.created_at < $2
			  AND ul.request_source = 'user'
			  AND ul.group_id IS NOT NULL
			  AND ul.group_id > 0
		)
		INSERT INTO usage_group_model_metrics_hourly (
			bucket_start, group_id, model, sample_count,
			input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
			ttft_sum_ms, ttft_sample_count, tps_sum, tps_sample_count,
			duration_sum_ms, duration_sample_count, computed_at
		)
		SELECT
			bucket_start,
			group_id,
			model,
			COUNT(*)::bigint,
			COALESCE(SUM(input_tokens), 0)::bigint,
			COALESCE(SUM(output_tokens), 0)::bigint,
			COALESCE(SUM(cache_creation_tokens), 0)::bigint,
			COALESCE(SUM(cache_read_tokens), 0)::bigint,
			COALESCE(SUM(ttft_ms), 0)::bigint,
			COUNT(ttft_ms)::bigint,
			COALESCE(SUM(tps), 0)::double precision,
			COUNT(tps)::bigint,
			COALESCE(SUM(COALESCE(duration_ms, 0)), 0)::bigint,
			COUNT(duration_ms)::bigint,
			NOW()
		FROM scoped
		WHERE model <> ''
		GROUP BY 1, 2, 3
	`, hourStart, scanEnd)
	return err
}

// GetGroupModelMetrics returns local-timezone hourly or daily runtime averages
// for one group and candidate model list across [query.StartTime, query.EndTime).
// Completed UTC hours covered by usage_group_model_metrics_hourly are read from
// the rollup table, while short uncovered heads (at most twenty-four hours) and
// active-hour tails scan raw usage_logs under independent two-second timeouts.
//
// When rollups succeed and a raw edge exceeds its local timeout while the
// caller context remains active, the method logs a rate-limited fallback and
// returns the rollup contribution rather than failing the request. Uncovered
// heads wider than twenty-four hours are skipped while background backfill
// catches up. Full raw fallback runs when usage pre-aggregation is disabled or
// has no covered hours in the window.
func (r *Store) GetGroupModelMetrics(ctx context.Context, query usage.GroupModelMetricsQuery) (*usage.GroupModelMetricsResult, error) {
	if r == nil || r.sql == nil || query.GroupID <= 0 || len(query.Models) == 0 || !query.EndTime.After(query.StartTime) {
		return &usage.GroupModelMetricsResult{Points: []usage.GroupModelMetricsPoint{}}, nil
	}
	startUTC := query.StartTime.UTC()
	endUTC := query.EndTime.UTC()
	format := safeDateFormat(query.Granularity)
	tzName := strings.TrimSpace(query.Timezone)
	if tzName == "" {
		tzName = r.resolveUsageStatsTimezone()
	}

	buckets := make(map[string]groupModelMetricAccumulator)
	window, useRollup, stateErr := r.resolveGroupModelMetricsWindow(ctx, startUTC, endUTC)
	if stateErr != nil {
		// State read failures degrade safely to raw queries while logging at most
		// once per minute through the shared analytics fallback limiter.
		r.logUsageAnalyticsFallback("group_model_metrics_state", stateErr)
		useRollup = false
	}

	if useRollup {
		if err := r.queryGroupModelMetricsRollup(ctx, query.GroupID, query.Models, window.aggregateStart, window.aggregateEnd, format, tzName, buckets); err != nil {
			r.logUsageAnalyticsFallback("group_model_metrics_rollup", err)
			clear(buckets)
			useRollup = false
		}
	}

	if useRollup {
		// Skip multi-day uncovered heads while model-metrics backfill catches up;
		// short partial-hour or recent head gaps still scan raw usage_logs under
		// their own timeout budget.
		if headSpan := window.aggregateStart.Sub(startUTC); headSpan > 0 && headSpan <= groupModelMetricsMaxRawHeadSpan {
			if err := r.queryGroupModelMetricsRawEdge(ctx, query.GroupID, query.Models, startUTC, window.aggregateStart, format, tzName, buckets, "group_model_metrics_raw_head_timeout"); err != nil {
				return nil, err
			}
		}
		if endUTC.After(window.rawTailStart) {
			if err := r.queryGroupModelMetricsRawEdge(ctx, query.GroupID, query.Models, window.rawTailStart, endUTC, format, tzName, buckets, "group_model_metrics_raw_tail_timeout"); err != nil {
				return nil, err
			}
		}
	} else {
		if err := r.queryGroupModelMetricsRaw(ctx, query.GroupID, query.Models, startUTC, endUTC, format, tzName, buckets); err != nil {
			return nil, err
		}
	}

	return buildGroupModelMetricsResult(buckets), nil
}

// queryGroupModelMetricsRawEdge scans one uncovered raw edge under its own
// bounded timeout after rollup data has already loaded. When the local edge
// budget expires while ctx remains active, including lib/pq statement
// cancellations that do not wrap context.DeadlineExceeded, the edge degrades
// with a rate-limited warning so callers still receive rollup metrics. Caller
// cancellation and other database errors propagate unchanged.
func (r *Store) queryGroupModelMetricsRawEdge(
	ctx context.Context,
	groupID int64,
	models []string,
	start, end time.Time,
	dateFormat, tzName string,
	dst map[string]groupModelMetricAccumulator,
	fallbackOp string,
) error {
	edgeCtx, cancel := context.WithTimeout(ctx, groupModelMetricsRawEdgeTimeout)
	defer cancel()
	err := r.queryGroupModelMetricsRaw(edgeCtx, groupID, models, start, end, dateFormat, tzName, dst)
	if err == nil {
		return nil
	}
	if !isLocalRawEdgeTimeout(ctx, edgeCtx, err) {
		return err
	}
	// Retain loaded rollup buckets when only this edge's two-second budget
	// expired, including lib/pq SQLSTATE 57014 cancellations that do not wrap
	// context.DeadlineExceeded.
	r.logUsageAnalyticsFallback(fallbackOp, err)
	return nil
}

// isLocalRawEdgeTimeout reports whether err resulted from edgeCtx hitting its
// local timeout while parentCtx remained active. PostgreSQL drivers such as
// lib/pq return a statement-cancellation error on timeout instead of wrapping
// context.DeadlineExceeded, so checking edgeCtx.Err separates local edge
// timeouts from caller cancellation and unrelated query errors.
func isLocalRawEdgeTimeout(parentCtx, edgeCtx context.Context, err error) bool {
	if err == nil || parentCtx.Err() != nil {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(edgeCtx.Err(), context.DeadlineExceeded)
}

// resolveGroupModelMetricsWindow computes the covered UTC rollup span and
// active-hour raw tail boundary from persisted model-metrics coverage state.
func (r *Store) resolveGroupModelMetricsWindow(ctx context.Context, start, end time.Time) (usageAnalyticsWindow, bool, error) {
	window := usageAnalyticsWindow{start: start.UTC(), end: end.UTC()}
	if r == nil || r.preAggregation == nil || !r.preAggregation.UsageEnabled(ctx) {
		return window, false, nil
	}
	var watermark time.Time
	var coverage sql.NullTime
	if err := scanSingleRow(ctx, r.sql, `
		SELECT live_watermark, model_metrics_coverage_start
		FROM usage_analytics_aggregation_state
		WHERE id = 1
	`, nil, &watermark, &coverage); err != nil {
		return window, false, err
	}
	window, usable := resolveUsageAnalyticsWindowFromState(start, end, watermark, coverage)
	return window, usable, nil
}

// queryGroupModelMetricsRollup scans covered UTC hourly rows for one group and
// model set, grouping them into formatted local-timezone buckets and merging
// additive sums into dst.
func (r *Store) queryGroupModelMetricsRollup(
	ctx context.Context,
	groupID int64,
	models []string,
	start, end time.Time,
	dateFormat, tzName string,
	dst map[string]groupModelMetricAccumulator,
) error {
	if !end.After(start) {
		return nil
	}
	rows, err := r.sql.QueryContext(ctx, `
		SELECT
			to_char(bucket_start AT TIME ZONE $5, '`+dateFormat+`') AS bucket_key,
			COALESCE(SUM(sample_count), 0)::bigint,
			COALESCE(SUM(input_tokens), 0)::bigint,
			COALESCE(SUM(cache_creation_tokens), 0)::bigint,
			COALESCE(SUM(cache_read_tokens), 0)::bigint,
			COALESCE(SUM(ttft_sum_ms), 0)::bigint,
			COALESCE(SUM(ttft_sample_count), 0)::bigint,
			COALESCE(SUM(tps_sum), 0)::double precision,
			COALESCE(SUM(tps_sample_count), 0)::bigint,
			COALESCE(SUM(duration_sum_ms), 0)::bigint,
			COALESCE(SUM(duration_sample_count), 0)::bigint
		FROM usage_group_model_metrics_hourly
		WHERE group_id = $1
		  AND model = ANY($2)
		  AND bucket_start >= $3
		  AND bucket_start < $4
		GROUP BY 1
		ORDER BY 1 ASC
	`, groupID, pq.Array(models), start, end, tzName)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	return scanGroupModelMetricsRows(rows, dst)
}

// queryGroupModelMetricsRaw scans raw user usage_logs in [start, end) for one
// group and model set, grouping rows into local-timezone buckets and merging
// additive sums into dst.
func (r *Store) queryGroupModelMetricsRaw(
	ctx context.Context,
	groupID int64,
	models []string,
	start, end time.Time,
	dateFormat, tzName string,
	dst map[string]groupModelMetricAccumulator,
) error {
	if !end.After(start) {
		return nil
	}
	rows, err := r.sql.QueryContext(ctx, `
		WITH scoped AS MATERIALIZED (
			SELECT
				ul.created_at,
				ul.input_tokens,
				ul.cache_creation_tokens,
				ul.cache_read_tokens,
				ul.duration_ms,
				`+usageModelMetricsTTFTSQL("ul")+` AS ttft_ms,
				`+usageModelMetricsTPSSQL("ul")+` AS tps
			FROM usage_logs ul
			WHERE ul.group_id = $1
			  AND COALESCE(NULLIF(TRIM(ul.model), ''), NULLIF(TRIM(ul.requested_model), ''), '') = ANY($2)
			  AND ul.created_at >= $3
			  AND ul.created_at < $4
			  AND ul.request_source = 'user'
		)
		SELECT
			to_char(created_at AT TIME ZONE $5, '`+dateFormat+`') AS bucket_key,
			COUNT(*)::bigint,
			COALESCE(SUM(input_tokens), 0)::bigint,
			COALESCE(SUM(cache_creation_tokens), 0)::bigint,
			COALESCE(SUM(cache_read_tokens), 0)::bigint,
			COALESCE(SUM(ttft_ms), 0)::bigint,
			COUNT(ttft_ms)::bigint,
			COALESCE(SUM(tps), 0)::double precision,
			COUNT(tps)::bigint,
			COALESCE(SUM(COALESCE(duration_ms, 0)), 0)::bigint,
			COUNT(duration_ms)::bigint
		FROM scoped
		GROUP BY 1
		ORDER BY 1 ASC
	`, groupID, pq.Array(models), start, end, tzName)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	return scanGroupModelMetricsRows(rows, dst)
}

// scanGroupModelMetricsRows reads bucket accumulator rows from rows and merges
// each bucket into dst so rollup and raw-edge results combine additively.
func scanGroupModelMetricsRows(rows *sql.Rows, dst map[string]groupModelMetricAccumulator) error {
	for rows.Next() {
		var bucket string
		var acc groupModelMetricAccumulator
		if err := rows.Scan(
			&bucket,
			&acc.sampleCount,
			&acc.inputTokens,
			&acc.cacheCreationTokens,
			&acc.cacheReadTokens,
			&acc.ttftSumMs,
			&acc.ttftSampleCount,
			&acc.tpsSum,
			&acc.tpsSampleCount,
			&acc.durationSumMs,
			&acc.durationSampleCount,
		); err != nil {
			return err
		}
		existing := dst[bucket]
		existing.add(acc)
		dst[bucket] = existing
	}
	return rows.Err()
}

// buildGroupModelMetricsResult orders merged bucket accumulators by timestamp
// label and computes both per-bucket and period-wide weighted averages.
func buildGroupModelMetricsResult(buckets map[string]groupModelMetricAccumulator) *usage.GroupModelMetricsResult {
	keys := make([]string, 0, len(buckets))
	for key := range buckets {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	var total groupModelMetricAccumulator
	points := make([]usage.GroupModelMetricsPoint, 0, len(keys))
	for _, key := range keys {
		acc := buckets[key]
		total.add(acc)
		points = append(points, acc.toPoint(key))
	}
	return &usage.GroupModelMetricsResult{
		Summary: total.toSummary(),
		Points:  points,
	}
}

// usageModelMetricsTTFTSQL derives the same nullable first-token delay as
// timing.Performance.TTFTMs and ops/postgres.usageTTFTSQL. Alias is a trusted
// internal SQL alias, never user input.
func usageModelMetricsTTFTSQL(alias string) string {
	column := "timings"
	if alias != "" {
		column = alias + ".timings"
	}
	start := "(" + column + "->'values'->>'upstream_started_ms')::bigint"
	end := "(" + column + "->'values'->>(CASE WHEN " + column + "->>'ttft_mode'='first_event' THEN 'upstream_first_event_ms' ELSE 'upstream_first_output_ms' END))::bigint"
	return "(CASE WHEN " + column + "->>'upstream_stream'='true' AND " + end + ">=" + start + " THEN " + end + "-" + start + " END)"
}

// usageModelMetricsTPSSQL derives average streaming output speed matching
// timing.Performance.TPS and ops/postgres.usageTPSSQL. Alias is a trusted
// internal SQL alias, never user input.
func usageModelMetricsTPSSQL(alias string) string {
	prefix := ""
	if alias != "" {
		prefix = alias + "."
	}
	column := prefix + "timings"
	elapsed := "((" + column + "->'values'->>'upstream_last_output_ms')::bigint-" +
		"(" + column + "->'values'->>'upstream_started_ms')::bigint)"
	return "(CASE WHEN " + column + "->>'upstream_stream'='true'" +
		" AND " + column + "->>'upstream_complete'='true'" +
		" AND " + column + "->>'usage_complete'='true'" +
		" AND " + prefix + "output_tokens>0 AND " + elapsed + ">0" +
		" THEN ROUND(" + prefix + "output_tokens*1000.0/" + elapsed + ",1) END)"
}

// weightedAverageFloatPtr computes sum / count rounded to one decimal place,
// returning nil when count is nonpositive or the quotient is not finite.
func weightedAverageFloatPtr(sum float64, count int64) *float64 {
	if count <= 0 {
		return nil
	}
	value := sum / float64(count)
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil
	}
	// Round to one decimal place to keep API payloads and chart labels consistent.
	rounded := math.Round(value*10) / 10
	return &rounded
}

// cacheHitRateFloatPtr computes token-weighted cache hit percentage rounded to
// one decimal place, returning nil when input-side tokens sum to zero.
func cacheHitRateFloatPtr(input, cacheCreation, cacheRead int64) *float64 {
	denom := input + cacheCreation + cacheRead
	if denom <= 0 {
		return nil
	}
	// Express cache hits as a 0-100 percentage rounded to one decimal place.
	rounded := math.Round((float64(cacheRead)*100.0/float64(denom))*10) / 10
	return &rounded
}
