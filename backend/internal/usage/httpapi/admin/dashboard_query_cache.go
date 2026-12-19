package admin

import (
	"context"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// dashboard_query_cache.go adapts dashboard query caches for administrator
// handlers.

// getUsageTrendCached returns dashboard trend data and cache-hit status from
// the service cache. Callers supply a nonnil context and immutable optional
// selector pointers while shared loading may continue after a waiter cancels.
func (h *DashboardHandler) getUsageTrendCached(
	ctx context.Context,
	startTime, endTime time.Time,
	granularity string,
	userID, apiKeyID, providerID, groupID, teamID int64,
	model string,
	requestType *int16,
	stream *bool,
	billingType *int8,
	nativeCompactionV2 *bool,
	requestSources ...string,
) ([]usage.TrendDataPoint, bool, error) {
	return h.dashboardService.GetUsageTrendCached(ctx, startTime, endTime, granularity, userID, apiKeyID, providerID, groupID, teamID, model, requestType, stream, billingType, nativeCompactionV2, requestSources...)
}

// getModelStatsCached returns model-grouped data and cache-hit status from
// the service cache. Callers supply a nonnil context and immutable optional
// selector pointers while shared loading may continue after a waiter cancels.
func (h *DashboardHandler) getModelStatsCached(
	ctx context.Context,
	startTime, endTime time.Time,
	userID, apiKeyID, providerID, groupID, teamID int64,
	modelSource string,
	requestType *int16,
	stream *bool,
	billingType *int8,
	nativeCompactionV2 *bool,
	requestSources ...string,
) ([]usage.ModelStat, bool, error) {
	return h.dashboardService.GetModelStatsCached(ctx, startTime, endTime, userID, apiKeyID, providerID, groupID, teamID, modelSource, requestType, stream, billingType, nativeCompactionV2, requestSources...)
}

// getGroupStatsCached returns group data and cache-hit status from the
// service cache. Callers supply a nonnil context and immutable optional
// selector pointers while shared loading may continue after a waiter cancels.
func (h *DashboardHandler) getGroupStatsCached(
	ctx context.Context,
	startTime, endTime time.Time,
	userID, apiKeyID, providerID, groupID, teamID int64,
	requestType *int16,
	stream *bool,
	billingType *int8,
	nativeCompactionV2 *bool,
	requestSources ...string,
) ([]usage.GroupStat, bool, error) {
	return h.dashboardService.GetGroupStatsCached(ctx, startTime, endTime, userID, apiKeyID, providerID, groupID, teamID, requestType, stream, billingType, nativeCompactionV2, requestSources...)
}

// getAPIKeyUsageTrendCached returns a key trend and cache-hit status through
// the dashboard service. Callers supply a nonnil context; the service cache
// independently observes that waiter's cancellation while matching loaders
// share work.
func (h *DashboardHandler) getAPIKeyUsageTrendCached(ctx context.Context, startTime, endTime time.Time, granularity string, limit int) ([]usage.APIKeyUsageTrendPoint, bool, error) {
	return h.dashboardService.GetAPIKeyUsageTrendCached(ctx, startTime, endTime, granularity, limit)
}

// getUserUsageTrendCached returns a payer trend and cache-hit status through
// the dashboard service. Callers supply a nonnil context; the service cache
// independently observes that waiter's cancellation while matching loaders
// share work.
func (h *DashboardHandler) getUserUsageTrendCached(ctx context.Context, startTime, endTime time.Time, granularity string, limit int) ([]usage.UserUsageTrendPoint, bool, error) {
	return h.dashboardService.GetUserUsageTrendCached(ctx, startTime, endTime, granularity, limit)
}

// cacheStatusValue returns the hit or miss value used by snapshot response
// headers.
func cacheStatusValue(hit bool) string {
	if hit {
		return "hit"
	}
	return "miss"
}
