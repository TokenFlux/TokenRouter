package textattempt

import (
	"context"
	"errors"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	textflow "github.com/TokenFlux/TokenRouter/internal/gateway/text"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// forward.go manages a single exchange and separates HTTP commitment from actual output.

// Forward retires provider capacity before recovery, feedback and capture.
func (b *textSession) Forward() textflow.Outcome {
	b.nativeResult, b.result = nil, nil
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
	if b.switchCount > 0 {
		ctx = requeststate.WithProviderSwitchCount(ctx, b.switchCount)
	}
	out := func() textflow.Outcome {
		if release := b.providerReleaseFunc; release != nil {
			defer release()
			b.providerReleaseFunc = nil
		}
		if b.source == protocol.ProtocolGeminiGenerateContent {
			return b.forwardGemini(ctx)
		}
		return b.forwardConversation(ctx)
	}()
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
	if retry, ok := errors.AsType[*forwardcore.UpstreamFailoverError](out.Err); ok {
		out.Failure = &textflow.AttemptFailure{Cause: retry, Policy: retry.RetryFailure()}
		out.FirstOutputRecovery = retry.SafeToFailoverAfterWrite
	}
	return out
}

func (b *textSession) forwardConversation(ctx context.Context) textflow.Outcome {
	f := b.bindings.Forward
	if b.source == protocol.ProtocolAnthropicMessages || b.source == protocol.ProtocolOpenAIChatCompletions {
		var tls egress.TLSFingerprintRouterMatchResult
		if f.MatchOpenAITLSFingerprintRouterForRequest != nil {
			tls = f.MatchOpenAITLSFingerprintRouterForRequest(b.c, b.provider)
		}
		if f.EnforceOpenAIClientPolicyForRequest != nil {
			if err := f.EnforceOpenAIClientPolicyForRequest(ctx, b.c, b.provider, b.forwardBody, tls); err != nil {
				return textflow.Outcome{Stop: true, Err: err}
			}
		}
		if b.source == protocol.ProtocolAnthropicMessages {
			gatewayhttp.BindNativeMessageStreamState(b.c, b.streamStarted)
			result, err := f.ForwardAsAnthropic(ctx, b.c, b.provider, b.forwardBody, b.promptCacheKey, b.forwardModel, tls)
			if gatewayhttp.NativeMessageIntercepted(b.c) {
				return textflow.Outcome{Stop: true}
			}
			return b.observeResult(result, err)
		}
		return b.observeResult(f.ForwardAsChatCompletions(ctx, b.c, b.provider, b.forwardBody, b.promptCacheKey, "", tls))
	}
	body := deriveOpenAIForwardAttemptBody(b.reqLog, b.forwardBody, b.provider, &b.passthroughFailoverState)
	return b.observeResult(f.Forward(ctx, b.c, b.provider, body))
}

// observeResult captures usage independently from the HTTP commit point.
func (b *textSession) observeResult(result *forwardcore.OpenAIResult, err error) textflow.Outcome {
	b.result = result
	if gatewayhttp.GetOpsCyberPolicy(b.c) != nil {
		input := b.body
		if b.sessionHashBody != nil {
			input = b.sessionHashBody
		}
		b.cyberPolicyHandled = b.support().RecordCyberPolicyIfMarked(b.c, b.apiKey, b.provider, b.subscription, b.reqModel, err != nil, input, gatewayhttp.ClientRequestedUsageFields(b.c, b.groupMapping, b.reqModel, ""), b.payloadHash(), b.nativeCompactionV2)
	}
	attempt := observedAttempt(result, err)
	return textflow.Outcome{Attempt: attempt, Err: err, HasResult: result != nil, Images: attempt.ObservedImages > 0, NativePartial: err != nil && result != nil && result.NativeUsage != nil && attempt.HasUsage}
}
