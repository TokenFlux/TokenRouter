package textattempt

import (
	"errors"
	"net/http"

	"go.uber.org/zap"

	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	textflow "github.com/TokenFlux/TokenRouter/internal/gateway/text"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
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

func (b *textSession) SelectionFailure(err error, excluded int, last *textflow.AttemptFailure) {
	if gatewayhttp.IsResponseCommitted(b.c) || gatewayhttp.TerminalSSEDelivered(b.c) || gatewayhttp.FailoverClientGone(b.c) {
		return
	}
	b.reqLog.Warn("gateway.provider_select_failed", zap.Int("excluded_provider_count", excluded), zap.Error(gatewayhttp.OpenAICompatibleSelectionErrorForLog(err, b.requestPlatform)))
	if last != nil {
		b.Exhausted(last)
		return
	}
	if b.source == protocol.ProtocolGeminiGenerateContent {
		if routing.IsModelAttributeError(err) {
			failure := apperror.FromError(err)
			gatewayhttp.MarkOpsClientBusinessLimited(b.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalFeatureGate)
			gatewayhttp.WriteGoogleError(b.c, int(failure.Code), failure.Message)
			return
		}
		if handleGeminiGroupModelUnsupportedError(b.c, err) {
			return
		}
	} else if b.source == protocol.ProtocolAnthropicMessages {
		if gatewayhttp.WriteGroupSelectionBusinessError(b.c, err, *b.streamStarted, keyhttp.GetAPIKeyFromContext, gatewaycapture.ModelDisplayCatalogue{}, func(status int, kind, msg string, _ bool) { b.writeError(status, kind, "", msg) }) {
			return
		}
	} else if gatewayhttp.WriteOpenAIModelAttributeError(b.c, err, *b.streamStarted) || b.support().HandleOpenAISelectionBusinessError(b.c, err, *b.streamStarted) {
		return
	}
	if b.legacyCompact && errors.Is(err, scheduler.ErrNoAvailableCompactProviders) {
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
		if b.source == protocol.ProtocolGeminiGenerateContent {
			cls.Message = "No available Gemini providers: " + err.Error()
		}
	}
	b.writeError(cls.Status, cls.ErrType, "", cls.Message)
}

func (b *textSession) Exhausted(failure *textflow.AttemptFailure) {
	if gatewayhttp.IsResponseCommitted(b.c) || gatewayhttp.TerminalSSEDelivered(b.c) || gatewayhttp.FailoverClientGone(b.c) {
		return
	}
	var original *forwardcore.UpstreamFailoverError
	if failure != nil {
		errors.As(failure.Cause, &original)
	}
	if b.source == protocol.ProtocolGeminiGenerateContent {
		gatewayhttp.MessagesErrorOutput{Rules: b.support().Rules}.GeminiExhausted(b.c, original)
	} else if original == nil {
		b.writeError(http.StatusBadGateway, "api_error", "", "Upstream request failed")
	} else if b.source == protocol.ProtocolAnthropicMessages {
		b.support().HandleAnthropicFailoverExhausted(b.c, original, *b.streamStarted)
	} else {
		b.support().HandleFailoverExhausted(b.c, original, *b.streamStarted)
	}
}

func (b *textSession) OtherFailure(err error) {
	if gatewayhttp.MarkClientDisconnect(b.c, b.result != nil && b.result.ClientDisconnect || b.nativeResult != nil && b.nativeResult.ClientDisconnect) {
		return
	}
	if msg, ok := gatewayhttp.AnthropicBetaBlockedMessage(err); ok {
		gatewayhttp.MarkOpsClientBusinessLimited(b.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		if !gatewayhttp.IsResponseCommitted(b.c) && !gatewayhttp.TerminalSSEDelivered(b.c) {
			b.writeError(http.StatusBadRequest, "invalid_request_error", "", msg)
			b.wroteFallback = true
		}
		return
	}
	if routing.IsModelAttributeError(err) {
		if !gatewayhttp.IsResponseCommitted(b.c) {
			b.writeError(http.StatusBadRequest, "invalid_request_error", "", apperror.FromError(err).Message)
		}
		return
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
		b.wroteFallback = b.support().EnsureAnthropicErrorResponse(b.c, *b.streamStarted)
	case protocol.ProtocolGeminiGenerateContent:
		if !gatewayhttp.IsResponseCommitted(b.c) && (!b.c.Writer.Written() || gatewayhttp.CommittedSSE(b.c)) {
			gatewayhttp.WriteGoogleError(b.c, http.StatusBadGateway, "Upstream request failed")
		}
	default:
		b.wroteFallback = b.support().EnsureOpenAIStreamReadErrorResponse(b.c, err, *b.streamStarted) || gatewayhttp.DefaultOpenAIErrorOutput().EnsureResponse(b.c, *b.streamStarted, err)
	}
	b.reqLog.Warn("gateway.forward_failed", zap.Int64("provider_id", b.provider.Record.ID), zap.Error(err))
}
