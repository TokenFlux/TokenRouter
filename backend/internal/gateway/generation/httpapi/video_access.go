package httpapi

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	"github.com/TokenFlux/TokenRouter/internal/gateway/video"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
)

// video_access.go executes a single authorized resource lookup. The original
// provider owns both the status exchange and any subsequent content stream.
// Completion is attached to status and survives a failed or cancelled download.

// AccessVideo receives the authenticated task owner after composite restoration.
// No candidate selection or session binding is allowed on a resource read.
func (h *Handler) AccessVideo(c *gin.Context, endpoint grok.GrokMediaEndpoint, id string, owner int64, log *zap.Logger, started *bool) {
	ctx := c.Request.Context()
	key, _ := keyhttp.GetAPIKeyFromContext(c)
	subject, authenticated := authctx.GetAuthSubjectFromContext(c)
	lookup := h.Common.Selection.BoundVideo
	if !authenticated || subject.UserID <= 0 || key == nil || key.ID <= 0 || owner <= 0 || id == "" || !endpoint.IsVideoLookupRequest() || lookup == nil {
		attemptsupport.WriteError(c, 404, "not_found_error", "Video request not found")
		return
	}
	selected, err := lookup(ctx, key.GroupID, owner)
	if err != nil || selected == nil || selected.Provider == nil || selected.Provider.Record.ID != owner {
		log.Warn("grok_media.video_lookup_bound_provider_unavailable", zap.Int64("bound_provider_id", owner), zap.Error(err))
		attemptsupport.WriteError(c, 404, "not_found_error", "Video request not found")
		return
	}
	target := selected.Provider
	gatewayhttp.SetOpsSelectedProvider(c, target.Record.RoutingSnapshot())
	release, ok := h.Common.Support.AcquireResponsesProviderSlot(c, key.GroupID, "", selected, false, started, log)
	if !ok {
		return
	}
	if release != nil {
		defer release()
	}
	ctx = c.Request.Context()
	subscription, _ := gatewayhttp.SubscriptionFromContext(c)
	task := video.TaskKey{ID: id, UserID: subject.UserID, KeyID: key.ID}
	observe := func(status *execution.Observation) {
		if status == nil {
			return
		}
		// A confirmed receipt belongs to this job even if the HTTP client has gone.
		receiptCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		task.RecordState(receiptCtx, status.VideoState)
		tasks := h.VideoTasks
		if billable := tasks.ClaimObservation(receiptCtx, task, status, grokVideoObserver{log: log}); billable != nil {
			if strings.TrimSpace(billable.Model) == "" {
				billable.Model = grok.DefaultImagineVideoModel
			}
			if strings.TrimSpace(billable.BillingModel) == "" {
				billable.BillingModel = billable.Model
			}
			recordGrokMediaUsage(c, h, log, key, subject, subscription, target, billable, billable.Model, routing.GroupMappingResult{}, nil, id)
		}
	}
	before := gatewayhttp.HeartbeatAdjustedWrittenSize(c)
	var result *execution.Observation
	switch endpoint {
	case grok.GrokMediaEndpointVideoStatus:
		result, err = h.ForwardGrokMedia(ctx, c, target, endpoint, id, nil, nil, "")
		observe(result)
	case grok.GrokMediaEndpointVideoContent:
		result, err = h.VideoContent(ctx, c, target, id, observe)
	}
	selectionPorts := h.Common.Selection
	if err == nil {
		attemptsupport.ReportScheduleResult(ctx, selectionPorts, nil, target, grokMediaScheduleModel(target, "", result), true, nil)
		return
	}
	if gatewayhttp.FailoverClientGone(c) {
		return
	}
	if failure, ok := errors.AsType[*failover.UpstreamFailoverError](err); ok {
		if failover.IsProviderFault(failure, failure.StatusCode) {
			attemptsupport.ReportScheduleResult(ctx, selectionPorts, nil, target, "", false, nil, failure)
		}
		h.Common.Support.HandleFailoverExhausted(c, failure, gatewayhttp.HeartbeatAdjustedWrittenSize(c) != before)
		return
	}
	attemptsupport.ReportScheduleResult(ctx, selectionPorts, nil, target, "", false, nil, err)
	if !gatewayhttp.IsResponseCommitted(c) && gatewayhttp.HeartbeatAdjustedWrittenSize(c) == before {
		attemptsupport.WriteError(c, 502, "upstream_error", "Upstream request failed")
	}
	log.Warn("grok_media.forward_failed", zap.Int64("provider_id", owner), zap.Error(err))
}
