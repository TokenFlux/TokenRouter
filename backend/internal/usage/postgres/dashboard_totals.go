package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	infrapostgres "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// dashboard_totals.go selects one disjoint source for administrator and public
// dashboard counters. The cumulative window includes retained daily history
// after the underlying hours expire. Local-day and hour boundaries must remain
// visible to the final projection, including when they split a UTC bucket.

// dashboardWindow resolves a cumulative report ending at now. Backfill writes
// the oldest partial day before publishing its last hour of coverage. Until
// then a partially built day cannot replace its raw head and covered hours.
// @project-doc docs/operations/pre_aggregation.md#dashboard_totals
func dashboardWindow(now, today, watermark time.Time, coverage, oldest sql.NullTime) (usageAnalyticsWindow, bool) {
	// Whole hours cannot distinguish users on opposite sides of a fractional
	// local midnight. Keep that hour and the rest of today in the raw tail.
	if !today.Equal(today.Truncate(time.Hour)) || !supportsHourlyRebucketing(today, now, today.Location()) {
		if cutoff := today.UTC().Truncate(time.Hour); watermark.After(cutoff) {
			watermark = cutoff
		}
	}
	window, ok := resolveUsageAnalyticsWindowFromState(time.Unix(0, 0), now, watermark, coverage)
	if !ok {
		return window, false
	}
	// A closed UTC date can extend into today in the server timezone.
	if midnight := truncateUsageAnalyticsDay(today); window.dailyEnd.After(midnight) {
		window.dailyEnd = midnight
	}
	if oldest.Valid && !window.aggregateStart.After(oldest.Time.UTC().Truncate(time.Hour)) {
		firstDay := truncateUsageAnalyticsDay(window.aggregateStart)
		if firstDay.Before(window.dailyEnd) {
			window.dailyStart = firstDay
			window.aggregateStart = firstDay
		}
	}
	return window, true
}

// dashboardRollups keeps the calendar predicates outside the shared UTC
// source, allowing PostgreSQL to prune fields unused by the public projection.
func (r *Store) dashboardRollups(ctx context.Context, now, today, hour time.Time) (usageAnalyticsQuery, bool, error) {
	var watermark time.Time
	var coverage, oldest sql.NullTime
	err := infrapostgres.ScanSingleRow(ctx, r.sql, `
		SELECT live_watermark, coverage_start, source_oldest_at
		FROM usage_analytics_aggregation_state WHERE id = 1`, nil, &watermark, &coverage, &oldest)
	if err != nil {
		return usageAnalyticsQuery{}, false, err
	}
	window, ok := dashboardWindow(now, today, watermark, coverage, oldest)
	if !ok {
		return usageAnalyticsQuery{}, false, nil
	}
	q := buildUsageAnalyticsQueryFromWindowWithOwnedTeam(usage.UsageLogFilters{}, window, true, 0)
	q.cte += fmt.Sprintf(`, scoped AS NOT MATERIALIZED (
		SELECT *, TRUE AS in_total, occurred_at >= $%d AS today, occurred_at >= $%d AS this_hour
		FROM combined)`, len(q.args)+1, len(q.args)+2)
	q.args = append(q.args, today, hour)
	return q, true, nil
}

// queryDashboardUsage executes one projection against normalized rows. The
// explicit start and end bound raw totals. Failed rollups never contribute
// partial results when retrying on the raw source.
func (r *Store) queryDashboardUsage(ctx context.Context, start, end, now time.Time, aggregate bool, scan func(usageAnalyticsQuery) error) error {
	today := r.calendar.StartOfDay(now)
	hour := startOfLocalHour(now, r.calendar.Location())
	if aggregate {
		q, ok, err := r.dashboardRollups(ctx, now, today, hour)
		if ok {
			err = scan(q)
			if err == nil {
				return nil
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			r.logUsageAnalyticsFallback("dashboard_totals", err)
		}
	}
	return scan(usageAnalyticsQuery{cte: `
		WITH scoped AS NOT MATERIALIZED (
			SELECT user_id, request_source, 1 AS total_requests, input_tokens, output_tokens,
				   cache_creation_tokens, cache_read_tokens, total_cost, actual_cost,
				   COALESCE(provider_stats_cost, total_cost) * COALESCE(provider_rate_multiplier, 1) AS provider_cost,
				   COALESCE(duration_ms, 0) AS total_duration_ms,
				   created_at >= $1 AND created_at < $2 AS in_total,
				   created_at >= $3 AND created_at < $5 AS today,
				   created_at >= $4 AND created_at < $5 AS this_hour
			FROM usage_logs
			WHERE (created_at >= $1 AND created_at < $2) OR (created_at >= $3 AND created_at < $5)
		)`, args: []any{start, end, today, hour, now}})
}

// GetDashboardPublicStats projects only customer tokens and the current number
// of registered users. The public endpoint never loads administrative fields.
func (r *Store) GetDashboardPublicStats(ctx context.Context, start, end time.Time, useAggregates bool) (*usage.DashboardPublicStats, error) {
	stats := &usage.DashboardPublicStats{}
	err := r.queryDashboardUsage(ctx, start, end, end, useAggregates, func(q usageAnalyticsQuery) error {
		return infrapostgres.ScanSingleRow(ctx, r.sql, q.cte+`
			SELECT COALESCE(SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens) FILTER (WHERE today), 0),
				   COALESCE(SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens) FILTER (WHERE in_total), 0),
				   (SELECT COUNT(*) FROM users WHERE deleted_at IS NULL)
			FROM scoped WHERE request_source = 'user'`, q.args, &stats.TodayTokens, &stats.TotalTokens, &stats.TotalUsers)
	})
	if err != nil {
		return nil, err
	}
	return stats, nil
}

// scanDashboardTotals counts customer traffic and all incurred costs. Missing
// durations count as zero in the all-request mean. A user active in multiple
// dimensions or on both sides of the watermark is counted once per window.
func (r *Store) scanDashboardTotals(ctx context.Context, q usageAnalyticsQuery, stats *usage.DashboardStats) error {
	var duration int64
	err := infrapostgres.ScanSingleRow(ctx, r.sql, q.cte+`
		SELECT
			COALESCE(SUM(total_requests) FILTER (WHERE in_total AND request_source = 'user'), 0),
			COALESCE(SUM(input_tokens) FILTER (WHERE in_total AND request_source = 'user'), 0),
			COALESCE(SUM(output_tokens) FILTER (WHERE in_total AND request_source = 'user'), 0),
			COALESCE(SUM(cache_creation_tokens) FILTER (WHERE in_total AND request_source = 'user'), 0),
			COALESCE(SUM(cache_read_tokens) FILTER (WHERE in_total AND request_source = 'user'), 0),
			COALESCE(SUM(total_cost) FILTER (WHERE in_total), 0),
			COALESCE(SUM(actual_cost) FILTER (WHERE in_total), 0),
			COALESCE(SUM(provider_cost) FILTER (WHERE in_total), 0),
			COALESCE(SUM(total_duration_ms) FILTER (WHERE in_total AND request_source = 'user'), 0),
			COALESCE(SUM(total_requests) FILTER (WHERE today AND request_source = 'user'), 0),
			COALESCE(SUM(input_tokens) FILTER (WHERE today AND request_source = 'user'), 0),
			COALESCE(SUM(output_tokens) FILTER (WHERE today AND request_source = 'user'), 0),
			COALESCE(SUM(cache_creation_tokens) FILTER (WHERE today AND request_source = 'user'), 0),
			COALESCE(SUM(cache_read_tokens) FILTER (WHERE today AND request_source = 'user'), 0),
			COALESCE(SUM(total_cost) FILTER (WHERE today), 0),
			COALESCE(SUM(actual_cost) FILTER (WHERE today), 0),
			COALESCE(SUM(provider_cost) FILTER (WHERE today), 0),
			COUNT(DISTINCT NULLIF(user_id, 0)) FILTER (WHERE today AND request_source = 'user'),
			COUNT(DISTINCT NULLIF(user_id, 0)) FILTER (WHERE this_hour AND request_source = 'user')
		FROM scoped`, q.args,
		&stats.TotalRequests, &stats.TotalInputTokens, &stats.TotalOutputTokens, &stats.TotalCacheCreationTokens, &stats.TotalCacheReadTokens,
		&stats.TotalCost, &stats.TotalActualCost, &stats.TotalProviderCost, &duration,
		&stats.TodayRequests, &stats.TodayInputTokens, &stats.TodayOutputTokens, &stats.TodayCacheCreationTokens, &stats.TodayCacheReadTokens,
		&stats.TodayCost, &stats.TodayActualCost, &stats.TodayProviderCost, &stats.ActiveUsers, &stats.HourlyActiveUsers)
	if err != nil {
		return err
	}
	stats.TotalTokens = stats.TotalInputTokens + stats.TotalOutputTokens + stats.TotalCacheCreationTokens + stats.TotalCacheReadTokens
	stats.TodayTokens = stats.TodayInputTokens + stats.TodayOutputTokens + stats.TodayCacheCreationTokens + stats.TodayCacheReadTokens
	if stats.TotalRequests > 0 {
		stats.AverageDurationMs = float64(duration) / float64(stats.TotalRequests)
	}
	return nil
}
