package usage

import (
	"context"
	"fmt"
	"time"

	infraerrors "github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/pkg/pagination"
	"github.com/TokenFlux/TokenRouter/internal/pkg/querycache"
)

// service.go serves usage-history and reporting queries through the configured
// repository.
// Usage records populate user history, administrator diagnostics, and chart
// summaries after gateway completion writes them. Query methods forward unified
// filter shapes and model dimensions directly to the injected repository, while
// access control remains with each HTTP or module caller.

// ErrUsageLogNotFound identifies an absent usage row for repository and HTTP
// callers, allowing the standard application-error mapper to return not found.
var ErrUsageLogNotFound = infraerrors.NotFound("USAGE_LOG_NOT_FOUND", "usage log not found")

// UsageService exposes recorded usage queries through persistence and a
// short-lived statistics snapshot cache.
type UsageService struct {
	performanceQueryCache *querycache.Cache  // administrator performance series
	statsQueryCache       *querycache.Cache  // administrator statistics snapshot cache
	usageRepo             UsageLogRepository // recorded usage persistence dependency
}

// NewUsageService binds recorded-usage queries and creates a thirty-second
// statistics cache backed by usageRepo.
func NewUsageService(usageRepo UsageLogRepository) *UsageService {
	return &UsageService{
		performanceQueryCache: querycache.NewCache(30 * time.Second),
		statsQueryCache:       querycache.NewCache(30 * time.Second),
		usageRepo:             usageRepo,
	}
}

// GetByID returns a usage record selected by its database row ID. A missing
// row retains ErrUsageLogNotFound in the wrapped error chain, allowing callers
// to distinguish absence before deciding how to expose request metadata.
func (s *UsageService) GetByID(ctx context.Context, id int64) (*UsageLog, error) {
	log, err := s.usageRepo.GetByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get usage log: %w", err)
	}
	return log, nil
}

// ListByUser returns a page of records for the supplied acting user.
func (s *UsageService) ListByUser(ctx context.Context, userID int64, params pagination.PaginationParams) ([]UsageLog, *pagination.PaginationResult, error) {
	logs, pagination, err := s.usageRepo.ListByUser(ctx, userID, params)
	if err != nil {
		return nil, nil, fmt.Errorf("list usage logs: %w", err)
	}
	return logs, pagination, nil
}

// ListByAPIKey returns a page of records for the supplied API key.
func (s *UsageService) ListByAPIKey(ctx context.Context, apiKeyID int64, params pagination.PaginationParams) ([]UsageLog, *pagination.PaginationResult, error) {
	logs, pagination, err := s.usageRepo.ListByAPIKey(ctx, apiKeyID, params)
	if err != nil {
		return nil, nil, fmt.Errorf("list usage logs: %w", err)
	}
	return logs, pagination, nil
}

// ListByProvider returns a page of records for the supplied execution provider.
func (s *UsageService) ListByProvider(ctx context.Context, providerID int64, params pagination.PaginationParams) ([]UsageLog, *pagination.PaginationResult, error) {
	logs, pagination, err := s.usageRepo.ListByProvider(ctx, providerID, params)
	if err != nil {
		return nil, nil, fmt.Errorf("list usage logs: %w", err)
	}
	return logs, pagination, nil
}

// GetUsageRanking returns public billing-user ranks and totals for a half-open
// range. PostgreSQL defaults nonpositive limits to twenty and unrecognized sort
// metrics to total tokens; the HTTP caller applies configured field visibility
// to the complete returned counters.
func (s *UsageService) GetUsageRanking(ctx context.Context, startTime, endTime time.Time, limit int, sortBy UsageRankingSortBy) (*UsageRankingResponse, error) {
	ranking, err := s.usageRepo.GetUsageRanking(ctx, startTime, endTime, limit, sortBy)
	if err != nil {
		return nil, fmt.Errorf("get usage ranking: %w", err)
	}
	return ranking, nil
}

// Delete removes the selected usage row through the repository. Callers
// authorize this administrator operation and coordinate any report repair
// needed after deletion, because this method performs no aggregation or cache
// invalidation. PostgreSQL also succeeds when the selected row is already absent.
func (s *UsageService) Delete(ctx context.Context, id int64) error {
	if err := s.usageRepo.Delete(ctx, id); err != nil {
		return fmt.Errorf("delete usage log: %w", err)
	}
	return nil
}

// GetUserDashboardStats returns totals for the user's records and their
// currently owned team's usage. PostgreSQL includes owner rows once and bases
// duration averages on records with observed durations, keeping missing
// observations out of that denominator.
func (s *UsageService) GetUserDashboardStats(ctx context.Context, userID int64) (*UserDashboardStats, error) {
	stats, err := s.usageRepo.GetUserDashboardStats(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("get user dashboard stats: %w", err)
	}
	return stats, nil
}

// GetAPIKeyDashboardStats returns a key's retained totals and today's values,
// including future-dated records. PostgreSQL computes recent RPM and TPM from
// raw records and averages observed durations; callers authenticate the key
// before using this query as a gateway summary.
func (s *UsageService) GetAPIKeyDashboardStats(ctx context.Context, apiKeyID int64) (*UserDashboardStats, error) {
	stats, err := s.usageRepo.GetAPIKeyDashboardStats(ctx, apiKeyID)
	if err != nil {
		return nil, fmt.Errorf("get api key dashboard stats: %w", err)
	}
	return stats, nil
}

// GetUserUsageTrendByUserID returns bucketed usage for the user and their
// currently owned team over a half-open range. PostgreSQL uses daily formatting
// for unsupported granularity values, while ownership is resolved at query time.
func (s *UsageService) GetUserUsageTrendByUserID(ctx context.Context, userID int64, startTime, endTime time.Time, granularity string) ([]TrendDataPoint, error) {
	trend, err := s.usageRepo.GetUserUsageTrendByUserID(ctx, userID, startTime, endTime, granularity)
	if err != nil {
		return nil, fmt.Errorf("get user usage trend: %w", err)
	}
	return trend, nil
}

// GetUsageTrendWithFilters returns trend buckets over a half-open range using
// the unified usage filter object. Unknown granularities use daily formatting
// in PostgreSQL; UsageLogRepository documents its legacy request-ID path.
func (s *UsageService) GetUsageTrendWithFilters(ctx context.Context, startTime, endTime time.Time, granularity string, filters UsageLogFilters) ([]TrendDataPoint, error) {
	trend, err := s.usageRepo.GetUsageTrendWithUsageFilters(ctx, startTime, endTime, granularity, filters)
	if err != nil {
		return nil, fmt.Errorf("get usage trend with filters: %w", err)
	}
	return trend, nil
}

// GetUserModelStats returns request-model totals for the user and their
// currently owned team over a half-open range. PostgreSQL reads the current
// ownership relation while keeping owner rows in one scope branch.
func (s *UsageService) GetUserModelStats(ctx context.Context, userID int64, startTime, endTime time.Time) ([]ModelStat, error) {
	stats, err := s.usageRepo.GetUserModelStats(ctx, userID, startTime, endTime)
	if err != nil {
		return nil, fmt.Errorf("get user model stats: %w", err)
	}
	return stats, nil
}

// GetModelStatsWithFiltersBySource normalizes modelSource and returns totals
// grouped by that model dimension under the unified usage filters. Unrecognized
// model sources default to requested-model grouping before calling storage.
func (s *UsageService) GetModelStatsWithFiltersBySource(ctx context.Context, startTime, endTime time.Time, filters UsageLogFilters, modelSource string) ([]ModelStat, error) {
	normalizedSource := NormalizeModelSource(modelSource)
	stats, err := s.usageRepo.GetModelStatsWithUsageFiltersBySource(ctx, startTime, endTime, filters, normalizedSource)
	if err != nil {
		return nil, fmt.Errorf("get model stats with filters by source: %w", err)
	}
	return stats, nil
}

// GetGroupStatsWithFilters returns routed-group totals over a half-open range
// using the unified usage filter object. PostgreSQL's model text selector uses
// the request-model dimension regardless of ModelFilterSource.
func (s *UsageService) GetGroupStatsWithFilters(ctx context.Context, startTime, endTime time.Time, filters UsageLogFilters) ([]GroupStat, error) {
	stats, err := s.usageRepo.GetGroupStatsWithUsageFilters(ctx, startTime, endTime, filters)
	if err != nil {
		return nil, fmt.Errorf("get group stats with filters: %w", err)
	}
	return stats, nil
}

// GetAPIKeyModelStats returns request-model totals for an API key over a
// half-open range. Callers supply an authorized positive key ID, since zero
// leaves the key predicate unrestricted in the base repository query.
func (s *UsageService) GetAPIKeyModelStats(ctx context.Context, apiKeyID int64, startTime, endTime time.Time) ([]ModelStat, error) {
	stats, err := s.usageRepo.GetModelStatsWithFilters(ctx, startTime, endTime, 0, apiKeyID, 0, 0, nil, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("get api key model stats: %w", err)
	}
	return stats, nil
}

// GetAPIKeyDailyUsage returns daily points scoped to a user and API key.
// Callers authorize both identifiers and supply positive values; zero selectors
// leave those predicates unrestricted in the repository query.
func (s *UsageService) GetAPIKeyDailyUsage(ctx context.Context, userID, apiKeyID int64, startTime, endTime time.Time) ([]APIKeyDailyUsagePoint, error) {
	return s.getAPIKeyDailyUsage(ctx, userID, apiKeyID, startTime, endTime)
}

// GetAPIKeyDailyUsageByKey reads daily points using key scope alone for gateway
// introspection. Callers authenticate and pass a positive key ID before invoking
// it; the zero user selector leaves user filtering to that authenticated key.
func (s *UsageService) GetAPIKeyDailyUsageByKey(ctx context.Context, apiKeyID int64, startTime, endTime time.Time) ([]APIKeyDailyUsagePoint, error) {
	return s.getAPIKeyDailyUsage(ctx, 0, apiKeyID, startTime, endTime)
}

// getAPIKeyDailyUsage queries daily trend rows and converts them to key-report
// points. Callers supply a positive key ID; a zero user selector leaves scope
// with that key. The response's CacheWriteTokens receives the trend's cache
// creation total.
func (s *UsageService) getAPIKeyDailyUsage(ctx context.Context, userID, apiKeyID int64, startTime, endTime time.Time) ([]APIKeyDailyUsagePoint, error) {
	trend, err := s.usageRepo.GetUsageTrendWithFilters(ctx, startTime, endTime, "day", userID, apiKeyID, 0, 0, "", nil, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("get api key daily usage: %w", err)
	}

	// The key response names cache creation cache_write_tokens. Copy that total
	// alongside the trend's TotalTokens so both fields describe the same daily usage.
	points := make([]APIKeyDailyUsagePoint, 0, len(trend))
	for _, row := range trend {
		points = append(points, APIKeyDailyUsagePoint{
			Date:             row.Date,
			Requests:         row.Requests,
			InputTokens:      row.InputTokens,
			OutputTokens:     row.OutputTokens,
			CacheReadTokens:  row.CacheReadTokens,
			CacheWriteTokens: row.CacheCreationTokens,
			TotalTokens:      row.TotalTokens,
			Cost:             row.Cost,
			ActualCost:       row.ActualCost,
		})
	}
	return points, nil
}

// GetBatchAPIKeyUsageStats returns today's and range-total charges for positive
// IDs in the supplied key list. PostgreSQL supplies zero results for unused
// keys, defaults zero bounds to the preceding thirty days through now, and
// computes today from server midnight independently.
func (s *UsageService) GetBatchAPIKeyUsageStats(ctx context.Context, apiKeyIDs []int64, startTime, endTime time.Time) (map[int64]*BatchAPIKeyUsageStats, error) {
	stats, err := s.usageRepo.GetBatchAPIKeyUsageStats(ctx, apiKeyIDs, startTime, endTime)
	if err != nil {
		return nil, fmt.Errorf("get batch api key usage stats: %w", err)
	}
	return stats, nil
}

// ListWithFilters returns matching rows with repository pagination metadata.
// Set ExactTotal when an exact row count is needed; eligible broad PostgreSQL
// queries otherwise report a total sufficient to indicate a following page.
func (s *UsageService) ListWithFilters(ctx context.Context, params pagination.PaginationParams, filters UsageLogFilters) ([]UsageLog, *pagination.PaginationResult, error) {
	logs, result, err := s.usageRepo.ListWithFilters(ctx, params, filters)
	if err != nil {
		return nil, nil, fmt.Errorf("list usage logs with filters: %w", err)
	}
	return logs, result, nil
}

// GetGlobalStats returns recorded totals over the supplied global half-open
// range. PostgreSQL excludes missing durations from the average and returns
// zero-valued statistics when no record matches, while user charges remain
// separate from standard recorded costs.
func (s *UsageService) GetGlobalStats(ctx context.Context, startTime, endTime time.Time) (*UsageStats, error) {
	stats, err := s.usageRepo.GetGlobalStats(ctx, startTime, endTime)
	if err != nil {
		return nil, fmt.Errorf("get global usage stats: %w", err)
	}
	return stats, nil
}

// GetStatsWithFilters returns matching recorded totals and selected endpoint
// charts. PostgreSQL summary failures fail the request; individual endpoint
// failures can yield empty charts with successful totals, so chart absence does
// not establish zero traffic.
func (s *UsageService) GetStatsWithFilters(ctx context.Context, filters UsageLogFilters) (*UsageStats, error) {
	stats, err := s.usageRepo.GetStatsWithFilters(ctx, filters)
	if err != nil {
		return nil, fmt.Errorf("get usage stats with filters: %w", err)
	}
	return stats, nil
}

// GetUserStatsWithFilters returns the reduced user summary under the supplied
// unified scope. Its PostgreSQL implementation skips upstream endpoint and
// path-detail queries, and the user HTTP caller removes provider cost.
func (s *UsageService) GetUserStatsWithFilters(ctx context.Context, filters UsageLogFilters) (*UsageStats, error) {
	stats, err := s.usageRepo.GetUserStatsWithFilters(ctx, filters)
	if err != nil {
		return nil, fmt.Errorf("get user usage stats with filters: %w", err)
	}
	return stats, nil
}
