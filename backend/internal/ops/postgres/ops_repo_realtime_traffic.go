package postgres

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/ops"
)

// ops_repo_realtime_traffic.go measures QPS and TPS for realtime and historical
// dashboards. Both use the same end-aligned minutes and half-open filters.
// A single query keeps the latest minute, peaks and raw totals in one snapshot.

// GetRealtimeTrafficSummary reads a positive raw window of at most one hour.
// @project-doc docs/operations/ops_monitoring_and_alerting.md#traffic_rates
func (r *Store) GetRealtimeTrafficSummary(ctx context.Context, filter *ops.OpsDashboardFilter) (*ops.OpsRealtimeTrafficSummary, error) {
	if r == nil || r.db == nil {
		return nil, fmt.Errorf("nil ops repository")
	}
	if filter == nil {
		return nil, fmt.Errorf("nil filter")
	}
	if filter.StartTime.IsZero() || filter.EndTime.IsZero() {
		return nil, fmt.Errorf("start_time/end_time required")
	}
	start, end := filter.StartTime.UTC(), filter.EndTime.UTC()
	if !start.Before(end) {
		return nil, fmt.Errorf("invalid time window")
	}
	if end.Sub(start) > time.Hour {
		return nil, fmt.Errorf("window too large")
	}
	qps, tps, err := r.queryTrafficRates(ctx, filter, start, end)
	if err != nil {
		return nil, err
	}
	return &ops.OpsRealtimeTrafficSummary{
		StartTime: start,
		EndTime:   end,
		Platform:  strings.TrimSpace(filter.Platform),
		GroupID:   filter.GroupID,
		QPS:       qps,
		TPS:       tps,
	}, nil
}

// queryTrafficRates rounds after aggregation. A missing last bucket is idle,
// even if an earlier minute had traffic.
func (r *Store) queryTrafficRates(ctx context.Context, filter *ops.OpsDashboardFilter, start, end time.Time) (ops.OpsRateSummary, ops.OpsRateSummary, error) {
	query, args := buildTrafficRatesSQL(filter, start, end)
	var requests, tokens int64
	var currentQPS, currentTPS, peakQPS, peakTPS float64
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&requests, &tokens, &currentQPS, &currentTPS, &peakQPS, &peakTPS); err != nil {
		return ops.OpsRateSummary{}, ops.OpsRateSummary{}, err
	}
	seconds := end.Sub(start).Seconds()
	summary := func(total int64, current, peak float64) ops.OpsRateSummary {
		return ops.OpsRateSummary{
			Current: roundTo1DP(current),
			Peak:    new(roundTo1DP(peak)),
			Avg:     roundTo1DP(safeDivideFloat64(float64(total), seconds)),
		}
	}
	return summary(requests, currentQPS, peakQPS), summary(tokens, currentTPS, peakTPS), nil
}

// buildTrafficRatesSQL anchors both sources to the exclusive upper bound. Only
// the oldest bin can be partial. The attribution constraint makes a nonnull user
// equivalent to user traffic and lets PostgreSQL use the ranking covering index.
func buildTrafficRatesSQL(filter *ops.OpsDashboardFilter, start, end time.Time) (string, []any) {
	usageJoin, usageWhere, usageArgs, next := buildUsageWhere(filter, start, end, 1)
	errorWhere, errorArgs, _ := buildErrorWhere(filter, start, end, next)
	q := `
WITH usage_buckets AS (
  SELECT
    date_bin(interval '1 minute', ul.created_at, $2::timestamptz) AS bucket,
    COUNT(*) AS req_cnt,
    COALESCE(SUM(ul.input_tokens + ul.output_tokens + ul.cache_creation_tokens + ul.cache_read_tokens), 0) AS token_cnt
  FROM usage_logs ul
  ` + usageJoin + `
  ` + usageWhere + `
    AND ul.user_id IS NOT NULL
  GROUP BY 1
),
error_buckets AS (
  SELECT date_bin(interval '1 minute', created_at, $2::timestamptz) AS bucket, COUNT(*) AS err_cnt
  FROM ops_error_logs
  ` + errorWhere + `
    AND status_code >= 400
  GROUP BY 1
),
combined AS (
  SELECT bucket,
         COALESCE(req_cnt, 0) + COALESCE(err_cnt, 0) AS requests,
         COALESCE(token_cnt, 0) AS tokens,
         EXTRACT(EPOCH FROM (bucket + interval '1 minute' - GREATEST(bucket, $1::timestamptz)))::float8 AS seconds
  FROM usage_buckets FULL OUTER JOIN error_buckets USING (bucket)
)
SELECT
  COALESCE(SUM(requests), 0),
  COALESCE(SUM(tokens), 0),
  COALESCE(MAX(requests / seconds) FILTER (WHERE bucket = $2::timestamptz - interval '1 minute'), 0),
  COALESCE(MAX(tokens / seconds) FILTER (WHERE bucket = $2::timestamptz - interval '1 minute'), 0),
  COALESCE(MAX(requests / seconds), 0),
  COALESCE(MAX(tokens / seconds), 0)
FROM combined`
	return q, append(usageArgs, errorArgs...)
}
