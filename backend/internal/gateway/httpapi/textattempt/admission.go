package textattempt

import (
	"errors"

	"go.uber.org/zap"

	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	textflow "github.com/TokenFlux/TokenRouter/internal/gateway/text"
)

// admission.go binds attempt capacity and checks replay safety against delivered output.

func (b *textSession) Acquire() bool {
	if b.sessionAttempts != nil && b.bindings.Sessions.Track != nil {
		b.bindings.Sessions.Track(b.sessionAttempts, b.provider, b.sessionHash)
	}
	resources := *b.support()
	if b.geminiConcurrency != nil {
		resources.Concurrency = b.geminiConcurrency
	}
	var acquired bool
	b.providerReleaseFunc, acquired = resources.AcquireOpenAIProviderSlot(b.c, b.apiKey.GroupID, b.sessionHash, b.selection, b.reqStream, b.streamStarted, b.reqLog, func(status int, kind, code, message string) {
		b.writeError(status, kind, code, message)
	})
	return acquired
}

func (b *textSession) RetryReady(failure *textflow.AttemptFailure) bool {
	err := failure.Cause
	var failoverErr *forwardcore.UpstreamFailoverError
	if !errors.As(err, &failoverErr) {
		return false
	}
	if gatewayhttp.FailoverClientGone(b.c) {
		b.reqLog.Info("openai.failover_aborted_client_disconnected",
			zap.Int64("provider_id", b.provider.Record.ID),
			zap.Int("upstream_status", failoverErr.StatusCode),
		)
		return false
	}
	b.support().RecordOpenAICyberWarning(b.c, b.reqLog, b.apiKey, b.provider, b.reqModel, failoverErr.StatusCode, failoverErr.ResponseBody, err.Error())
	if gatewayhttp.TerminalSSEDelivered(b.c) || !attemptsupport.OpenAIForwardMayFailover(b.c, b.writerSizeBeforeForward, failoverErr) {
		if failoverErr.ShouldReportProviderScheduleFailure() {
			// Record mid-stream upstream failures in scheduler EWMA health even
			// when already emitted output bytes prohibit replaying on another peer.
			b.reportAttemptScheduleResult(attemptsupport.OpenAIProviderScheduleModel(b.c, b.provider, b.forwardModel, b.requireCompact, nil), false, nil, failoverErr.StatusCode, err)
		} else if b.bindings.Selection.ObserveOpenAIProviderHealthFailure != nil {
			b.bindings.Selection.ObserveOpenAIProviderHealthFailure(b.c.Request.Context(), b.provider, err)
		}
		*b.streamStarted = true
		b.Exhausted(failure)
		return false
	}
	// Replay may remain safe after headers were committed. Mark the stream
	// before another attempt so exhausted recovery uses the protocol's
	// streaming terminal error path.
	if b.streamStarted != nil && b.c.Writer.Written() {
		*b.streamStarted = true
	}
	if failoverErr.ShouldReportProviderScheduleFailure() {
		b.reportAttemptScheduleResult(attemptsupport.OpenAIProviderScheduleModel(b.c, b.provider, b.forwardModel, b.requireCompact, nil), false, nil, failoverErr.StatusCode, err)
	}
	return true
}
