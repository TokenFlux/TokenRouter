package httpapi

import (
	"errors"
	"net/http"

	"go.uber.org/zap"

	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/catalogue"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// errors.go renders one terminal response in the client protocol.

func (b *textSession) writeError(status int, kind, code, message string) {
	started := b.streamStarted != nil && *b.streamStarted
	switch b.source {
	case protocol.ProtocolGeminiGenerateContent:
		gatewayhttp.WriteGoogleError(b.c, status, message)
	case protocol.ProtocolAnthropicMessages:
		gatewayhttp.DefaultOpenAIErrorOutput().WriteAnthropicStreamingError(b.c, status, kind, message, started)
	default:
		gatewayhttp.DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(b.c, status, kind, code, message, started, false)
	}
}

func (b *textSession) SelectionFailure(err error, excluded int, last *failover.AttemptFailure) {
	if gatewayhttp.IsResponseCommitted(b.c) || gatewayhttp.TerminalSSEDelivered(b.c) || gatewayhttp.FailoverClientGone(b.c) {
		return
	}
	b.reqLog.Warn("gateway.provider_select_failed", zap.Int("excluded_provider_count", excluded), zap.Error(gatewayhttp.OpenAICompatibleSelectionErrorForLog(err, b.requestPlatform)))
	if last != nil {
		b.Exhausted(last)
		return
	}
	if b.localFailure(err) {
		return
	}
	if gatewayhttp.WriteGroupSelectionBusinessError(b.c, err, b.streamStarted != nil && *b.streamStarted, keyhttp.GetAPIKeyFromContext, catalogue.ModelDisplayCatalogue{}, func(status int, kind, msg string, _ bool) { b.writeError(status, kind, "", msg) }) {
		return
	}
	if b.requireCompact && errors.Is(err, scheduler.ErrNoAvailableCompactProviders) {
		gatewayhttp.MarkOpsRoutingCapacityLimited(b.c)
		b.writeError(http.StatusServiceUnavailable, "compact_not_supported", "", "No available providers support /responses/compact")
		return
	}
	diag, model := b.bindings.Diagnoser, b.reqModel
	if b.forwardModel != "" && b.bindings.ResolvedDiagnoser != nil {
		diag, model = b.bindings.ResolvedDiagnoser, b.forwardModel
	}
	cls := attemptsupport.ClassifyNoProviderErrorFromGin(b.c, diag, b.apiKey, model, b.reqModel, b.requestPlatform)
	cls = gatewayhttp.RefineSelectionError(err, cls)
	if !cls.ModelNotFound {
		gatewayhttp.MarkOpsRoutingCapacityLimitedIfNoAvailable(b.c, err)
	}
	b.writeError(cls.Status, cls.ErrType, "", cls.Message)
}

func (b *textSession) Exhausted(failure *failover.AttemptFailure) {
	if gatewayhttp.IsResponseCommitted(b.c) || gatewayhttp.TerminalSSEDelivered(b.c) || gatewayhttp.FailoverClientGone(b.c) {
		return
	}
	var original *failover.UpstreamFailoverError
	if failure != nil {
		errors.As(failure.Cause, &original)
	}
	gatewayhttp.WriteTextFailure(b.c, b.source, b.support().Rules, original, b.streamStarted != nil && *b.streamStarted)
}

func (b *textSession) OtherFailure(err error) {
	if gatewayhttp.MarkClientDisconnect(b.c, b.result != nil && b.result.ClientDisconnect || b.nativeClientDisconnect) {
		return
	}
	if msg, ok := gatewayhttp.AnthropicBetaBlockedMessage(err); ok {
		gatewayhttp.MarkOpsClientBusinessLimited(b.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		if !gatewayhttp.IsResponseCommitted(b.c) && !gatewayhttp.TerminalSSEDelivered(b.c) {
			b.writeError(http.StatusBadRequest, "invalid_request_error", "", msg)
		}
		return
	}
	if b.localFailure(err) {
		return
	}
	if event, ok := errors.AsType[*upstream.InBandError](err); ok && !gatewayhttp.IsResponseCommitted(b.c) && !gatewayhttp.TerminalSSEDelivered(b.c) {
		fallback := errorpolicy.Rejection(event.Status)
		gatewayhttp.AppendOpsUpstreamError(b.c, ops.OpsUpstreamErrorEvent{Platform: b.provider.Record.Platform, ProviderID: b.provider.Record.ID, ProviderName: b.provider.Record.Name, Kind: "protocol_error", UpstreamStatusCode: event.Status, EventStatus: protocol.ExplicitFailureStatus(event.Body), RuleBody: event.Body, Message: fallback.Message})
		gatewayhttp.SetOpsUpstreamError(b.c, event.Status, fallback.Message, "")
		status, kind, message, _ := gatewayhttp.ApplyErrorPassthroughRule(b.c, b.provider.Record.Platform, event.Status, event.Body, fallback.Status, fallback.Type, fallback.Message)
		gatewayhttp.MarkResponseCommitted(b.c)
		b.writeError(status, kind, "", message)
	}
	statusCode := 0
	if v, ok := attemptsupport.GetContextInt64(b.c, gatewayhttp.OpsUpstreamStatusCodeKey); ok {
		statusCode = int(v)
	} else if b.c != nil && b.c.Writer != nil && b.c.Writer.Written() {
		statusCode = b.c.Writer.Status()
	}
	recordedWarning := b.support().RecordOpenAIForwardErrorCyberWarning(b.c, b.reqLog, b.apiKey, b.provider, b.reqModel, statusCode, err)
	if !recordedWarning {
		b.support().RecordOpenAICyberWarning(b.c, b.reqLog, b.apiKey, b.provider, b.reqModel, statusCode, nil, err.Error())
	}
	b.reportAttemptScheduleResult(attemptsupport.OpenAIProviderScheduleModel(b.c, b.provider, b.forwardModel, b.requireCompact, b.result), false, nil, statusCode, err)
	upstreamErrorAlreadyCommunicated := gatewayhttp.OpenAIForwardErrorAlreadyCommunicated(b.c, b.writerSizeBeforeForward, err)

	if upstreamErrorAlreadyCommunicated || gatewayhttp.TerminalSSEDelivered(b.c) || recordedWarning && gatewayhttp.HeartbeatAdjustedWrittenSize(b.c) != b.writerSizeBeforeForward {
		return
	}
	switch b.source {
	case protocol.ProtocolAnthropicMessages:
		gatewayhttp.EnsureAnthropicErrorResponse(b.c, b.streamStarted != nil && *b.streamStarted)
	case protocol.ProtocolGeminiGenerateContent:
		if !gatewayhttp.IsResponseCommitted(b.c) && (!b.c.Writer.Written() || gatewayhttp.CommittedSSE(b.c)) {
			gatewayhttp.WriteGoogleError(b.c, http.StatusBadGateway, "Upstream request failed")
		}
	default:
		if !b.support().EnsureOpenAIStreamReadErrorResponse(b.c, err, b.streamStarted != nil && *b.streamStarted) {
			gatewayhttp.DefaultOpenAIErrorOutput().EnsureResponse(b.c, b.streamStarted != nil && *b.streamStarted, err)
		}
	}
	b.reqLog.Warn("gateway.forward_failed", zap.Int64("provider_id", b.provider.Record.ID), zap.Error(err))
}

// localFailure handles typed admission errors whether discovered while
// inspecting the candidate pool or revalidating the selected target.
func (b *textSession) localFailure(err error) bool {
	reason := apperror.Reason(err)
	switch reason {
	case "IMAGE_GIF_UNSUPPORTED", "IMAGE_GIF_PARAMS_INVALID", "CONTINUATION_UNSUPPORTED", modelinput.NativeChatFunctionToolsUnsupported:
	default:
		if !routing.IsModelAttributeError(err) {
			return false
		}
	}
	if !gatewayhttp.IsResponseCommitted(b.c) && !gatewayhttp.TerminalSSEDelivered(b.c) {
		failure := apperror.FromError(err)
		gatewayhttp.MarkOpsClientBusinessLimited(b.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalFeatureGate)
		b.writeError(int(failure.Code), "invalid_request_error", reason, failure.Message)
	}
	return true
}
