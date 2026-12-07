package httpapi

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/httpapi/dto"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// marketplace.go serves public and personal model listings, on-demand model
// runtime metrics, and homepage statistics. Public model browsing can omit
// current capacity aggregation while retaining model, price, and availability
// data returned by routing. Personal browsing and personal runtime metrics read
// current exclusive grants and public-group denials for the authenticated
// subject, and private responses instruct shared and browser HTTP caches not to
// store their contents.

const (
	// marketplaceMetricsMaxDays caps the query window for on-demand marketplace
	// runtime metric curves to protect database load.
	marketplaceMetricsMaxDays = 90
	// marketplaceMetricsMaxHourlyDays bounds hourly-granularity spans so charts
	// return at most 168 hourly buckets.
	marketplaceMetricsMaxHourlyDays = 7
	// marketplaceMetricsAutoHourlyCutoff chooses hourly buckets automatically
	// for windows spanning at most two elapsed days.
	marketplaceMetricsAutoHourlyCutoff = 48 * time.Hour
	// marketplaceMetricsMaxModelLength rejects oversized model query parameters
	// before consulting routing catalogs.
	marketplaceMetricsMaxModelLength = 200
)

// MarketplaceStatsReader supplies token and user totals for public homepage
// responses.
type MarketplaceStatsReader interface {
	// PublicStats returns the current public token and user counters for the
	// supplied request context. Reader failures become the endpoint's standard
	// error response, so callers return the error with the failed read.
	PublicStats(context.Context) (dto.ModelMarketplaceStats, error)
}

// MarketplaceGroupAccess reads current group visibility permissions for
// authenticated users.
type MarketplaceGroupAccess interface {
	// GroupAccess returns current exclusive grants and public-group denials for
	// the supplied account. A read failure must return an error rather than an
	// empty permission set; callers must authenticate userID before invoking this
	// method.
	GroupAccess(context.Context, int64) (routing.MarketplaceAccess, error)
}

// MarketplaceHandler serves public and personal browsing with aggregate homepage
// statistics.
type MarketplaceHandler struct {
	marketplace *routing.Marketplace   // authorized group model reader
	stats       MarketplaceStatsReader // public homepage totals reader
	access      MarketplaceGroupAccess // current account group permission reader
}

// NewMarketplaceHandler binds marketplace data, public statistics, and account
// group permissions. The access reader is required for personal queries; a nil
// reader leaves public queries usable and makes personal queries fail closed.
func NewMarketplaceHandler(marketplace *routing.Marketplace, stats MarketplaceStatsReader, access MarketplaceGroupAccess) *MarketplaceHandler {
	return &MarketplaceHandler{marketplace: marketplace, stats: stats, access: access}
}

// ListPublic returns publicly visible model groups and their display data.
// include_capacity defaults to true; false skips capacity aggregation, and an
// invalid boolean returns INVALID_INCLUDE_CAPACITY before reading marketplace
// groups.
func (h *MarketplaceHandler) ListPublic(c *gin.Context) {
	includeCapacity, err := strconv.ParseBool(c.DefaultQuery("include_capacity", "true"))
	if err != nil {
		httpx.ErrorFrom(c, apperror.BadRequest("INVALID_INCLUDE_CAPACITY", "include_capacity must be a boolean"))
		return
	}
	groups, err := h.marketplace.ListPublic(c.Request.Context(), routing.MarketplaceListOptions{IncludeCapacity: includeCapacity})
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	httpx.Success(c, dto.ModelMarketplaceGroupsFromRouting(groups))
}

// ListAvailable returns eligible public groups and authorized exclusive groups
// for the authenticated user. User identity comes only from JWT middleware, so
// query parameters cannot select another account or override server-stored
// grants and public-group denials. Permission failures stop catalog assembly,
// and include_capacity has the same default and validation as public browsing.
func (h *MarketplaceHandler) ListAvailable(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	subject, ok := authctx.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		httpx.Unauthorized(c, "User not authenticated")
		return
	}
	includeCapacity, err := strconv.ParseBool(c.DefaultQuery("include_capacity", "true"))
	if err != nil {
		httpx.ErrorFrom(c, apperror.BadRequest("INVALID_INCLUDE_CAPACITY", "include_capacity must be a boolean"))
		return
	}
	if h.access == nil {
		httpx.ErrorFrom(c, apperror.InternalServer("MARKETPLACE_ACCESS_UNAVAILABLE", "Marketplace permissions are unavailable"))
		return
	}
	access, err := h.access.GroupAccess(c.Request.Context(), subject.UserID)
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	groups, err := h.marketplace.ListVisible(
		c.Request.Context(),
		access,
		routing.MarketplaceListOptions{IncludeCapacity: includeCapacity},
	)
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	httpx.Success(c, dto.ModelMarketplaceGroupsFromRouting(groups))
}

// StatsPublic returns homepage token and user counts through the configured
// reader. It passes the HTTP request context to that reader and exposes read
// failures through the standard error response.
func (h *MarketplaceHandler) StatsPublic(c *gin.Context) {
	stats, err := h.stats.PublicStats(c.Request.Context())
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	httpx.Success(c, stats)
}

// MetricsPublic serves on-demand runtime metric curves for one publicly visible
// non-exclusive group and model. Query bounds and timezone are validated before
// delegating group visibility and model membership checks to routing.
func (h *MarketplaceHandler) MetricsPublic(c *gin.Context) {
	req, err := parseMarketplaceMetricsRequest(c)
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	result, err := h.marketplace.GetPublicModelRuntimeMetrics(c.Request.Context(), req)
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	httpx.Success(c, dto.ModelMarketplaceRuntimeMetricsFromRouting(result))
}

// MetricsAvailable serves on-demand runtime metric curves for public or
// authorized exclusive groups visible to the authenticated account. Responses
// disable browser and shared caching and fail closed when access storage is
// unavailable.
func (h *MarketplaceHandler) MetricsAvailable(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	subject, ok := authctx.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		httpx.Unauthorized(c, "User not authenticated")
		return
	}
	req, err := parseMarketplaceMetricsRequest(c)
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	if h.access == nil {
		httpx.ErrorFrom(c, apperror.InternalServer("MARKETPLACE_ACCESS_UNAVAILABLE", "Marketplace permissions are unavailable"))
		return
	}
	access, err := h.access.GroupAccess(c.Request.Context(), subject.UserID)
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	result, err := h.marketplace.GetVisibleModelRuntimeMetrics(c.Request.Context(), access, req)
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	httpx.Success(c, dto.ModelMarketplaceRuntimeMetricsFromRouting(result))
}

// RegisterPublicMarketplaceRoutes binds public model browsing, homepage totals,
// and optional rate-limited runtime metrics under /marketplace. Optional
// metricsMiddleware wraps only the on-demand metrics route so listing and stats
// keep their existing middleware stack.
func RegisterPublicMarketplaceRoutes(v1 *gin.RouterGroup, endpoint *MarketplaceHandler, metricsMiddleware ...gin.HandlerFunc) {
	marketplace := v1.Group("/marketplace")
	marketplace.GET("/models", endpoint.ListPublic)
	marketplace.GET("/stats", endpoint.StatsPublic)
	handlers := make([]gin.HandlerFunc, 0, len(metricsMiddleware)+1)
	handlers = append(handlers, metricsMiddleware...)
	handlers = append(handlers, endpoint.MetricsPublic)
	marketplace.GET("/groups/:group_id/models/metrics", handlers...)
}

// RegisterUserMarketplaceRoutes binds personal browsing and personal runtime
// metrics below authenticated routes. The caller installs JWT, panel limits,
// and audit middleware before registration; public marketplace registration
// remains separate and never consults user group permissions.
func RegisterUserMarketplaceRoutes(authenticated *gin.RouterGroup, endpoint *MarketplaceHandler) {
	authenticated.GET("/marketplace/models/available", endpoint.ListAvailable)
	authenticated.GET("/marketplace/available/groups/:group_id/models/metrics", endpoint.MetricsAvailable)
}

// parseMarketplaceMetricsRequest validates route and query parameters for
// on-demand marketplace model runtime metrics. Missing bounds default to the
// last twenty-four hours ending at the next UTC hour boundary, while date-only
// end bounds advance one calendar day in the selected timezone to form an
// exclusive upper bound.
func parseMarketplaceMetricsRequest(c *gin.Context) (routing.MarketplaceRuntimeMetricsRequest, error) {
	groupID, err := strconv.ParseInt(strings.TrimSpace(c.Param("group_id")), 10, 64)
	if err != nil || groupID <= 0 {
		return routing.MarketplaceRuntimeMetricsRequest{}, apperror.BadRequest("INVALID_GROUP_ID", "group_id must be a positive integer")
	}
	model := strings.TrimSpace(c.Query("model"))
	if model == "" || len(model) > marketplaceMetricsMaxModelLength {
		return routing.MarketplaceRuntimeMetricsRequest{}, apperror.BadRequest("INVALID_MODEL", "model is required")
	}

	tzName := strings.TrimSpace(c.Query("timezone"))
	loc := time.UTC
	if tzName != "" {
		loaded, loadErr := time.LoadLocation(tzName)
		if loadErr != nil {
			return routing.MarketplaceRuntimeMetricsRequest{}, apperror.BadRequest("INVALID_TIMEZONE", "timezone must be a valid IANA timezone")
		}
		loc = loaded
	} else {
		tzName = "UTC"
	}
	cal := timezone.NewCalendar(loc)

	now := time.Now().In(loc)
	defaultEnd := time.Date(now.Year(), now.Month(), now.Day(), now.Hour()+1, 0, 0, 0, loc)
	startTime := defaultEnd.Add(-24 * time.Hour)
	endTime := defaultEnd

	rawStart := strings.TrimSpace(c.Query("start_time"))
	rawEnd := strings.TrimSpace(c.Query("end_time"))
	if rawStart != "" {
		parsed, _, parseErr := cal.ParseDateTimeInUserLocation(rawStart, tzName)
		if parseErr != nil {
			return routing.MarketplaceRuntimeMetricsRequest{}, apperror.BadRequest("INVALID_TIME_RANGE", "start_time has an invalid format")
		}
		startTime = parsed
	}
	if rawEnd != "" {
		parsed, dateOnly, parseErr := cal.ParseDateTimeInUserLocation(rawEnd, tzName)
		if parseErr != nil {
			return routing.MarketplaceRuntimeMetricsRequest{}, apperror.BadRequest("INVALID_TIME_RANGE", "end_time has an invalid format")
		}
		if dateOnly {
			// Advance date-only end inputs by one calendar day in the requested
			// timezone so the exclusive upper bound includes the entire end date.
			parsed = parsed.AddDate(0, 0, 1)
		}
		endTime = parsed
	}

	span := endTime.Sub(startTime)
	if span <= 0 || span > time.Duration(marketplaceMetricsMaxDays)*24*time.Hour {
		return routing.MarketplaceRuntimeMetricsRequest{}, apperror.BadRequest("INVALID_TIME_RANGE", "time range must be positive and at most 90 days")
	}

	granularity := strings.TrimSpace(strings.ToLower(c.Query("granularity")))
	switch granularity {
	case "":
		if span <= marketplaceMetricsAutoHourlyCutoff {
			granularity = "hour"
		} else {
			granularity = "day"
		}
	case "hour":
		if span > time.Duration(marketplaceMetricsMaxHourlyDays)*24*time.Hour {
			return routing.MarketplaceRuntimeMetricsRequest{}, apperror.BadRequest("INVALID_GRANULARITY", "hour granularity supports at most 7 days")
		}
	case "day":
	default:
		return routing.MarketplaceRuntimeMetricsRequest{}, apperror.BadRequest("INVALID_GRANULARITY", "granularity must be hour or day")
	}

	return routing.MarketplaceRuntimeMetricsRequest{
		GroupID:     groupID,
		Model:       model,
		StartTime:   startTime.UTC(),
		EndTime:     endTime.UTC(),
		Granularity: granularity,
		Timezone:    tzName,
	}, nil
}
