package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/ops"
	response "github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// ops_realtime_handler.go serves live concurrency, provider availability, and
// short-window traffic summaries.
// Realtime endpoints expose optional sampling while overall monitoring remains
// enabled. Concurrency and availability return successful empty maps before
// validating filters when realtime is disabled; traffic summary first validates
// its window and filters so the disabled result still carries the requested
// range. Recognized cancellation failures return without writing an error
// response.

// GetConcurrencyStats returns sampled platform, group, and provider concurrency
// after the overall monitoring check. Disabled realtime returns empty maps
// before filter parsing; enabled requests trim platform, require positive group
// IDs, and include a collected timestamp when available.
// GET /api/v1/admin/ops/concurrency
func (h *OpsHandler) GetConcurrencyStats(c *gin.Context) {
	if h.opsService == nil {
		response.Error(c, http.StatusServiceUnavailable, "Ops service not available")
		return
	}
	if err := h.opsService.RequireMonitoringEnabled(c.Request.Context()); err != nil {
		response.ErrorFrom(c, err)
		return
	}

	// Disabled realtime returns empty platform, group, and provider maps with
	// current UTC time, leaving the supplied group filter unparsed.
	if !h.opsService.IsRealtimeMonitoringEnabled(c.Request.Context()) {
		response.Success(c, gin.H{
			"enabled":   false,
			"platform":  map[string]*ops.PlatformConcurrencyInfo{},
			"group":     map[int64]*ops.GroupConcurrencyInfo{},
			"provider":  map[int64]*ops.ProviderConcurrencyInfo{},
			"timestamp": time.Now().UTC(),
		})
		return
	}

	platformFilter := strings.TrimSpace(c.Query("platform"))
	var groupID *int64
	if v := strings.TrimSpace(c.Query("group_id")); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			response.BadRequest(c, "Invalid group_id")
			return
		}
		groupID = &id
	}

	platform, group, provider, collectedAt, err := h.opsService.GetConcurrencyStats(c.Request.Context(), platformFilter, groupID)
	if err != nil {
		// Omit an error response for recognized cancellation failures; the helper
		// accepts driver text or request cancellation even without a wrapped
		// cancellation error.
		if isOpsRealtimeRequestCanceled(c, err) {
			return
		}
		response.ErrorFrom(c, err)
		return
	}

	payload := gin.H{
		"enabled":  true,
		"platform": platform,
		"group":    group,
		"provider": provider,
	}
	if collectedAt != nil {
		payload["timestamp"] = collectedAt.UTC()
	}
	response.Success(c, payload)
}

// GetUserConcurrencyStats returns sampled users with running or waiting
// requests after the monitoring check. Disabled realtime reports an empty map
// and current timestamp; enabled results include the service's collected
// timestamp when available.
// GET /api/v1/admin/ops/user-concurrency
func (h *OpsHandler) GetUserConcurrencyStats(c *gin.Context) {
	if h.opsService == nil {
		response.Error(c, http.StatusServiceUnavailable, "Ops service not available")
		return
	}
	if err := h.opsService.RequireMonitoringEnabled(c.Request.Context()); err != nil {
		response.ErrorFrom(c, err)
		return
	}

	// Return an empty user map and current timestamp when sampling is disabled;
	// the active-user query is skipped for this response.
	if !h.opsService.IsRealtimeMonitoringEnabled(c.Request.Context()) {
		response.Success(c, gin.H{
			"enabled":   false,
			"user":      map[int64]*ops.UserConcurrencyInfo{},
			"timestamp": time.Now().UTC(),
		})
		return
	}

	users, collectedAt, err := h.opsService.GetUserConcurrencyStats(c.Request.Context())
	if err != nil {
		// Omit an error response for recognized cancellation failures; the helper
		// accepts driver text or request cancellation even without a wrapped
		// cancellation error.
		if isOpsRealtimeRequestCanceled(c, err) {
			return
		}
		response.ErrorFrom(c, err)
		return
	}

	payload := gin.H{
		"enabled": true,
		"user":    users,
	}
	if collectedAt != nil {
		payload["timestamp"] = collectedAt.UTC()
	}
	response.Success(c, payload)
}

// GetProviderAvailability returns sampled availability grouped by platform,
// group, and provider. Disabled realtime succeeds with empty maps before filter
// validation, while enabled requests pass trimmed platform and positive
// optional group IDs to the service.
// GET /api/v1/admin/ops/provider-availability
func (h *OpsHandler) GetProviderAvailability(c *gin.Context) {
	if h.opsService == nil {
		response.Error(c, http.StatusServiceUnavailable, "Ops service not available")
		return
	}
	if err := h.opsService.RequireMonitoringEnabled(c.Request.Context()); err != nil {
		response.ErrorFrom(c, err)
		return
	}

	// The disabled availability response leaves group_id unparsed and uses current
	// UTC time instead of a timestamp returned by provider sampling.
	if !h.opsService.IsRealtimeMonitoringEnabled(c.Request.Context()) {
		response.Success(c, gin.H{
			"enabled":   false,
			"platform":  map[string]*ops.PlatformAvailability{},
			"group":     map[int64]*ops.GroupAvailability{},
			"provider":  map[int64]*ops.ProviderAvailability{},
			"timestamp": time.Now().UTC(),
		})
		return
	}

	platform := strings.TrimSpace(c.Query("platform"))
	var groupID *int64
	if v := strings.TrimSpace(c.Query("group_id")); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			response.BadRequest(c, "Invalid group_id")
			return
		}
		groupID = &id
	}

	platformStats, groupStats, providerStats, collectedAt, err := h.opsService.GetProviderAvailabilityStats(c.Request.Context(), platform, groupID)
	if err != nil {
		// Omit an error response for recognized cancellation failures; the helper
		// accepts driver text or request cancellation even without a wrapped
		// cancellation error.
		if isOpsRealtimeRequestCanceled(c, err) {
			return
		}
		response.ErrorFrom(c, err)
		return
	}

	payload := gin.H{
		"enabled":  true,
		"platform": platformStats,
		"group":    groupStats,
		"provider": providerStats,
	}
	if collectedAt != nil {
		payload["timestamp"] = collectedAt.UTC()
	}
	response.Success(c, payload)
}

// isOpsRealtimeRequestCanceled recognizes nonnil failures matching
// context.Canceled, a canceled request context, or the SQL cancellation-message
// substring. It returns false for nil errors, and a deadline error alone is not
// recognized; this heuristic does not establish the failure's cause.
func isOpsRealtimeRequestCanceled(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	if c != nil && c.Request != nil && errors.Is(c.Request.Context().Err(), context.Canceled) {
		return true
	}
	// Recognize this database-driver diagnostic even when cancellation wrapping is
	// lost; text matching can classify an error from an uncanceled request.
	return strings.Contains(err.Error(), "canceling statement due to user request")
}

// parseOpsRealtimeWindow recognizes trimmed, case-folded minute and hour
// aliases and returns a duration with its canonical display label. Blank input
// selects one minute; unknown values return zero, an empty label, and false.
func parseOpsRealtimeWindow(v string) (time.Duration, string, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "1min", "1m":
		return 1 * time.Minute, "1min", true
	case "5min", "5m":
		return 5 * time.Minute, "5min", true
	case "30min", "30m":
		return 30 * time.Minute, "30min", true
	case "1h", "60m", "60min":
		return 1 * time.Hour, "1h", true
	default:
		return 0, "", false
	}
}

// GetRealtimeTrafficSummary returns current, peak, and average QPS/TPS for a
// preset window ending at one sampled UTC time. It validates the window and
// positive optional group before checking realtime; disabled results retain
// that range with zero rates, while enabled queries force raw mode.
// GET /api/v1/admin/ops/realtime-traffic
func (h *OpsHandler) GetRealtimeTrafficSummary(c *gin.Context) {
	if h.opsService == nil {
		response.Error(c, http.StatusServiceUnavailable, "Ops service not available")
		return
	}
	if err := h.opsService.RequireMonitoringEnabled(c.Request.Context()); err != nil {
		response.ErrorFrom(c, err)
		return
	}

	windowDur, windowLabel, ok := parseOpsRealtimeWindow(c.Query("window"))
	if !ok {
		response.BadRequest(c, "Invalid window")
		return
	}

	platform := strings.TrimSpace(c.Query("platform"))
	var groupID *int64
	if v := strings.TrimSpace(c.Query("group_id")); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			response.BadRequest(c, "Invalid group_id")
			return
		}
		groupID = &id
	}

	// Use one UTC sample for both range endpoints so the requested elapsed window
	// also matches the disabled response's timestamp.
	endTime := time.Now().UTC()
	startTime := endTime.Add(-windowDur)

	// Keep the already validated window and filters in the disabled summary,
	// letting clients display the selected range with zero rates.
	if !h.opsService.IsRealtimeMonitoringEnabled(c.Request.Context()) {
		disabledSummary := &ops.OpsRealtimeTrafficSummary{
			Window:    windowLabel,
			StartTime: startTime,
			EndTime:   endTime,
			Platform:  platform,
			GroupID:   groupID,
			QPS:       ops.OpsRateSummary{Peak: new(float64)},
			TPS:       ops.OpsRateSummary{Peak: new(float64)},
		}
		response.Success(c, gin.H{
			"enabled":   false,
			"summary":   disabledSummary,
			"timestamp": endTime,
		})
		return
	}

	filter := &ops.OpsDashboardFilter{
		StartTime: startTime,
		EndTime:   endTime,
		Platform:  platform,
		GroupID:   groupID,
		QueryMode: ops.OpsQueryModeRaw,
	}

	summary, err := h.opsService.GetRealtimeTrafficSummary(c.Request.Context(), filter)
	if err != nil {
		// Skip error response writing for the cancellation heuristic, matching the
		// other realtime endpoints when clients abandon a query.
		if isOpsRealtimeRequestCanceled(c, err) {
			return
		}
		response.ErrorFrom(c, err)
		return
	}
	if summary != nil {
		summary.Window = windowLabel
	}
	response.Success(c, gin.H{
		"enabled":   true,
		"summary":   summary,
		"timestamp": endTime,
	})
}
