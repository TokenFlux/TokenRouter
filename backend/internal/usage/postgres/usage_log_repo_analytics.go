package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	infrapostgres "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// usage_log_repo_analytics.go splits report ranges across raw usage and covered
// analytics buckets and combines dashboard and batch-cost results.
// A report can start before continuous analytics coverage and end after the live
// watermark. The query window keeps those unaggregated edges as raw records
// while the covered middle uses UTC hourly buckets and a date-based daily span
// derived from the rounded bucket bounds.
//
// Live aggregation commits updated usage_analytics_hourly rows before advancing
// live_watermark, so report windows that extend past the watermark stop bucket
// reads at the start of the watermark's UTC hour and read that active hour plus
// any newer instants from raw usage_logs. Truncating aggregateEnd to that hour
// floor also keeps dailyEnd from rounding late-night UTC watermarks into an
// unbuilt current-day daily row. Daily date parameters remain separate from
// hourly timestamps to preserve PostgreSQL's inferred types. User dashboards
// and batch cost reports combine each source's metrics while deriving local
// today bounds from single clock samples, and missing coverage asks callers to
// choose a complete raw query.

// maxTodayRawWatermarkLag bounds how far live_watermark may trail todayEnd
// while early-today windows read raw usage_logs before today's first complete
// UTC bucket is sealed.
const maxTodayRawWatermarkLag = 15 * time.Minute

// Sentinel errors coordinate runDashboardQueries callbacks with the outer
// analytics dashboard caller when local midnight rolls over or coverage lags.
var (
	// errUsageAnalyticsWindowUncovered signals inside runDashboardQueries callbacks
	// that a refreshed today window became uncovered mid-flight so the caller falls
	// back cleanly to raw queries without reporting a database failure.
	errUsageAnalyticsWindowUncovered = errors.New("usage analytics window uncovered")

	// errUsageAnalyticsDateRollover signals that Calendar's local date changed
	// between the pre-check snapshot and the today callback so the caller retries
	// both retained and today queries against a fresh clock sample.
	errUsageAnalyticsDateRollover = errors.New("usage analytics local date rolled over")
)

// usageAnalyticsWindow describes report instants, covered bucket bounds, and raw
// edges.
type usageAnalyticsWindow struct {
	// start and end bound the requested half-open UTC range. aggregateStart and
	// aggregateEnd select the covered bucket interval that supplies the report's
	// middle.
	start          time.Time // requested UTC range start
	end            time.Time // requested UTC range end
	aggregateStart time.Time // covered bucket range start
	aggregateEnd   time.Time // covered bucket range end
	// dailyStart and dailyEnd delimit date-based selection inside completed UTC
	// hour bounds. When the computed date span is empty, dailySplit retains hourly
	// selection for the covered middle.
	dailyStart time.Time // daily SQL span start
	dailyEnd   time.Time // daily SQL span end
	// rawTailStart resumes raw reads at aggregateEnd, including the start of the
	// active watermark hour when the requested range extends past live_watermark.
	rawTailStart time.Time // raw records resume instant
}

// usageAnalyticsDailySplit separates hourly timestamp parameters from daily date
// strings.
type usageAnalyticsDailySplit struct {
	// hourlyHeadEnd and hourlyTailStart limit the hourly portions around the daily
	// range. dailyStartDate and dailyEndDate use distinct SQL date arguments so
	// timestamp bounds cannot inherit date coercion from the daily query.
	hourlyHeadEnd   time.Time // first hourly portion end
	hourlyTailStart time.Time // second hourly portion start
	dailyStartDate  string    // YYYY-MM-DD
	dailyEndDate    string    // YYYY-MM-DD
}

// dailySplit returns separate timestamp and date bounds for daily-enabled SQL
// queries. The hourly head/tail timestamps surround the computed daily span,
// while daily values become date-only strings for SQL date predicates.
//
// When the computed date span is empty, both hourly split points use
// aggregateStart and both date strings use dailyEnd. The empty daily range leaves
// the full aggregate span for hourly selection. Keeping representations separate
// prevents date casts from coercing timestamp parameters and including earlier
// hours in a local-today query.
func (window usageAnalyticsWindow) dailySplit() usageAnalyticsDailySplit {
	hourlyHeadEnd := window.dailyStart
	hourlyTailStart := window.dailyEnd
	dailyStart := window.dailyStart
	dailyEnd := window.dailyEnd
	if !dailyEnd.After(dailyStart) {
		// An empty computed date span uses aggregateStart for both hourly split points,
		// keeping the hourly source inside the requested covered middle.
		hourlyHeadEnd = window.aggregateStart
		hourlyTailStart = window.aggregateStart
		dailyStart = window.dailyEnd
		dailyEnd = window.dailyEnd
	}
	return usageAnalyticsDailySplit{
		hourlyHeadEnd:   hourlyHeadEnd,
		hourlyTailStart: hourlyTailStart,
		dailyStartDate:  dailyStart.Format(time.DateOnly),
		dailyEndDate:    dailyEnd.Format(time.DateOnly),
	}
}

// args returns the split's hourly timestamps followed by daily date strings.
func (split usageAnalyticsDailySplit) args() []any {
	return []any{split.hourlyHeadEnd, split.hourlyTailStart, split.dailyStartDate, split.dailyEndDate}
}

// supportsHourlyRebucketing checks every offset period, including transitions
// inside the range. A fractional offset can split a stored UTC hour.
func supportsHourlyRebucketing(start, end time.Time, location *time.Location) bool {
	for cursor := start; cursor.Before(end); {
		local := cursor.In(location)
		_, offset := local.Zone()
		// Zone offsets use seconds; 3600 seconds form one hour.
		if offset%3600 != 0 {
			return false
		}
		_, next := local.ZoneBounds()
		if next.IsZero() || !next.Before(end) {
			break
		}
		cursor = next
	}

	return true
}

// resolveUsageAnalyticsWindow derives a covered middle and raw edges for [start,
// end). Disabled settings, invalid ranges, absent coverage, or unusable
// watermarks return false so callers can choose raw records; state-query
// failures return an error.
//
// The aggregate start rounds the requested start to an hour and advances to
// persisted coverage when needed. Ranges extending past live_watermark stop
// bucket reads at the start of the watermark's UTC hour so concurrent hourly
// bucket commits before watermark updates cannot double-count active-hour rows.
// Historical ends use complete hours and a raw partial final hour.
func (r *Store) resolveUsageAnalyticsWindow(ctx context.Context, start, end time.Time) (usageAnalyticsWindow, bool, error) {
	window := usageAnalyticsWindow{start: start.UTC(), end: end.UTC()}
	if !end.After(start) {
		return window, false, nil
	}
	watermark, coverage, ok, err := r.readUsageAnalyticsState(ctx)
	if err != nil || !ok {
		return window, false, err
	}
	window, usable := resolveUsageAnalyticsWindowFromState(start, end, watermark, coverage)
	return window, usable, nil
}

// resolveTodayUsageAnalyticsWindow loads current pre-aggregation state and
// resolves a non-overlapping hybrid window for [todayStart, todayEnd). Completed
// hours strictly before the watermark's UTC hour come from hourly rollups while
// the active watermark hour (or the entire sub-hour post-midnight span once
// live_watermark enters today) comes from raw usage_logs.
func (r *Store) resolveTodayUsageAnalyticsWindow(ctx context.Context, todayStart, todayEnd time.Time) (usageAnalyticsWindow, bool, error) {
	window := usageAnalyticsWindow{start: todayStart.UTC(), end: todayEnd.UTC()}
	if !todayEnd.After(todayStart) {
		return window, false, nil
	}
	watermark, coverage, ok, err := r.readUsageAnalyticsState(ctx)
	if err != nil || !ok {
		return window, false, err
	}
	window, usable := resolveTodayUsageAnalyticsWindowFromState(todayStart, todayEnd, watermark, coverage)
	return window, usable, nil
}

// readUsageAnalyticsState loads the persisted live watermark and continuous
// coverage start when Usage pre-aggregation is enabled on r. Disabled settings
// return false without querying SQL; state read failures return an error.
func (r *Store) readUsageAnalyticsState(ctx context.Context) (time.Time, sql.NullTime, bool, error) {
	if r == nil || r.preAggregation == nil || !r.preAggregation.UsageEnabled(ctx) {
		return time.Time{}, sql.NullTime{}, false, nil
	}
	var watermark time.Time
	var coverage sql.NullTime
	if err := infrapostgres.ScanSingleRow(ctx, r.sql, `
		SELECT live_watermark, coverage_start
		FROM usage_analytics_aggregation_state
		WHERE id = 1
	`, nil, &watermark, &coverage); err != nil {
		return time.Time{}, sql.NullTime{}, false, err
	}
	return watermark, coverage, true, nil
}

// resolveAPIKeyThirtyDayAnalyticsWindow checks that persisted pre-aggregation
// state covers both the requested thirty-day [start, end) range and Calendar
// today derived from that same captured end instant so API-key usage totals and
// SQL usage pagination apply the identical source-selection predicate.
func (r *Store) resolveAPIKeyThirtyDayAnalyticsWindow(ctx context.Context, start, end time.Time) (usageAnalyticsWindow, bool, error) {
	var window usageAnalyticsWindow
	if !end.After(start) {
		return window, false, nil
	}
	watermark, coverage, stateOK, err := r.readUsageAnalyticsState(ctx)
	if err != nil || !stateOK {
		return window, false, err
	}
	todayStart := r.calendar.StartOfDay(end)
	window, ok := resolveUsageAnalyticsWindowFromState(start, end, watermark, coverage)
	_, todayOK := resolveTodayUsageAnalyticsWindowFromState(todayStart, end.UTC(), watermark, coverage)
	if !ok || !todayOK {
		return usageAnalyticsWindow{}, false, nil
	}
	return window, true, nil
}

// resolveTodayUsageAnalyticsWindowFromState computes [todayStart, todayEnd)
// bounds from loaded aggregation state without reading the active watermark
// hour from usage_analytics_hourly. Once at least one complete UTC hour inside
// today precedes the watermark's active hour, it returns covered hourly bounds
// plus raw edges.
//
// Before live_watermark seals today's first complete UTC bucket, including
// sub-hour offset mornings and the brief lag right after firstCompleteBucketEnd,
// zero complete today buckets exist. When historical coverage reaches that
// first bucket start and live_watermark has entered today within
// maxTodayRawWatermarkLag of todayEnd, it returns an empty aggregate span so
// raw usage_logs answers [todayStart, todayEnd) directly; watermarks before
// todayStart or trailing past that lag window return false.
func resolveTodayUsageAnalyticsWindowFromState(todayStart, todayEnd, watermark time.Time, coverage sql.NullTime) (usageAnalyticsWindow, bool) {
	startUTC := todayStart.UTC()
	endUTC := todayEnd.UTC()
	watermarkUTC := watermark.UTC()
	if !endUTC.After(startUTC) || !coverage.Valid || !watermarkUTC.After(time.Unix(0, 0)) || watermarkUTC.Before(startUTC) {
		return usageAnalyticsWindow{start: startUTC, end: endUTC}, false
	}
	if window, ok := resolveUsageAnalyticsWindowFromState(startUTC, endUTC, watermarkUTC, coverage); ok {
		return window, true
	}
	firstBucketStart := ceilHourUTC(startUTC)
	firstCompleteBucketEnd := firstBucketStart.Add(time.Hour)
	// Keep today on bounded raw usage_logs across sub-hour morning prefixes and
	// brief aggregation lag just past firstCompleteBucketEnd while rejecting
	// genuinely stalled watermarks so cumulative and 30-day rollups stay active.
	if !coverage.Time.UTC().After(firstBucketStart) &&
		!endUTC.After(firstCompleteBucketEnd.Add(maxTodayRawWatermarkLag)) &&
		endUTC.Sub(watermarkUTC) <= maxTodayRawWatermarkLag {
		return usageAnalyticsWindow{
			start:          startUTC,
			end:            endUTC,
			aggregateStart: startUTC,
			aggregateEnd:   startUTC,
			dailyStart:     startUTC,
			dailyEnd:       startUTC,
			rawTailStart:   startUTC,
		}, true
	}
	return usageAnalyticsWindow{start: startUTC, end: endUTC}, false
}

// resolveUsageAnalyticsWindowFromState computes covered bucket bounds and raw
// edge boundaries for [start, end) from already-loaded aggregation state.
// Invalid ranges, missing coverage, or spans without at least one completed
// covered hour return false so callers can fall back before running report SQL.
func resolveUsageAnalyticsWindowFromState(start, end, watermark time.Time, coverage sql.NullTime) (usageAnalyticsWindow, bool) {
	window := usageAnalyticsWindow{start: start.UTC(), end: end.UTC()}
	if !end.After(start) || !coverage.Valid || !watermark.After(time.Unix(0, 0)) {
		return window, false
	}

	window.aggregateStart = ceilHourUTC(window.start)
	if coverageStart := coverage.Time.UTC(); coverageStart.After(window.aggregateStart) {
		// Persisted coverage starts after the requested first complete hour; advance
		// the aggregate head and let raw records answer the unbackfilled interval.
		window.aggregateStart = coverageStart
	}
	if end.UTC().After(watermark.UTC()) {
		// Exclude the active watermark hour from pre-aggregated hourly selection
		// because live aggregation commits hourly rows before updating live_watermark;
		// reading from the hour start in raw rows prevents active-hour double-counting.
		window.aggregateEnd = watermark.UTC().Truncate(time.Hour)
		window.rawTailStart = window.aggregateEnd
	} else {
		// A historical end can split a full stored bucket; stop aggregate selection at
		// that hour boundary and let raw rows provide the requested partial hour.
		window.aggregateEnd = end.UTC().Truncate(time.Hour)
		window.rawTailStart = window.aggregateEnd
	}
	if window.rawTailStart.Before(window.aggregateStart) {
		window.rawTailStart = window.aggregateStart
	}
	if !window.aggregateEnd.After(window.aggregateStart) {
		return window, false
	}
	if watermark.UTC().Before(window.aggregateStart) {
		return window, false
	}
	window.dailyStart = ceilDayUTC(window.aggregateStart)
	window.dailyEnd = window.aggregateEnd.Truncate(24 * time.Hour)
	// Completed-hour truncation keeps incomplete UTC days out of dailyEnd while
	// leaving an empty daily span to hourly selection.
	return window, true
}

// ceilHourUTC returns the first UTC hour boundary at or after value. Exact
// boundaries stay unchanged; other instants advance from their truncated UTC
// hour by one elapsed hour.
func ceilHourUTC(value time.Time) time.Time {
	value = value.UTC()
	// UTC hours use fixed elapsed-hour boundaries for bucket selection.
	floor := value.Truncate(time.Hour)
	if value.Equal(floor) {
		return floor
	}
	return floor.Add(time.Hour)
}

// ceilDayUTC returns the first UTC midnight at or after value. Exact boundaries
// stay unchanged, while other instants advance from their UTC day floor by
// twenty-four elapsed hours.
func ceilDayUTC(value time.Time) time.Time {
	value = value.UTC()
	// UTC days use fixed twenty-four-hour boundaries for bucket selection.
	floor := value.Truncate(24 * time.Hour)
	if value.Equal(floor) {
		return floor
	}
	return floor.Add(24 * time.Hour)
}

// getOwnedTeamID returns the team ID from a current owner membership. No
// matching row produces zero through the nullable scalar query; database errors
// propagate, and membership authorization remains the caller's responsibility.
func (r *Store) getOwnedTeamID(ctx context.Context, userID int64) (int64, error) {
	var teamID sql.NullInt64
	err := infrapostgres.ScanSingleRow(ctx, r.sql, `
		SELECT (
			SELECT tm.team_id
			FROM team_memberships tm
			WHERE tm.user_id = $1 AND tm.role = 'owner' AND tm.left_at IS NULL
		) AS team_id
	`, []any{userID}, &teamID)
	if err != nil || !teamID.Valid {
		return 0, err
	}
	return teamID.Int64, nil
}

// getUserDashboardStatsFromAnalytics returns actor and owned-team dashboard
// metrics when both retained and today analytics windows are usable. Missing
// settings/source bounds or unusable coverage return false before dispatching
// concurrent queries; SQL failures let the public caller retry its complete raw
// dashboard.
//
// Retained totals and today's metrics share one captured UTC upper bound and
// Calendar date per attempt while re-reading live_watermark inside the today
// callback so active-hour commits cannot double-count. If Calendar's local date
// rolls over before the today callback executes, the method retries once from a
// fresh state, clock, and current team-ownership snapshot so retained and today
// cutoffs and scope stay aligned.
func (r *Store) getUserDashboardStatsFromAnalytics(ctx context.Context, userID int64) (*usage.UserDashboardStats, bool, error) {
	if r == nil || r.preAggregation == nil || !r.preAggregation.UsageEnabled(ctx) {
		return nil, false, nil
	}

	for range 2 {
		var sourceOldest sql.NullTime
		var watermark time.Time
		var coverage sql.NullTime
		if err := infrapostgres.ScanSingleRow(ctx, r.sql, `
			SELECT source_oldest_at, live_watermark, coverage_start
			FROM usage_analytics_aggregation_state
			WHERE id = 1
		`, nil, &sourceOldest, &watermark, &coverage); err != nil {
			return nil, false, err
		}
		if !sourceOldest.Valid {
			return nil, false, nil
		}
		now := r.calendar.Now().UTC()
		todayStart := r.calendar.StartOfDay(now)
		// Pre-check both retained and local-today coverage before querying ownership
		// or dispatching dashboard queries so uncovered midnight windows fall back
		// cleanly without wasting four queries.
		window, ok := resolveUsageAnalyticsWindowFromState(sourceOldest.Time, now, watermark, coverage)
		_, todayOK := resolveTodayUsageAnalyticsWindowFromState(todayStart, now, watermark, coverage)
		if !ok || !todayOK {
			return nil, false, nil
		}
		// Refresh current team ownership inside each eligible attempt so a local
		// midnight rollover retry binds the actor's ownership as of the new cutoff.
		teamID, err := r.getOwnedTeamID(ctx, userID)
		if err != nil {
			return nil, false, err
		}
		dailySplit := window.dailySplit()

		stats := &usage.UserDashboardStats{}
		var totalDuration, durationCount int64
		var todayStats *usage.UsageStats
		var rpm, tpm int64

		// These callbacks write disjoint result fields. Wait for runDashboardQueries
		// before combining totals so a failed or rolled-over attempt cannot publish a
		// partial dashboard.
		err = r.runDashboardQueries(
			ctx,
			func(queryCtx context.Context) error {
				return infrapostgres.ScanSingleRow(queryCtx, r.sql, `
				WITH scoped AS (
					SELECT status FROM api_keys WHERE deleted_at IS NULL AND user_id = $1
					UNION ALL
					SELECT status FROM api_keys
					WHERE deleted_at IS NULL AND $2 > 0 AND team_id = $2 AND user_id <> $1
				)
				SELECT COUNT(*), COUNT(*) FILTER (WHERE status = $3) FROM scoped
			`, []any{userID, teamID, identity.StatusActive}, &stats.TotalAPIKeys, &stats.ActiveAPIKeys)
			},
			func(queryCtx context.Context) error {
				return infrapostgres.ScanSingleRow(queryCtx, r.sql, `
			WITH combined AS (
				SELECT
					total_requests, input_tokens, output_tokens,
					cache_creation_tokens, cache_read_tokens,
					total_cost, actual_cost, total_duration_ms, duration_count
				FROM usage_analytics_daily
				WHERE bucket_date >= $10::date AND bucket_date < $11::date
				  AND user_id = $1
				UNION ALL
				SELECT
					total_requests, input_tokens, output_tokens,
					cache_creation_tokens, cache_read_tokens,
					total_cost, actual_cost, total_duration_ms, duration_count
				FROM usage_analytics_daily
				WHERE bucket_date >= $10::date AND bucket_date < $11::date
				  AND $2 > 0 AND team_id = $2 AND user_id <> $1
				UNION ALL
				SELECT
					total_requests, input_tokens, output_tokens,
					cache_creation_tokens, cache_read_tokens,
					total_cost, actual_cost, total_duration_ms, duration_count
				FROM usage_analytics_hourly
				WHERE ((bucket_start >= $5 AND bucket_start < $8)
				    OR (bucket_start >= $9 AND bucket_start < $6))
				  AND user_id = $1
				UNION ALL
				SELECT
					total_requests, input_tokens, output_tokens,
					cache_creation_tokens, cache_read_tokens,
					total_cost, actual_cost, total_duration_ms, duration_count
				FROM usage_analytics_hourly
				WHERE ((bucket_start >= $5 AND bucket_start < $8)
				    OR (bucket_start >= $9 AND bucket_start < $6))
				  AND $2 > 0 AND team_id = $2 AND user_id <> $1
				UNION ALL
				SELECT
					1, input_tokens, output_tokens,
					cache_creation_tokens, cache_read_tokens,
					total_cost, actual_cost, COALESCE(duration_ms, 0),
					CASE WHEN duration_ms IS NULL THEN 0 ELSE 1 END
				FROM usage_logs
				WHERE user_id = $1
				  AND ((created_at >= $3 AND created_at < $5)
				    OR (created_at >= $7 AND created_at < $4))
				UNION ALL
				SELECT
					1, input_tokens, output_tokens,
					cache_creation_tokens, cache_read_tokens,
					total_cost, actual_cost, COALESCE(duration_ms, 0),
					CASE WHEN duration_ms IS NULL THEN 0 ELSE 1 END
				FROM usage_logs
				WHERE $2 > 0 AND team_id = $2 AND user_id <> $1
				  AND ((created_at >= $3 AND created_at < $5)
				    OR (created_at >= $7 AND created_at < $4))
			)
			SELECT
				COALESCE(SUM(total_requests), 0),
				COALESCE(SUM(input_tokens), 0),
				COALESCE(SUM(output_tokens), 0),
				COALESCE(SUM(cache_creation_tokens), 0),
				COALESCE(SUM(cache_read_tokens), 0),
				COALESCE(SUM(total_cost), 0),
				COALESCE(SUM(actual_cost), 0),
				COALESCE(SUM(total_duration_ms), 0),
				COALESCE(SUM(duration_count), 0)
			FROM combined
			`, append([]any{
					userID, teamID, window.start, window.end, window.aggregateStart,
					window.aggregateEnd, window.rawTailStart,
				}, dailySplit.args()...),
					&stats.TotalRequests, &stats.TotalInputTokens, &stats.TotalOutputTokens,
					&stats.TotalCacheCreationTokens, &stats.TotalCacheReadTokens,
					&stats.TotalCost, &stats.TotalActualCost, &totalDuration, &durationCount,
				)
			},
			func(queryCtx context.Context) error {
				// Re-check Calendar's local date when the today callback starts: if local
				// midnight rolled over after pre-check, retry the whole dashboard so
				// cumulative and today share the new day's cutoff; otherwise keep the
				// attempt's shared now upper bound while refreshing live_watermark.
				callbackNow := r.calendar.Now().UTC()
				if !r.calendar.StartOfDay(callbackNow).Equal(todayStart) {
					return errUsageAnalyticsDateRollover
				}
				freshTodayWindow, freshTodayOK, todayErr := r.resolveTodayUsageAnalyticsWindow(queryCtx, todayStart, now)
				if todayErr != nil {
					return todayErr
				}
				if !freshTodayOK {
					return errUsageAnalyticsWindowUncovered
				}
				todayQuery := buildUsageAnalyticsQueryFromWindowWithOwnedTeam(usage.UsageLogFilters{
					UserID:           userID,
					IncludeOwnedTeam: true,
					StartTime:        &todayStart,
					EndTime:          &now,
				}, freshTodayWindow, true, teamID)
				todayStats, todayErr = r.scanUsageStatsFromAnalyticsQuery(queryCtx, todayQuery)
				return todayErr
			},
			func(queryCtx context.Context) error {
				var performanceErr error
				rpm, tpm, performanceErr = r.getPerformanceStatsForScope(queryCtx, userID, teamID)
				return performanceErr
			},
		)
		if err != nil {
			if errors.Is(err, errUsageAnalyticsDateRollover) {
				continue
			}
			if errors.Is(err, errUsageAnalyticsWindowUncovered) {
				return nil, false, nil
			}
			return nil, false, err
		}
		stats.TodayRequests = todayStats.TotalRequests
		stats.TodayInputTokens = todayStats.TotalInputTokens
		stats.TodayOutputTokens = todayStats.TotalOutputTokens
		stats.TodayCacheCreationTokens = todayStats.TotalCacheCreationTokens
		stats.TodayCacheReadTokens = todayStats.TotalCacheReadTokens
		stats.TodayCost = todayStats.TotalCost
		stats.TodayActualCost = todayStats.TotalActualCost
		if durationCount > 0 {
			stats.AverageDurationMs = float64(totalDuration) / float64(durationCount)
		}
		stats.TotalTokens = stats.TotalInputTokens + stats.TotalOutputTokens + stats.TotalCacheCreationTokens + stats.TotalCacheReadTokens
		stats.TodayTokens = stats.TodayInputTokens + stats.TodayOutputTokens + stats.TodayCacheCreationTokens + stats.TodayCacheReadTokens
		stats.Rpm = rpm
		stats.Tpm = tpm
		return stats, true, nil
	}
	return nil, false, nil
}

// getPerformanceStatsForScope returns integer five-minute average RPM and text
// TPM for the actor and supplied team. A positive teamID adds other team actors
// to the actor's own retained usage; a nonpositive value selects that actor alone.
//
// Excluding userID from the team branch keeps the actor's team-key requests from
// entering both counters twice. Both branches use one lower time bound, so
// future-dated records participate. Input/output tokens determine text TPM,
// cache tokens are excluded, and integer division discards fractional
// per-minute counts before the dashboard receives them.
func (r *Store) getPerformanceStatsForScope(ctx context.Context, userID, teamID int64) (int64, int64, error) {
	var requests, tokens int64
	err := infrapostgres.ScanSingleRow(ctx, r.sql, `
		WITH scoped AS (
			SELECT input_tokens, output_tokens FROM usage_logs
			WHERE user_id = $1 AND created_at >= $3
			UNION ALL
			SELECT input_tokens, output_tokens FROM usage_logs
			WHERE $2 > 0 AND team_id = $2 AND user_id <> $1 AND created_at >= $3
		)
		SELECT COUNT(*), COALESCE(SUM(input_tokens + output_tokens), 0) FROM scoped
	`, []any{userID, teamID, time.Now().Add(-5 * time.Minute)}, &requests, &tokens)
	// Convert five-minute counts to integer per-minute averages, truncating
	// fractions.
	return requests / 5, tokens / 5, err
}

// getBatchAPIKeyUsageStatsFromAnalytics returns bounded-range and today charges
// for the supplied key IDs when both sources are usable. Requested keys start
// with zero-valued entries, and any query or coverage failure discards the
// partial batch result.
//
// The first scan combines daily/hourly buckets and raw edges over start/end. A
// separate hourly-enabled combined query covers Calendar midnight through the
// current instant and appends the key array after that query's time arguments.
// Keeping each parameter position with its query prevents the array from
// occupying a date/timestamp slot when daily bounds are absent.
func (r *Store) getBatchAPIKeyUsageStatsFromAnalytics(ctx context.Context, apiKeyIDs []int64, start, end time.Time) (map[int64]*usage.BatchAPIKeyUsageStats, bool, error) {
	if !end.After(start) {
		return nil, false, nil
	}
	watermark, coverage, stateOK, err := r.readUsageAnalyticsState(ctx)
	if err != nil || !stateOK {
		return nil, false, err
	}
	precheckTodayEnd := r.calendar.Now().UTC()
	precheckTodayStart := r.calendar.StartOfDay(precheckTodayEnd)
	// Pre-check both the requested range and local today against the loaded
	// watermark before executing the range query that an uncovered today window
	// would otherwise discard.
	window, ok := resolveUsageAnalyticsWindowFromState(start, end, watermark, coverage)
	_, todayOK := resolveTodayUsageAnalyticsWindowFromState(precheckTodayStart, precheckTodayEnd, watermark, coverage)
	if !ok || !todayOK {
		return nil, false, nil
	}
	result := make(map[int64]*usage.BatchAPIKeyUsageStats, len(apiKeyIDs))
	for _, id := range apiKeyIDs {
		result[id] = &usage.BatchAPIKeyUsageStats{APIKeyID: id}
	}
	dailySplit := window.dailySplit()
	rows, err := r.sql.QueryContext(ctx, `
		WITH combined AS (
			SELECT api_key_id, actual_cost
			FROM usage_analytics_daily
			WHERE api_key_id = ANY($1) AND bucket_date >= $9::date AND bucket_date < $10::date
			UNION ALL
			SELECT api_key_id, actual_cost
			FROM usage_analytics_hourly
			WHERE api_key_id = ANY($1)
			  AND ((bucket_start >= $4 AND bucket_start < $7)
			    OR (bucket_start >= $8 AND bucket_start < $5))
			UNION ALL
			SELECT api_key_id, actual_cost
			FROM usage_logs
			WHERE api_key_id = ANY($1)
			  AND ((created_at >= $2 AND created_at < $4)
			    OR (created_at >= $6 AND created_at < $3))
		)
		SELECT api_key_id, COALESCE(SUM(actual_cost), 0)
		FROM combined
		GROUP BY api_key_id
	`, append([]any{
		pq.Array(apiKeyIDs), window.start, window.end, window.aggregateStart,
		window.aggregateEnd, window.rawTailStart,
	}, dailySplit.args()...)...)
	if err != nil {
		return nil, false, err
	}
	// Release range rows after scanning or an early return. This helper ignores
	// close errors while returning query, scan, and iteration failures to its
	// caller.
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var total float64
		if err := rows.Scan(&id, &total); err != nil {
			return nil, false, err
		}
		if stats := result[id]; stats != nil {
			stats.TotalActualCost = total
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	// Re-resolve today's window from a single clock sample after the range query
	// completes, keeping the active watermark hour in raw usage_logs so concurrent
	// hourly bucket commits cannot double-count today's charges.
	todayEnd := r.calendar.Now().UTC()
	todayStart := r.calendar.StartOfDay(todayEnd)
	freshTodayWindow, freshTodayOK, err := r.resolveTodayUsageAnalyticsWindow(ctx, todayStart, todayEnd)
	if err != nil || !freshTodayOK {
		return nil, false, err
	}
	todayQuery := buildUsageAnalyticsQueryFromWindowWithOwnedTeam(usage.UsageLogFilters{}, freshTodayWindow, false, 0)
	todayQuery.args = append(todayQuery.args, pq.Array(apiKeyIDs))
	apiKeyIDsPosition := len(todayQuery.args)
	todayRows, err := r.sql.QueryContext(ctx, todayQuery.cte+fmt.Sprintf(`
		SELECT api_key_id, COALESCE(SUM(actual_cost), 0)
		FROM combined
		WHERE api_key_id = ANY($%d)
		GROUP BY api_key_id
	`, apiKeyIDsPosition), todayQuery.args...)
	if err != nil {
		return nil, false, err
	}
	// Release the independent today result even when merging fails; close failures
	// are ignored here, while scan and iteration errors discard the partial batch.
	defer func() { _ = todayRows.Close() }()
	for todayRows.Next() {
		var id int64
		var today float64
		if err := todayRows.Scan(&id, &today); err != nil {
			return nil, false, err
		}
		if stats := result[id]; stats != nil {
			stats.TodayActualCost = today
		}
	}
	if err := todayRows.Err(); err != nil {
		return nil, false, err
	}
	return result, true, nil
}

// getBatchUserUsageStatsFromAnalytics returns actor charges and platform rows
// from covered analytics plus raw edges. Requested users begin with zero totals;
// unusable coverage or any query failure makes the public caller choose a
// complete raw batch.
//
// Range totals group by user and stored platform, with positive-cost filtering
// on raw edges. Today's separate combined query filters positive actual_cost
// across its source and uses Calendar midnight through the current instant.
// Those today rows merge into matching platform entries or add a new platform,
// while empty platform labels still contribute to user totals.
func (r *Store) getBatchUserUsageStatsFromAnalytics(ctx context.Context, userIDs []int64, start, end time.Time) (map[int64]*usage.BatchUserUsageStats, bool, error) {
	if !end.After(start) {
		return nil, false, nil
	}
	watermark, coverage, stateOK, err := r.readUsageAnalyticsState(ctx)
	if err != nil || !stateOK {
		return nil, false, err
	}
	precheckTodayEnd := r.calendar.Now().UTC()
	precheckTodayStart := r.calendar.StartOfDay(precheckTodayEnd)
	// Pre-check both the requested range and local today against the loaded
	// watermark before executing the range query that an uncovered today window
	// would otherwise discard.
	window, ok := resolveUsageAnalyticsWindowFromState(start, end, watermark, coverage)
	_, todayOK := resolveTodayUsageAnalyticsWindowFromState(precheckTodayStart, precheckTodayEnd, watermark, coverage)
	if !ok || !todayOK {
		return nil, false, nil
	}
	result := make(map[int64]*usage.BatchUserUsageStats, len(userIDs))
	for _, id := range userIDs {
		result[id] = &usage.BatchUserUsageStats{UserID: id}
	}
	dailySplit := window.dailySplit()
	rows, err := r.sql.QueryContext(ctx, `
		WITH combined AS (
			SELECT user_id, platform, actual_cost
			FROM usage_analytics_daily
			WHERE user_id = ANY($1) AND bucket_date >= $9::date AND bucket_date < $10::date
			UNION ALL
			SELECT user_id, platform, actual_cost
			FROM usage_analytics_hourly
			WHERE user_id = ANY($1)
			  AND ((bucket_start >= $4 AND bucket_start < $7)
			    OR (bucket_start >= $8 AND bucket_start < $5))
			UNION ALL
			SELECT ul.user_id, ul.platform, ul.actual_cost
			FROM usage_logs ul
			LEFT JOIN groups g ON g.id = ul.group_id
			LEFT JOIN providers a ON a.id = ul.provider_id
			WHERE ul.user_id = ANY($1) AND ul.actual_cost > 0
			  AND ((ul.created_at >= $2 AND ul.created_at < $4)
			    OR (ul.created_at >= $6 AND ul.created_at < $3))
		)
		SELECT user_id, platform, COALESCE(SUM(actual_cost), 0)
		FROM combined
		GROUP BY user_id, platform
	`, append([]any{
		pq.Array(userIDs), window.start, window.end, window.aggregateStart,
		window.aggregateEnd, window.rawTailStart,
	}, dailySplit.args()...)...)
	if err != nil {
		return nil, false, err
	}
	// Release range rows after scanning or an early return. This helper ignores
	// close errors while returning query, scan, and iteration failures to its
	// caller.
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var platform string
		var total float64
		if err := rows.Scan(&id, &platform, &total); err != nil {
			return nil, false, err
		}
		stats := result[id]
		if stats == nil {
			continue
		}
		stats.TotalActualCost += total
		if platform != "" && total != 0 {
			stats.ByPlatform = append(stats.ByPlatform, usage.PlatformUsage{
				Platform: platform, TotalActualCost: total,
			})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	// Re-resolve today's window from a single clock sample after the range query
	// completes, keeping the active watermark hour in raw usage_logs so concurrent
	// hourly bucket commits cannot double-count today's charges.
	todayEnd := r.calendar.Now().UTC()
	todayStart := r.calendar.StartOfDay(todayEnd)
	freshTodayWindow, freshTodayOK, err := r.resolveTodayUsageAnalyticsWindow(ctx, todayStart, todayEnd)
	if err != nil || !freshTodayOK {
		return nil, false, err
	}
	todayQuery := buildUsageAnalyticsQueryFromWindowWithOwnedTeam(usage.UsageLogFilters{}, freshTodayWindow, false, 0)
	todayQuery.args = append(todayQuery.args, pq.Array(userIDs))
	userIDsPosition := len(todayQuery.args)
	todayRows, err := r.sql.QueryContext(ctx, todayQuery.cte+fmt.Sprintf(`
		SELECT user_id, platform, COALESCE(SUM(actual_cost), 0)
		FROM combined
		WHERE user_id = ANY($%d) AND actual_cost > 0
		GROUP BY user_id, platform
	`, userIDsPosition), todayQuery.args...)
	if err != nil {
		return nil, false, err
	}
	// Release the independent today result even when merging fails; close failures
	// are ignored here, while scan and iteration errors discard the partial batch.
	defer func() { _ = todayRows.Close() }()
	for todayRows.Next() {
		var id int64
		var platform string
		var today float64
		if err := todayRows.Scan(&id, &platform, &today); err != nil {
			return nil, false, err
		}
		stats := result[id]
		if stats == nil {
			continue
		}
		stats.TodayActualCost += today
		updated := false
		for index := range stats.ByPlatform {
			if stats.ByPlatform[index].Platform == platform {
				stats.ByPlatform[index].TodayActualCost = today
				updated = true
				break
			}
		}
		if !updated && platform != "" {
			stats.ByPlatform = append(stats.ByPlatform, usage.PlatformUsage{Platform: platform, TodayActualCost: today})
		}
	}
	if err := todayRows.Err(); err != nil {
		return nil, false, err
	}
	return result, true, nil
}
