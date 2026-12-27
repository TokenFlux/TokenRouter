package postgres

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	infrapostgres "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// usage_log_repo_dashboard.go calculates administrator, user, and API-key
// dashboard counters and recent request rates.
// Dashboard counters combine current entity state with retained usage and recent
// request rates. User-visible scope includes the acting user's records and
// current owned-team usage, excluding owner records from the team branch so one
// request contributes once.
//
// Pool-backed stores run independent queries concurrently. Global usage and
// activity share dashboard_totals.go's retained history and local calendar
// rules. Entity counts and five-minute rates remain independent of rollups.

// getPerformanceStats returns integer five-minute RPM and text TPM for the
// selected actor/owned-team scope. Nonpositive user IDs select global records;
// cache tokens are excluded, and the lower-only time filter includes
// future-dated usage.
func (r *Store) getPerformanceStats(ctx context.Context, userID int64, includeOwnedTeam bool) (rpm, tpm int64, err error) {
	fiveMinutesAgo := time.Now().Add(-5 * time.Minute)
	args := []any{fiveMinutesAgo}
	source, scopeCondition, args, err := r.buildUsageLogScopeSource(ctx, args, userID, includeOwnedTeam, "")
	if err != nil {
		return 0, 0, err
	}
	query := `
		SELECT
			COUNT(*) as request_count,
			COALESCE(SUM(input_tokens + output_tokens), 0) as token_count
		FROM ` + source + `
		WHERE created_at >= $1 AND request_source = 'user'`
	if scopeCondition != "" {
		query += " AND " + scopeCondition
	}

	var requestCount int64
	var tokenCount int64
	if err := infrapostgres.ScanSingleRow(ctx, r.sql, query, args, &requestCount, &tokenCount); err != nil {
		return 0, 0, err
	}
	// Convert five-minute counts to integer per-minute averages, truncating
	// fractions.
	return requestCount / 5, tokenCount / 5, nil
}

// runDashboardQueries executes independent callbacks using the store's
// connection capability. A store without a concrete pool runs them serially and
// returns the first error, allowing transaction-backed callbacks to share one
// connection.
//
// Pool-backed callbacks run through an errgroup whose context cancels siblings
// after a failure. Callbacks own their disjoint output fields and complete
// before the group result returns. The method joins the group before callers
// publish aggregate response fields, so a failed member can make the caller
// discard all partially populated dashboard data.
func (r *Store) runDashboardQueries(ctx context.Context, queries ...func(context.Context) error) error {
	// Single-connection executors reuse their selected transaction connection;
	// finish each callback before the next begins so its result rows can be
	// released.
	if r.db == nil {
		for _, query := range queries {
			if err := query(ctx); err != nil {
				return err
			}
		}
		return nil
	}

	// Independent pool queries can use different connections. Join their results
	// before publishing the dashboard, and let an error cancel remaining callbacks.
	group, groupCtx := errgroup.WithContext(ctx)
	for _, query := range queries {
		group.Go(func() error { return query(groupCtx) })
	}
	return group.Wait()
}

// GetDashboardStats returns retained global usage, current entity counts
// and recent rates at the server calendar's cutoff.
func (r *Store) GetDashboardStats(ctx context.Context) (*usage.DashboardStats, error) {
	now := r.calendar.Now()
	return r.dashboardStats(ctx, time.Unix(0, 0), now, now, r.preAggregation == nil || r.preAggregation.UsageEnabled(ctx))
}

// GetDashboardStatsWithRange restricts raw totals to [start, end). Today's
// activity and entity state still use the current server calendar.
func (r *Store) GetDashboardStatsWithRange(ctx context.Context, start, end time.Time) (*usage.DashboardStats, error) {
	if !end.After(start) {
		return nil, errors.New("invalid statistics time range")
	}
	return r.dashboardStats(ctx, start, end, r.calendar.Now(), false)
}

// dashboardStats publishes the counters only after all independent reads succeed.
func (r *Store) dashboardStats(ctx context.Context, start, end, now time.Time, aggregate bool) (*usage.DashboardStats, error) {
	stats := &usage.DashboardStats{}
	err := r.runDashboardQueries(ctx,
		func(ctx context.Context) error {
			return r.fillDashboardEntityStats(ctx, stats, r.calendar.StartOfDay(now), now)
		},
		func(ctx context.Context) error {
			return r.queryDashboardUsage(ctx, start, end, now, aggregate, func(q usageAnalyticsQuery) error {
				return r.scanDashboardTotals(ctx, q, stats)
			})
		},
		func(ctx context.Context) error {
			var err error
			stats.Rpm, stats.Tpm, err = r.getPerformanceStats(ctx, 0, false)
			return err
		})
	if err != nil {
		return nil, err
	}
	return stats, nil
}

// fillDashboardEntityStats fills current nondeleted user, key, and provider
// counters in stats. Calendar midnight identifies today's new users, and now
// tests active rate-limit/overload deadlines; provider categories can overlap
// and callbacks write separate fields.
func (r *Store) fillDashboardEntityStats(ctx context.Context, stats *usage.DashboardStats, todayUTC, now time.Time) error {
	userStatsQuery := `
		SELECT
			COUNT(*) as total_users,
			COUNT(CASE WHEN created_at >= $1 THEN 1 END) as today_new_users
		FROM users
		WHERE deleted_at IS NULL
	`
	apiKeyStatsQuery := `
		SELECT
			COUNT(*) as total_api_keys,
			COUNT(CASE WHEN status = $1 THEN 1 END) as active_api_keys
		FROM api_keys
		WHERE deleted_at IS NULL
	`
	providerStatsQuery := `
		SELECT
			COUNT(*) as total_providers,
			COUNT(CASE WHEN status = $1 AND schedulable = true THEN 1 END) as normal_providers,
			COUNT(CASE WHEN status = $2 THEN 1 END) as error_providers,
			COUNT(CASE WHEN rate_limited_at IS NOT NULL AND rate_limit_reset_at > $3 THEN 1 END) as ratelimit_providers,
			COUNT(CASE WHEN overload_until IS NOT NULL AND overload_until > $4 THEN 1 END) as overload_providers
		FROM providers
		WHERE deleted_at IS NULL
	`
	return r.runDashboardQueries(
		ctx,
		func(queryCtx context.Context) error {
			return infrapostgres.ScanSingleRow(queryCtx, r.sql, userStatsQuery, []any{todayUTC}, &stats.TotalUsers, &stats.TodayNewUsers)
		},
		func(queryCtx context.Context) error {
			return infrapostgres.ScanSingleRow(queryCtx, r.sql, apiKeyStatsQuery, []any{identity.StatusActive}, &stats.TotalAPIKeys, &stats.ActiveAPIKeys)
		},
		func(queryCtx context.Context) error {
			return infrapostgres.ScanSingleRow(
				queryCtx, r.sql, providerStatsQuery,
				[]any{identity.StatusActive, provider.StatusError, now, now},
				&stats.TotalProviders, &stats.NormalProviders, &stats.ErrorProviders,
				&stats.RateLimitProviders, &stats.OverloadProviders,
			)
		},
	)
}

// GetUserDashboardStats returns retained actor and current owned-team metrics,
// key counts, and recent rates. Usable multidimensional analytics supplies the
// response; an unavailable or failed attempt chooses the complete raw dashboard.
//
// Raw actor and team branches exclude duplicate owner rows and use one scan for
// all-time and today sums. Today begins at Calendar midnight with no upper
// bound, including future-dated records. Duration averages count observed
// duration values, and key, usage, and rate callbacks write distinct fields
// before their executor-aware runner is joined. The caller authorizes the user's
// owner-visible scope.
func (r *Store) GetUserDashboardStats(ctx context.Context, userID int64) (*usage.UserDashboardStats, error) {
	// Analytics availability or query failure selects a complete raw dashboard;
	// accumulated fields from an unsuccessful analytics attempt are discarded.
	if stats, ok, err := r.getUserDashboardStatsFromAnalytics(ctx, userID); err == nil && ok {
		return stats, nil
	} else if err != nil {
		r.logUsageAnalyticsFallback("user_dashboard", err)
	}
	stats := &usage.UserDashboardStats{}
	today := r.calendar.Today()
	teamID, err := r.getOwnedTeamID(ctx, userID)
	if err != nil {
		return nil, err
	}

	// Actor and owned-team branches share the selected scope. Excluding owner rows
	// from the team branch keeps the key counts consistent with usage ownership.
	loadAPIKeyStats := func(queryCtx context.Context) error {
		return infrapostgres.ScanSingleRow(queryCtx, r.sql, `
			WITH scoped AS (
				SELECT status FROM api_keys
				WHERE deleted_at IS NULL AND user_id = $1
				UNION ALL
				SELECT status FROM api_keys
				WHERE deleted_at IS NULL AND $2 > 0 AND team_id = $2 AND user_id <> $1
			)
			SELECT COUNT(*), COUNT(*) FILTER (WHERE status = $3) FROM scoped
		`, []any{userID, teamID, identity.StatusActive}, &stats.TotalAPIKeys, &stats.ActiveAPIKeys)
	}

	// The same disjoint actor/team source supplies retained and lower-only today
	// sums; one scan also counts observed durations for the user average.
	var totalDuration, durationCount int64
	usageStatsQuery := `
		WITH scoped AS (
			SELECT created_at, input_tokens, output_tokens, cache_creation_tokens,
			       cache_read_tokens, total_cost, actual_cost, duration_ms
			FROM usage_logs WHERE user_id = $1
			UNION ALL
			SELECT created_at, input_tokens, output_tokens, cache_creation_tokens,
			       cache_read_tokens, total_cost, actual_cost, duration_ms
			FROM usage_logs
			WHERE $2 > 0 AND team_id = $2 AND user_id <> $1
		)
		SELECT
			COUNT(*), COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0),
			COALESCE(SUM(cache_creation_tokens), 0), COALESCE(SUM(cache_read_tokens), 0),
			COALESCE(SUM(total_cost), 0), COALESCE(SUM(actual_cost), 0),
			COALESCE(SUM(COALESCE(duration_ms, 0)), 0), COUNT(duration_ms),
			COUNT(*) FILTER (WHERE created_at >= $3),
			COALESCE(SUM(input_tokens) FILTER (WHERE created_at >= $3), 0),
			COALESCE(SUM(output_tokens) FILTER (WHERE created_at >= $3), 0),
			COALESCE(SUM(cache_creation_tokens) FILTER (WHERE created_at >= $3), 0),
			COALESCE(SUM(cache_read_tokens) FILTER (WHERE created_at >= $3), 0),
			COALESCE(SUM(total_cost) FILTER (WHERE created_at >= $3), 0),
			COALESCE(SUM(actual_cost) FILTER (WHERE created_at >= $3), 0)
		FROM scoped
	`
	loadUsageStats := func(queryCtx context.Context) error {
		return infrapostgres.ScanSingleRow(
			queryCtx,
			r.sql,
			usageStatsQuery,
			[]any{userID, teamID, today},
			&stats.TotalRequests,
			&stats.TotalInputTokens,
			&stats.TotalOutputTokens,
			&stats.TotalCacheCreationTokens,
			&stats.TotalCacheReadTokens,
			&stats.TotalCost,
			&stats.TotalActualCost,
			&totalDuration,
			&durationCount,
			&stats.TodayRequests,
			&stats.TodayInputTokens,
			&stats.TodayOutputTokens,
			&stats.TodayCacheCreationTokens,
			&stats.TodayCacheReadTokens,
			&stats.TodayCost,
			&stats.TodayActualCost,
		)
	}

	// Recent-rate rows use a separate lower time bound from retained totals,
	// keeping the short-window scan independent of the dashboard's all-time row
	// count.
	var rpm, tpm int64
	loadPerformanceStats := func(queryCtx context.Context) error {
		var performanceErr error
		rpm, tpm, performanceErr = r.getPerformanceStatsForScope(queryCtx, userID, teamID)
		return performanceErr
	}
	if err := r.runDashboardQueries(ctx, loadAPIKeyStats, loadUsageStats, loadPerformanceStats); err != nil {
		return nil, err
	}
	if durationCount > 0 {
		// User dashboard duration averages include observed timings and omit NULL
		// durations.
		stats.AverageDurationMs = float64(totalDuration) / float64(durationCount)
	}
	stats.TotalTokens = stats.TotalInputTokens + stats.TotalOutputTokens + stats.TotalCacheCreationTokens + stats.TotalCacheReadTokens
	stats.TodayTokens = stats.TodayInputTokens + stats.TodayOutputTokens + stats.TodayCacheCreationTokens + stats.TodayCacheReadTokens

	stats.Rpm = rpm
	stats.Tpm = tpm

	return stats, nil
}

// getPerformanceStatsByAPIKey returns integer five-minute RPM and TPM for the
// selected key. TPM includes creation/read-cache tokens along with input/output
// tokens, and its lower-only time range can count future-dated records.
func (r *Store) getPerformanceStatsByAPIKey(ctx context.Context, apiKeyID int64) (rpm, tpm int64, err error) {
	fiveMinutesAgo := time.Now().Add(-5 * time.Minute)
	query := `
		SELECT
			COUNT(*) as request_count,
			COALESCE(SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens), 0) as token_count
		FROM usage_logs
		WHERE created_at >= $1 AND api_key_id = $2`
	args := []any{fiveMinutesAgo, apiKeyID}

	var requestCount int64
	var tokenCount int64
	if err := infrapostgres.ScanSingleRow(ctx, r.sql, query, args, &requestCount, &tokenCount); err != nil {
		return 0, 0, err
	}
	// Convert five-minute counts to integer per-minute averages, truncating
	// fractions.
	return requestCount / 5, tokenCount / 5, nil
}

// GetAPIKeyDashboardStats returns retained key totals, today values, and raw
// recent rates. It first tries the key analytics helper; an error or unavailable
// source discards that attempt and computes both totals in one raw scan.
//
// Today begins at Calendar midnight and both totals include future-dated raw
// records. The duration average counts nonnull values, while reported
// TotalAPIKeys and ActiveAPIKeys are fixed at one for this selected-key view.
// Recent rates always read raw records independently, and any required read
// failure aborts the response.
func (r *Store) GetAPIKeyDashboardStats(ctx context.Context, apiKeyID int64) (*usage.UserDashboardStats, error) {
	stats, aggregated, err := r.getAPIKeyDashboardStatsFromAnalytics(ctx, apiKeyID)
	if err != nil {
		r.logUsageAnalyticsFallback("api_key_dashboard", err)
	}
	if err != nil || !aggregated {
		stats = &usage.UserDashboardStats{}
		// Failed or unavailable analytics leaves both summaries to one raw scan; the
		// lower-only today predicate includes future-dated rows along with retained
		// totals.
		query := `SELECT COUNT(*), COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0),
			COALESCE(SUM(cache_creation_tokens), 0), COALESCE(SUM(cache_read_tokens), 0),
			COALESCE(SUM(total_cost), 0), COALESCE(SUM(actual_cost), 0), COALESCE(AVG(duration_ms), 0),
			COUNT(*) FILTER (WHERE created_at >= $2),
			COALESCE(SUM(input_tokens) FILTER (WHERE created_at >= $2), 0),
			COALESCE(SUM(output_tokens) FILTER (WHERE created_at >= $2), 0),
			COALESCE(SUM(cache_creation_tokens) FILTER (WHERE created_at >= $2), 0),
			COALESCE(SUM(cache_read_tokens) FILTER (WHERE created_at >= $2), 0),
			COALESCE(SUM(total_cost) FILTER (WHERE created_at >= $2), 0),
			COALESCE(SUM(actual_cost) FILTER (WHERE created_at >= $2), 0)
			FROM usage_logs WHERE api_key_id = $1`
		if err := infrapostgres.ScanSingleRow(ctx, r.sql, query, []any{apiKeyID, r.calendar.Today()},
			&stats.TotalRequests, &stats.TotalInputTokens, &stats.TotalOutputTokens,
			&stats.TotalCacheCreationTokens, &stats.TotalCacheReadTokens,
			&stats.TotalCost, &stats.TotalActualCost, &stats.AverageDurationMs,
			&stats.TodayRequests, &stats.TodayInputTokens, &stats.TodayOutputTokens,
			&stats.TodayCacheCreationTokens, &stats.TodayCacheReadTokens,
			&stats.TodayCost, &stats.TodayActualCost); err != nil {
			return nil, err
		}
	}
	stats.TotalAPIKeys = 1
	stats.ActiveAPIKeys = 1
	stats.TotalTokens = stats.TotalInputTokens + stats.TotalOutputTokens + stats.TotalCacheCreationTokens + stats.TotalCacheReadTokens
	stats.TodayTokens = stats.TodayInputTokens + stats.TodayOutputTokens + stats.TodayCacheCreationTokens + stats.TodayCacheReadTokens
	// Read recent rates directly from usage records even when totals use analytics,
	// so their request/token counters do not wait for the rollup watermark.
	rpm, tpm, err := r.getPerformanceStatsByAPIKey(ctx, apiKeyID)
	if err != nil {
		return nil, err
	}
	stats.Rpm = rpm
	stats.Tpm = tpm
	return stats, nil
}

// startOfLocalHour keeps the observed offset when a clock hour repeats at
// the end of daylight saving time.
func startOfLocalHour(t time.Time, loc *time.Location) time.Time {
	local := t.In(loc)
	return local.Add(-time.Duration(local.Minute())*time.Minute - time.Duration(local.Second())*time.Second - time.Duration(local.Nanosecond()))
}
