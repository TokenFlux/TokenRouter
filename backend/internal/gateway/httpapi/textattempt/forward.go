package textattempt

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// forward.go manages a single exchange and separates HTTP commitment from actual output.

// Forward retires provider capacity before recovery, feedback and capture.
func (b *textSession) Forward() conversation.Outcome {
	b.result = nil
	b.nativeClientDisconnect = false
	b.cyberPolicyHandled = false
	if b.forwardBody == nil {
		b.forwardBody = b.body
	}
	if !b.routingStart.IsZero() {
		gatewayhttp.SetOpsLatencyMs(b.c, gatewayhttp.OpsRoutingLatencyMsKey, time.Since(b.routingStart).Milliseconds())
	}
	started := time.Now()
	b.writerSizeBeforeForward = gatewayhttp.HeartbeatAdjustedWrittenSize(b.c)
	ctx := b.Context()
	if b.repairs != nil {
		ctx = b.repairs.Bind(ctx, b.provider.Record.ID)
	}
	out := func() conversation.Outcome {
		defer b.Release()
		if b.source == protocol.ProtocolGeminiGenerateContent {
			return b.forwardGemini(ctx)
		}
		return b.forwardConversation(ctx)
	}()
	if prepErr, local := errors.AsType[*gatewayhttp.TextPreparationError](out.Err); local {
		// Preserve a rejection already written by pricing or a capability gate.
		// The HTTP adapter alone presents unhandled preparation errors.
		if !gatewayhttp.IsResponseCommitted(b.c) && !gatewayhttp.TerminalSSEDelivered(b.c) && !gatewayhttp.HasOpsClientBusinessLimited(b.c) && (!b.c.Writer.Written() || gatewayhttp.CommittedSSE(b.c)) {
			b.writeError(http.StatusInternalServerError, "api_error", "", prepErr.ClientMessage())
		}
		out.Stop = true
	}
	if out.Stop {
		return out
	}
	elapsed := time.Since(started).Milliseconds()
	if upstreamMS, _ := attemptsupport.GetContextInt64(b.c, gatewayhttp.OpsUpstreamLatencyMsKey); upstreamMS > 0 && elapsed > upstreamMS {
		elapsed -= upstreamMS
	}
	gatewayhttp.SetOpsLatencyMs(b.c, gatewayhttp.OpsResponseLatencyMsKey, elapsed)
	outputChanged := gatewayhttp.HeartbeatAdjustedWrittenSize(b.c) != b.writerSizeBeforeForward
	out.Attempt.HTTPCommitted = b.c.Writer.Written()
	out.Attempt.RetryCommitted = outputChanged || gatewayhttp.IsResponseCommitted(b.c)
	if retry, ok := errors.AsType[*failover.UpstreamFailoverError](out.Err); ok {
		snapshot := *retry
		snapshot.Platform = b.provider.Record.Platform
		snapshot.ResponseHeaders = http.Header(retry.ResponseHeaders).Clone()
		snapshot.ResponseBody = bytes.Clone(retry.ResponseBody)
		out.Failure = &failover.AttemptFailure{Cause: &snapshot, Policy: snapshot.RetryFailure()}
		out.FirstOutputRecovery = retry.SafeToFailoverAfterWrite
	}
	return out
}

// forwardConversation applies client constraints before dispatch. Only
// Responses can carry passthrough-dependent encrypted reasoning.
func (b *textSession) forwardConversation(ctx context.Context) conversation.Outcome {
	if b.acquireImage != nil {
		attemptProvider := b.provider
		if resolved, err := gatewaycapture.ProviderForProtocolAttempt(ctx, attemptProvider); err == nil && resolved != nil {
			attemptProvider = resolved
		}
		if attemptProvider != nil && attemptProvider.Route.Operation().IsImage() && !b.acquireImage() {
			return conversation.Outcome{Stop: true, Err: errors.New("image generation concurrency limit exceeded")}
		}
	}
	f := b.bindings.Forward
	in := gatewayhttp.TextExchange{Source: b.source, Body: b.forwardBody, CacheKey: b.promptCacheKey, ClientModel: b.reqModel, Stream: b.reqStream}
	switch b.source {
	case protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIChatCompletions:
		var tls egress.TLSFingerprintRouterMatchResult
		if f.MatchOpenAITLSFingerprintRouterForRequest != nil {
			tls = f.MatchOpenAITLSFingerprintRouterForRequest(b.c, b.provider)
		}
		if f.EnforceOpenAIClientPolicyForRequest != nil {
			if err := f.EnforceOpenAIClientPolicyForRequest(ctx, b.c, b.provider, b.forwardBody, tls); err != nil {
				return conversation.Outcome{Stop: true, Err: err}
			}
		}
		in.TLS = []egress.TLSFingerprintRouterMatchResult{tls}
		if b.source == protocol.ProtocolAnthropicMessages {
			in.MappedModel = b.forwardModel
			gatewayhttp.BindNativeMessageStreamState(b.c, b.streamStarted)
		}
	case protocol.ProtocolOpenAIResponses:
		in.Body = deriveOpenAIForwardAttemptBody(b.reqLog, b.forwardBody, b.provider, &b.passthroughFailoverState)
	}
	result, err := f.Exchange(ctx, b.c, b.provider, in)
	if b.source == protocol.ProtocolAnthropicMessages && gatewayhttp.NativeMessageIntercepted(b.c) {
		return conversation.Outcome{Stop: true}
	}
	return b.observeResult(result, err)
}

// observeResult captures usage independently from the HTTP commit point.
func (b *textSession) observeResult(result *gatewayexecution.Observation, err error) conversation.Outcome {
	b.result = result
	if _, rejected := errors.AsType[*gatewayhttp.TextPreparationError](err); rejected {
		return conversation.Outcome{Stop: true, Err: err}
	}
	if gatewayhttp.GetOpsCyberPolicy(b.c) != nil {
		input := b.body
		if b.sessionHashBody != nil {
			input = b.sessionHashBody
		}
		b.cyberPolicyHandled = b.support().RecordCyberPolicyIfMarked(b.c, b.apiKey, b.provider, b.subscription, b.reqModel, err != nil, input, gatewayhttp.ClientRequestedUsageFields(b.c, b.groupMapping, b.reqModel, ""), b.payloadHash(), b.nativeCompactionV2)
	}
	attempt := result.Snapshot(err)
	var completion conversation.Completion
	switch {
	case result == nil:
	case err == nil || result.ImageReceipt:
		completion = conversation.Completed
	default:
		completion = conversation.InterruptedCompletion(attempt)
	}
	return conversation.Outcome{Attempt: attempt, Err: err, Completion: completion}
}
