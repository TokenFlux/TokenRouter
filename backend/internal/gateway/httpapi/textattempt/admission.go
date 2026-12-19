package textattempt

import (
	"errors"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
)

// admission.go binds attempt capacity and checks replay safety against delivered output.

func (b *textSession) Acquire() bool {
	if b.isCountTokens() {
		if b.selection != nil {
			b.providerReleaseFunc = b.selection.ReleaseFunc
			b.selection.ReleaseFunc = nil
		}
		return true
	}
	resources := *b.support()
	if b.geminiConcurrency != nil {
		resources.Concurrency = b.geminiConcurrency
	} else if resources.Concurrency != nil {
		resources.Concurrency = resources.Concurrency.ForProtocol(b.source)
	}
	var acquired bool
	b.providerReleaseFunc, acquired = resources.AcquireOpenAIProviderSlot(b.c, b.apiKey.GroupID, b.sessionHash, b.selection, b.reqStream, b.streamStarted, b.reqLog, func(status int, kind, code, message string) {
		b.writeError(status, kind, code, message)
	})
	return acquired
}

func (b *textSession) RetryReady(failure *failover.AttemptFailure) bool {
	err := failure.Cause
	var failoverErr *failover.UpstreamFailoverError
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
	if failoverErr.ShouldReportProviderScheduleFailure() {
		b.reportAttemptScheduleResult(attemptsupport.OpenAIProviderScheduleModel(b.c, b.provider, b.forwardModel, b.requireCompact, nil), false, nil, failoverErr.StatusCode, err)
	}
	if gatewayhttp.IsResponseCommitted(b.c) || gatewayhttp.TerminalSSEDelivered(b.c) || !attemptsupport.OpenAIForwardMayFailover(b.c, b.writerSizeBeforeForward, failoverErr) {
		if !failoverErr.ShouldReportProviderScheduleFailure() && b.bindings.Selection.ObserveOpenAIProviderHealthFailure != nil {
			b.bindings.Selection.ObserveOpenAIProviderHealthFailure(b.Context(), b.provider, err)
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
	return true
}

// Release retires an acquired slot on dispatch or an expired reservation.
func (b *textSession) Release() {
	if release := b.providerReleaseFunc; release != nil {
		b.providerReleaseFunc = nil
		release()
	}
}
