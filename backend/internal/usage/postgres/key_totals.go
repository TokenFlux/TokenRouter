package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/lib/pq"

	infrapostgres "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/settings/preaggregation"
)

// key_totals.go reads recent charged-usage totals and ordered page slices for
// API-key lists.
// API-key list rows show recent charges even for keys with no matching usage.
// Each requested key starts with a zero total, and both full-map and SQL-paged
// readers choose covered analytics or one raw query over the same single
// captured thirty-day range. The result uses actual_cost charged to users.

// apiKeyThirtyDayTotalsPlan holds the shared CTE body, bound arguments, and
// fallback logger prepared from a single captured clock instant.
type apiKeyThirtyDayTotalsPlan struct {
	cteBody       string    // CTE body defining totals(api_key_id, usage) without leading WITH
	args          []any     // ordered SQL arguments bound to cteBody
	usedAnalytics bool      // reports whether cteBody reads pre-aggregated rollups
	usageRepo     *Store    // store configured for fallback warning rate-limiting
	start         time.Time // inclusive thirty-day window start
	end           time.Time // exclusive thirty-day window end
}

// ReadAPIKeyUsageTotals returns actual-cost sums per key over thirty calendar
// days ending at one captured system time. Missing keys retain zero, duplicate
// IDs share one map entry, and an empty input returns an empty map without
// querying.
//
// Available analytics supplies the totals through the same fixed-now window
// predicate as PageAPIKeyIDsByUsage; an unavailable or failed analytics read
// retries the full raw [start, now) range. Raw rows are closed before success,
// and query, scan, iteration, or closing failures return an error.
func ReadAPIKeyUsageTotals(ctx context.Context, sqlq infrapostgres.Executor, preAggregation *preaggregation.PreAggregationSettingsService, keyIDs []int64) (map[int64]float64, error) {
	return readAPIKeyUsageTotalsAt(ctx, sqlq, preAggregation, keyIDs, time.Now())
}

// readAPIKeyUsageTotalsAt implements ReadAPIKeyUsageTotals against a single
// caller-captured clock instant so totals and SQL pagination share identical
// source-selection boundaries across midnight transitions.
func readAPIKeyUsageTotalsAt(
	ctx context.Context,
	sqlq infrapostgres.Executor,
	preAggregation *preaggregation.PreAggregationSettingsService,
	keyIDs []int64,
	now time.Time,
) (map[int64]float64, error) {
	result := make(map[int64]float64, len(keyIDs))
	if len(keyIDs) == 0 {
		return result, nil
	}
	for _, id := range keyIDs {
		result[id] = 0
	}

	plan := prepareAPIKeyThirtyDayTotalsPlan(ctx, sqlq, preAggregation, keyIDs, now)
	if plan.usedAnalytics {
		analyticsTotals, err := queryAPIKeyTotalsMap(ctx, sqlq, keyIDs, "WITH "+plan.cteBody+" SELECT api_key_id, usage FROM totals", plan.args...)
		if err == nil {
			return analyticsTotals, nil
		}
		plan.usageRepo.logUsageAnalyticsFallback("api_key_list_usage", err)
	}

	// An unavailable or failed analytics attempt contributes no partial totals;
	// query the complete [start, end) range from raw usage_logs.
	rawCTE, rawArgs := rawAPIKeyThirtyDayTotalsCTE(keyIDs, plan.start, plan.end)
	return queryAPIKeyTotalsMap(ctx, sqlq, keyIDs, "WITH "+rawCTE+" SELECT api_key_id, usage FROM totals", rawArgs...)
}

// PageAPIKeyIDsByUsage sorts distinct candidate keyIDs in SQL by thirty-day
// actual_cost with matching-direction ID tie-breaking and returns the requested
// LIMIT/OFFSET slice. Keys with no usage in the window sort with zero usage,
// and empty, negative, or out-of-bounds offsets return an allocated empty slice
// without querying SQL.
//
// Covered Usage pre-aggregation supplies the thirty-day totals through the same
// single-instant window selection as ReadAPIKeyUsageTotals; otherwise raw
// usage_logs answers the identical [start, now) window.
func PageAPIKeyIDsByUsage(
	ctx context.Context,
	sqlq infrapostgres.Executor,
	preAggregation *preaggregation.PreAggregationSettingsService,
	keyIDs []int64,
	ascending bool,
	limit, offset int,
) ([]int64, error) {
	return pageAPIKeyIDsByUsageAt(ctx, sqlq, preAggregation, keyIDs, ascending, limit, offset, time.Now())
}

// pageAPIKeyIDsByUsageAt implements PageAPIKeyIDsByUsage against a caller-chosen
// clock instant so midnight watermark boundaries can be tested deterministically.
func pageAPIKeyIDsByUsageAt(
	ctx context.Context,
	sqlq infrapostgres.Executor,
	preAggregation *preaggregation.PreAggregationSettingsService,
	keyIDs []int64,
	ascending bool,
	limit, offset int,
	now time.Time,
) ([]int64, error) {
	if len(keyIDs) == 0 || limit <= 0 || offset < 0 || offset >= len(keyIDs) {
		return []int64{}, nil
	}

	orderClause := "ORDER BY COALESCE(t.usage, 0) DESC, c.id DESC"
	if ascending {
		orderClause = "ORDER BY COALESCE(t.usage, 0) ASC, c.id ASC"
	}

	plan := prepareAPIKeyThirtyDayTotalsPlan(ctx, sqlq, preAggregation, keyIDs, now)
	if plan.usedAnalytics {
		limitPos := len(plan.args) + 1
		offsetPos := len(plan.args) + 2
		query := fmt.Sprintf(`
			WITH candidates AS (
				SELECT DISTINCT id
				FROM unnest($1::bigint[]) AS c(id)
			),
			%s
			SELECT c.id
			FROM candidates c
			LEFT JOIN totals t ON t.api_key_id = c.id
			%s
			LIMIT $%d OFFSET $%d
		`, plan.cteBody, orderClause, limitPos, offsetPos)
		args := append(append([]any(nil), plan.args...), limit, offset)
		pageIDs, queryErr := queryPagedAPIKeyIDs(ctx, sqlq, query, args...)
		if queryErr == nil {
			return pageIDs, nil
		}
		plan.usageRepo.logUsageAnalyticsFallback("api_key_list_usage", queryErr)
	}

	rawCTE, rawArgs := rawAPIKeyThirtyDayTotalsCTE(keyIDs, plan.start, plan.end)
	rawQuery := fmt.Sprintf(`
		WITH candidates AS (
			SELECT DISTINCT id
			FROM unnest($1::bigint[]) AS c(id)
		),
		%s
		SELECT c.id
		FROM candidates c
		LEFT JOIN totals t ON t.api_key_id = c.id
		%s
		LIMIT $4 OFFSET $5
	`, rawCTE, orderClause)
	return queryPagedAPIKeyIDs(ctx, sqlq, rawQuery, append(rawArgs, limit, offset)...)
}

// prepareAPIKeyThirtyDayTotalsPlan resolves the shared thirty-day [start, now)
// source selection once from now without re-sampling system time.
func prepareAPIKeyThirtyDayTotalsPlan(
	ctx context.Context,
	sqlq infrapostgres.Executor,
	preAggregation *preaggregation.PreAggregationSettingsService,
	keyIDs []int64,
	now time.Time,
) apiKeyThirtyDayTotalsPlan {
	// Capture start from the same clock sample so pre-aggregation and raw
	// fallback evaluate identical thirty-day endpoints across DST transitions.
	start := now.AddDate(0, 0, -30)
	plan := apiKeyThirtyDayTotalsPlan{start: start, end: now}
	if preAggregation == nil {
		return plan
	}
	usageRepo := &Store{
		sql:            sqlq,
		preAggregation: preAggregation,
		calendar:       timezone.NewCalendarWithClock(now.Location(), func() time.Time { return now }),
	}
	plan.usageRepo = usageRepo
	window, ok, err := usageRepo.resolveAPIKeyThirtyDayAnalyticsWindow(ctx, start, now)
	if err != nil {
		usageRepo.logUsageAnalyticsFallback("api_key_list_usage", err)
		return plan
	}
	if !ok {
		return plan
	}
	dailySplit := window.dailySplit()
	plan.cteBody = `
		combined AS (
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
		),
		totals AS (
			SELECT api_key_id, COALESCE(SUM(actual_cost), 0)::float8 AS usage
			FROM combined
			GROUP BY api_key_id
		)`
	plan.args = append([]any{
		pq.Array(keyIDs), window.start, window.end, window.aggregateStart,
		window.aggregateEnd, window.rawTailStart,
	}, dailySplit.args()...)
	plan.usedAnalytics = true
	return plan
}

// rawAPIKeyThirtyDayTotalsCTE returns the raw usage_logs CTE body and arguments
// for [start, end).
func rawAPIKeyThirtyDayTotalsCTE(keyIDs []int64, start, end time.Time) (string, []any) {
	cte := `
		totals AS (
			SELECT api_key_id, COALESCE(SUM(actual_cost), 0)::float8 AS usage
			FROM usage_logs
			WHERE api_key_id = ANY($1)
			  AND created_at >= $2
			  AND created_at < $3
			GROUP BY api_key_id
		)`
	return cte, []any{pq.Array(keyIDs), start, end}
}

// queryAPIKeyTotalsMap executes query and populates a zero-initialized map for
// every requested keyID. Scan, iteration, and close errors reject the map.
func queryAPIKeyTotalsMap(ctx context.Context, sqlq infrapostgres.Executor, keyIDs []int64, query string, args ...any) (map[int64]float64, error) {
	result := make(map[int64]float64, len(keyIDs))
	for _, id := range keyIDs {
		result[id] = 0
	}
	rows, err := sqlq.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var keyID int64
		var total float64
		if err := rows.Scan(&keyID, &total); err != nil {
			// Stop consuming after a scan failure and release its result rows; return
			// the scan error that made these key totals unusable.
			_ = rows.Close()
			return nil, err
		}
		result[keyID] = total
	}
	// Finish the result stream before returning its map. A Close failure rejects
	// these totals just as an iteration failure does, while releasing the rows.
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// queryPagedAPIKeyIDs executes query and collects ordered key IDs into a
// non-nil slice. Scan, iteration, and close errors reject the page.
func queryPagedAPIKeyIDs(ctx context.Context, sqlq infrapostgres.Executor, query string, args ...any) ([]int64, error) {
	rows, err := sqlq.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	pageIDs := make([]int64, 0)
	for rows.Next() {
		var keyID int64
		if err := rows.Scan(&keyID); err != nil {
			// Release result rows immediately on scan failure while keeping the scan
			// error authoritative.
			_ = rows.Close()
			return nil, err
		}
		pageIDs = append(pageIDs, keyID)
	}
	// Close rows before returning so cursor failures reject the page alongside
	// iteration errors.
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return pageIDs, nil
}
