package usage

import (
	"context"
	"time"
)

// dashboard_cached_reports.go caches spending rankings and batch user and
// API-key cost summaries.
// Spending rankings and batch cost summaries reuse query results for a fixed
// cache lifetime. Ranking keys contain UTC start and end text at second
// precision plus the limit, while RankingReport retains the range values used
// by the stored result for HTTP display.
//
// Batch-user keys also contain the service calendar's current date,
// separating their today totals across midnight. Batch-key keys contain the
// requested IDs alone, so their today totals remain reusable until
// expiration. Spending rankings coalesce concurrent misses per key through
// context-aware singleflight loading, while batch summary methods perform
// direct lookup, query, and insertion. querycache copies supported result
// collections when storing and reading them.

// RankingReport carries spending rows together with their query range for
// HTTP display.
type RankingReport struct {
	Data *UserSpendingRankingResponse // queried spending ranking result
	// Start and End retain the range supplied on the stored query. UTC
	// second-precision keys can match inputs with different locations or
	// fractional seconds.
	Start, End time.Time // Start: query beginning; End: exclusive query ending
}

// GetUserSpendingRankingCached returns ranking data and its stored range,
// with a boolean indicating a cache lookup hit. The caller supplies a
// constructed service, a nonnil context, and a valid query range; repository
// errors, caller cancellation, and unexpected payload types are returned.
//
// The key serializes UTC bounds at second precision, while the payload
// retains the first flight's supplied time values. Concurrent misses with
// matching keys share one repository query through GetOrLoadContext while
// observing each waiter's cancellation independently, and querycache clones
// RankingReport collections for storage and reads.
func (s *DashboardService) GetUserSpendingRankingCached(ctx context.Context, start, end time.Time, limit int) (RankingReport, bool, error) {
	key := mustMarshalDashboardCacheKey(struct {
		// Start and End serialize UTC bounds at second precision. Their text can
		// identify one ranking entry across caller locations and fractional seconds.
		Start string `json:"start"` // UTC query start text
		End   string `json:"end"`   // UTC query end text
		Limit int    `json:"limit"` // requested ranking row limit
	}{start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339), limit})
	entry, hit, err := s.queryCaches.ranking.GetOrLoadContext(ctx, key, func(shared context.Context) (any, error) {
		data, loadErr := s.GetUserSpendingRanking(shared, start, end, limit)
		if loadErr != nil {
			return nil, loadErr
		}
		return RankingReport{Data: data, Start: start, End: end}, nil
	})
	if err != nil {
		return RankingReport{}, hit, err
	}
	v, err := snapshotPayloadAs[RankingReport](entry.Payload)
	return v, hit, err
}

// GetBatchUsersUsageCached returns batch user charges and cache-hit status
// for the supplied ID list. The key retains ID order and includes
// Calendar.Today; repository zero-range defaults determine the total-cost
// reporting period.
func (s *DashboardService) GetBatchUsersUsageCached(ctx context.Context, ids []int64) (map[int64]*BatchUserUsageStats, bool, error) {
	key := mustMarshalDashboardCacheKey(struct {
		V       int     `json:"v"`        // batch user key version
		Day     string  `json:"day"`      // calendar today date text
		UserIDs []int64 `json:"user_ids"` // ordered queried user identifiers
	}{2, s.calendar.Today().Format("2006-01-02"), ids})
	if e, ok := s.queryCaches.batchUsers.Get(key); ok {
		v, err := snapshotPayloadAs[map[int64]*BatchUserUsageStats](e.Payload)
		return v, true, err
	}
	v, err := s.GetBatchUserUsageStats(ctx, ids, time.Time{}, time.Time{})
	if err != nil {
		return nil, false, err
	}
	s.queryCaches.batchUsers.SetNoReturn(key, v)
	return v, false, nil
}

// GetBatchKeysUsageCached returns batch key charges and cache-hit status for
// the supplied ID list. The key retains ID order and omits the date, so today
// totals can remain cached across midnight until expiration.
func (s *DashboardService) GetBatchKeysUsageCached(ctx context.Context, ids []int64) (map[int64]*BatchAPIKeyUsageStats, bool, error) {
	key := mustMarshalDashboardCacheKey(struct {
		APIKeyIDs []int64 `json:"api_key_ids"` // ordered queried key identifiers
	}{ids})
	if e, ok := s.queryCaches.batchKeys.Get(key); ok {
		v, err := snapshotPayloadAs[map[int64]*BatchAPIKeyUsageStats](e.Payload)
		return v, true, err
	}
	v, err := s.GetBatchAPIKeyUsageStats(ctx, ids, time.Time{}, time.Time{})
	if err != nil {
		return nil, false, err
	}
	s.queryCaches.batchKeys.SetNoReturn(key, v)
	return v, false, nil
}
