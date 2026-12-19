package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	infrapostgres "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// performance_trend.go combines hourly usage measurements with raw timing
// observations for the administrator performance charts. Historical timing
// coverage can lag ordinary analytics after an upgrade. Duration retains its
// original coverage even if the raw history has already expired.

// performanceDimensions matches the normalized hourly primary key after time.
const performanceDimensions = `user_id, billing_user_id, team_id, api_key_id, group_id,
	requested_model, request_type, stream, billing_type, billing_mode, platform, inbound_endpoint, request_source`

// usagePerformanceLateralSQL evaluates the same two nullable observations as
// the marketplace. The projection barrier avoids evaluating each JSON path
// again when computing both the sum and count.
func usagePerformanceLateralSQL() string {
	return ` CROSS JOIN LATERAL (SELECT ` + usageModelMetricsTTFTSQL("ul") + ` AS ttft_ms,
		` + usageModelMetricsTPSSQL("ul") + ` AS tps OFFSET 0) metrics `
}

// BackfillUsagePerformanceHour only updates the new columns on matching rows.
// Old raw logs can be partially retained, so rebuilding the whole hourly row
// here could destroy historical charges or duration observations.
func (r *AggregationStore) BackfillUsagePerformanceHour(ctx context.Context, start, end time.Time) error {
	_, err := r.sql.ExecContext(ctx, `
		WITH observations (`+performanceDimensions+`, ttft_sum_ms, ttft_sample_count, tps_sum, tps_sample_count) AS (
			SELECT `+usageAnalyticsRawDimensionsSQL+`
				COALESCE(SUM(metrics.ttft_ms), 0), COUNT(metrics.ttft_ms),
				COALESCE(SUM(metrics.tps), 0), COUNT(metrics.tps)
			FROM usage_logs ul `+usagePerformanceLateralSQL()+`
			WHERE ul.created_at >= $1 AND ul.created_at < $2
			GROUP BY 1,2,3,4,5,6,7,8,9,10,11,12,13
		)
		UPDATE usage_analytics_hourly h SET
			ttft_sum_ms = o.ttft_sum_ms, ttft_sample_count = o.ttft_sample_count,
			tps_sum = o.tps_sum, tps_sample_count = o.tps_sample_count
		FROM observations o
		WHERE h.bucket_start = $1
		AND (h.user_id, h.billing_user_id, h.team_id, h.api_key_id, h.group_id,
			h.requested_model, h.request_type, h.stream, h.billing_type, h.billing_mode,
			h.platform, h.inbound_endpoint, h.request_source)
		  = (o.user_id, o.billing_user_id, o.team_id, o.api_key_id, o.group_id,
			o.requested_model, o.request_type, o.stream, o.billing_type, o.billing_mode,
			o.platform, o.inbound_endpoint, o.request_source)`, start.UTC(), end.UTC())
	return err
}

// GetPerformanceTrend returns sample-weighted local hour or day means. On a
// failed hybrid read, discard every partial result before retrying from raw.
// @project-doc docs/operations/pre_aggregation.md#query_routing_and_fallback
func (r *Store) GetPerformanceTrend(ctx context.Context, q usage.PerformanceTrendQuery) (*usage.PerformanceTrend, error) {
	f := q.Filters
	if f.StartTime == nil || f.EndTime == nil || !f.EndTime.After(*f.StartTime) {
		return &usage.PerformanceTrend{Points: []usage.PerformanceTrendPoint{}}, nil
	}
	if q.Timezone == "" || q.Timezone == "Local" {
		q.Timezone = r.resolveUsageStatsTimezone()
	}
	query, ok, err := r.performanceAnalyticsQuery(ctx, q)
	if err == nil && ok {
		var result *usage.PerformanceTrend
		result, err = r.readPerformanceTrend(ctx, q, query)
		if err == nil {
			return result, nil
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		r.logUsageAnalyticsFallback("usage_performance_trend", err)
	}
	source, where, args, err := r.usageStatsScope(ctx, f)
	if err != nil {
		return nil, err
	}
	raw := usageAnalyticsQuery{
		cte: `WITH combined AS (
			SELECT ul.created_at AS occurred_at, ul.duration_ms AS total_duration_ms,
				(ul.duration_ms IS NOT NULL)::integer AS duration_count,
				metrics.ttft_ms AS ttft_sum_ms, (metrics.ttft_ms IS NOT NULL)::integer AS ttft_sample_count,
				metrics.tps AS tps_sum, (metrics.tps IS NOT NULL)::integer AS tps_sample_count
			FROM (SELECT created_at, duration_ms, timings, output_tokens FROM ` + source + " " + where + `) ul
			` + usagePerformanceLateralSQL() + `)`,
		args: args,
	}
	return r.readPerformanceTrend(ctx, q, raw)
}

// performanceAnalyticsQuery splits duration and timing observations at their
// respective coverage boundaries. Raw timing-only rows in the upgrade gap
// contribute no duration, since the original hourly sums already cover them.
func (r *Store) performanceAnalyticsQuery(ctx context.Context, q usage.PerformanceTrendQuery) (usageAnalyticsQuery, bool, error) {
	f := q.Filters
	if r.preAggregation == nil || !r.preAggregation.UsageEnabled(ctx) ||
		f.ProviderID > 0 || f.NativeCompactionV2 != nil || f.RequestID != "" || f.IncludeOwnedTeam ||
		(f.Model != "" && f.ModelFilterSource != usage.ModelSourceRequested) {
		return usageAnalyticsQuery{}, false, nil
	}
	start, end := *f.StartTime, *f.EndTime
	loc, err := time.LoadLocation(q.Timezone)
	if err != nil || !supportsHourlyRebucketing(start, end, loc) {
		return usageAnalyticsQuery{}, false, err
	}
	var watermark time.Time
	var coverage, performance, retained sql.NullTime
	// Retention can delete hourly rows without moving the historical cursor.
	// Read the earliest surviving key alongside the watermarks so older
	// requests can still contribute from raw logs with a longer lifetime.
	if err := infrapostgres.ScanSingleRow(ctx, r.sql, `SELECT live_watermark, coverage_start, performance_coverage_start,
			(SELECT MIN(bucket_start) FROM usage_analytics_hourly WHERE bucket_start >= $1 AND bucket_start < $2)
		FROM usage_analytics_aggregation_state WHERE id = 1`, []any{ceilHourUTC(start), end.UTC()},
		&watermark, &coverage, &performance, &retained); err != nil {
		return usageAnalyticsQuery{}, false, err
	}
	if !retained.Valid || !coverage.Valid {
		return usageAnalyticsQuery{}, false, nil
	}
	if retained.Time.After(coverage.Time) {
		coverage = retained
	}
	w, ok := resolveUsageAnalyticsWindowFromState(start, end, watermark, coverage)
	if !ok {
		return usageAnalyticsQuery{}, false, nil
	}
	timingStart := w.aggregateEnd
	if performance.Valid && performance.Time.Before(timingStart) {
		timingStart = performance.Time
		if timingStart.Before(w.aggregateStart) {
			timingStart = w.aggregateStart
		}
	}
	source, where, args := usageAnalyticsScope(f, []any{w.start, w.end, w.aggregateStart, w.aggregateEnd, timingStart}, 0)
	return usageAnalyticsQuery{
		cte: `WITH combined AS NOT MATERIALIZED (
			SELECT bucket_start AS occurred_at, ` + performanceDimensions + `,
				total_duration_ms, duration_count,
				CASE WHEN bucket_start >= $5 THEN ttft_sum_ms END AS ttft_sum_ms,
				CASE WHEN bucket_start >= $5 THEN ttft_sample_count ELSE 0 END AS ttft_sample_count,
				CASE WHEN bucket_start >= $5 THEN tps_sum END AS tps_sum,
				CASE WHEN bucket_start >= $5 THEN tps_sample_count ELSE 0 END AS tps_sample_count
			FROM usage_analytics_hourly
			WHERE bucket_start >= $3 AND bucket_start < $4
			UNION ALL
			SELECT ul.created_at, ` + usageAnalyticsRawDimensionsSQL + `
				CASE WHEN ul.created_at < $3 OR ul.created_at >= $4 THEN ul.duration_ms END,
				CASE WHEN ul.duration_ms IS NOT NULL AND (ul.created_at < $3 OR ul.created_at >= $4) THEN 1 ELSE 0 END,
				metrics.ttft_ms, (metrics.ttft_ms IS NOT NULL)::integer,
				metrics.tps, (metrics.tps IS NOT NULL)::integer
			FROM ` + source + usagePerformanceLateralSQL() + `
			WHERE (ul.created_at >= $1 AND ul.created_at < $5)
				OR (ul.created_at >= $4 AND ul.created_at < $2)
		)`,
		where: where, args: args,
	}, true, nil
}

// readPerformanceTrend rounds once after combining all sample sums and counts.
// A zero denominator leaves the corresponding mean NULL on the wire.
func (r *Store) readPerformanceTrend(ctx context.Context, q usage.PerformanceTrendQuery, query usageAnalyticsQuery) (*usage.PerformanceTrend, error) {
	args := append(query.args, q.Timezone)
	rows, err := r.sql.QueryContext(ctx, query.cte+fmt.Sprintf(`
		SELECT TO_CHAR(occurred_at AT TIME ZONE $%d, '%s'),
			ROUND(SUM(ttft_sum_ms)::numeric / NULLIF(SUM(ttft_sample_count), 0), 1), SUM(ttft_sample_count),
			ROUND(SUM(total_duration_ms)::numeric / NULLIF(SUM(duration_count), 0), 1), SUM(duration_count),
			ROUND(SUM(tps_sum)::numeric / NULLIF(SUM(tps_sample_count), 0), 1), SUM(tps_sample_count)
		FROM combined %s GROUP BY 1 ORDER BY 1`, len(args), safeDateFormat(q.Granularity), query.where), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := &usage.PerformanceTrend{Points: []usage.PerformanceTrendPoint{}}
	for rows.Next() {
		var p usage.PerformanceTrendPoint
		if err := rows.Scan(&p.Bucket, &p.AvgTTFTMs, &p.TTFTSampleCount, &p.AvgDurationMs, &p.DurationSampleCount, &p.AvgTPS, &p.TPSSampleCount); err != nil {
			return nil, err
		}
		result.Points = append(result.Points, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}
