package messages

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// native_exchange.go captures the response, accepted wire body and usage
// once for ordinary and API-key Messages. The transport owns body closure.

// exchangeMessages installs observations on the actual Anthropic target.
// Only native preparation adopts a repaired body and acknowledges acceptance.
// A rejected dispatch never enters the successful reader or receipt path.
func (p *attempt) exchangeMessages(ctx context.Context, in attemptProfile, target *anthropic.Target, body []byte, originalModel string, reqStream bool, adoptWire func([]byte) error) (*gatewayexecution.NativeResult, error) {
	reqModel := target.Model
	startTime := target.StartedAt
	var earlyResult *gatewayexecution.NativeResult
	var streamResult *anthropic.StreamResult
	var performance *timing.Performance
	lastWireBody := body
	writerSizeBeforeStream := 0
	stopped := false
	target.ProviderID = p.provider.Record.ID
	var requestID string
	target.Response = p.s.responseOptions(p.c, p.state, p.provider, reqModel, target.Passthrough)
	target.BeforeResponse = func(ctx context.Context, resp *http.Response, wire []byte) (bool, error) {
		p.response = resp
		requestID = resp.Header.Get("x-request-id")
		lastWireBody = wire
		if resp.StatusCode >= 400 {
			var err error
			stopped = true
			earlyResult, err = p.rejectMessages(ctx, in, reqModel, target.Passthrough)
			return true, err
		}
		if adoptWire != nil {
			if err := adoptWire(wire); err != nil {
				stopped = true
				return true, err
			}
		}
		return false, nil
	}
	if !target.Passthrough {
		target.BeforeStream = func() { writerSizeBeforeStream = p.c.Size() }
	}
	target.OnStream = func(r *anthropic.StreamResult, _ error) {
		if r != nil {
			streamResult = r
			performance = timing.PerformanceFromContext(ctx)
		}
	}
	attempt, err := (anthropic.Executor{}).Execute(ctx, upstream.AttemptInput{Protocol: protocol.ProtocolAnthropicMessages, Body: body, ResponseModel: originalModel, Stream: reqStream, Target: target}, p.c.Sink())
	err = messageFailure(err)
	if stopped {
		return earlyResult, err
	}
	resp := p.response
	if resp == nil {
		return nil, err
	}
	if err != nil {
		if event, ok := errors.AsType[*upstream.InBandError](err); ok && !target.Passthrough {
			size := p.c.Size()
			canRecover := size <= 0 && (!reqStream || size == writerSizeBeforeStream)
			if terminal := p.observeMessageEvent(ctx, in, reqModel, requestID, event, canRecover); terminal != nil {
				return nil, terminal
			}
		}

		if reqStream && streamResult != nil && streamResult.Usage.HasObservedTokens() {
			if _, retry := errors.AsType[*failover.UpstreamFailoverError](err); retry {
				return nil, err
			}
			usage := *streamResult.Usage
			if strings.TrimSpace(usage.Speed) == "" && strings.EqualFold(strings.TrimSpace(gjson.GetBytes(lastWireBody, "speed").String()), "fast") {
				usage.Speed = "fast"
			}
			partial := &gatewayexecution.NativeResult{
				RequestID:        requestID,
				UpstreamHeaders:  resp.Header,
				Usage:            usage,
				Model:            originalModel,
				UpstreamModel:    reqModel,
				Stream:           true,
				Duration:         time.Since(startTime),
				Timings:          performance,
				ClientDisconnect: streamResult.ClientDisconnect,
			}
			if !target.Passthrough {
				partial.UpstreamResponseModel = attempt.UpstreamResponseModel
			}
			return partial, err
		}
		return nil, err
	}
	return &gatewayexecution.NativeResult{
		RequestID:                   requestID,
		UpstreamHeaders:             resp.Header,
		UsageState:                  attempt.TokenState(),
		Usage:                       attempt.Usage,
		Model:                       originalModel,
		UpstreamModel:               reqModel,
		UpstreamResponseServiceTier: p.c.ServiceTier(),
		UpstreamResponseModel:       attempt.UpstreamResponseModel,
		Stream:                      reqStream,
		Duration:                    time.Since(startTime),
		ClientDisconnect:            attempt.ClientDisconnect,
	}, nil
}

// observeMessageEvent uses the original failure and delivery progress to
// decide whether a committed stream can still be recovered.
func (p *attempt) observeMessageEvent(ctx context.Context, in attemptProfile, reqModel, requestID string, event *upstream.InBandError, canRecover bool) error {
	body, semanticStatus := event.Body, event.Status

	var decision failover.ErrorDecision
	// Only actual provider failures can influence availability. Never feed
	// validation or size errors to the permission-denial policy.
	if canRecover && failover.ShouldFailover(semanticStatus) {
		decision = p.Health(ctx, "failover_synthetic", semanticStatus, p.response.Header, body, reqModel)
	}
	upstreamMsg := logredact.SanitizeUpstreamQueries(strings.TrimSpace(upstream.ExtractErrorMessage(body)))

	upstreamDetail := ""
	if in.LogErrorBody {
		maxBytes := in.LogErrorBodyMaxBytes
		// Retain bounded detail when no positive budget was configured.
		if maxBytes <= 0 {
			maxBytes = 2048
		}
		upstreamDetail = logredact.TruncateUTF8(string(body), maxBytes)
	}

	p.c.Observe(conversation.Notice{
		RuleBody:           body,
		Platform:           in.Platform,
		ProviderID:         in.ProviderID,
		ProviderName:       in.ProviderName,
		UpstreamStatusCode: semanticStatus,
		UpstreamRequestID:  requestID,
		Kind:               "stream_error",
		Message:            upstreamMsg,
		Detail:             upstreamDetail,
	})

	// Keep the provider body out of routine logs.
	logging.LegacyPrintf("service.gateway", "[Forward] Messages rejection: Provider=%d RequestID=%s status=%d", in.ProviderID, requestID, semanticStatus)
	// Plain JSON requires uncommitted HTTP headers. Provider recovery remains
	// possible after heartbeat-only commitment because adjusted size excludes
	// those bytes and no provider content has reached the client.
	if decision.Generic && !p.c.Written() {
		p.c.GenericError()
		return fmt.Errorf("upstream SSE error not in custom error codes")
	}
	if canRecover && decision.Failover {
		return p.FailoverError(semanticStatus, body, decision.RetrySameProvider)
	}
	return nil
}

// rejectMessages applies provider health before display and limits optional
// 400 recovery to ordinary Messages attempts.
func (p *attempt) rejectMessages(ctx context.Context, in attemptProfile, reqModel string, passthrough bool) (*gatewayexecution.NativeResult, error) {
	resp := p.response
	if failover.ShouldFailover(resp.StatusCode) {
		// Preserve captured partial bytes despite a read error; resetting makes
		// that evidence available for the policy reader before the selected
		// failover error retains the local byte slice.
		respBody, _ := p.ReadErrorBody()
		p.ResetErrorBody(respBody)

		// Bound routine failure logs separately from optional detailed observation.
		prefix := "[Forward]"
		if passthrough {
			prefix = "[Anthropic Passthrough]"
		}
		logging.LegacyPrintf("service.gateway", "%s Upstream error (failover): Provider=%d(%s) Status=%d RequestID=%s Body=%s", prefix,
			in.ProviderID, in.ProviderName, resp.StatusCode, resp.Header.Get("x-request-id"), logredact.TruncateUTF8(string(respBody), 1000))

		decision := p.Health(ctx, "failover", resp.StatusCode, resp.Header, respBody, reqModel)
		if decision.Generic {
			return p.HandleError(ctx, reqModel)
		}
		notice := conversation.Notice{
			RuleBody:           respBody,
			Platform:           in.Platform,
			ProviderID:         in.ProviderID,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  resp.Header.Get("x-request-id"),
			Kind:               "failover",
			Passthrough:        passthrough,
			Message:            upstream.ExtractErrorMessage(respBody),
		}
		if in.LogErrorBody {
			notice.Detail = logredact.TruncateUTF8(string(respBody), in.LogErrorBodyMaxBytes)
		}
		if passthrough {
			notice.ProviderName = in.ProviderName
		}
		p.c.Observe(notice)
		return nil, p.FailoverError(resp.StatusCode, respBody, decision.RetrySameProvider)
	}
	if !passthrough && resp.StatusCode == 400 && in.FailoverOn400 {
		respBody, readErr := p.ReadErrorBody()
		// Classification requires readable 400 evidence. Delegate a failed
		// read to ordinary error handling; this branch has not installed a
		// replacement reader, so the adapter determines any remaining bytes.
		if readErr != nil {
			return p.HandleError(ctx, reqModel)
		}
		p.ResetErrorBody(respBody)

		// Recover only the recognized 400 body class under the enabled setting.
		// Record a sanitized summary before health can select generic output
		// or permit a failover signal from the captured source evidence.
		if messageFailover400(respBody) {
			upstreamMsg := strings.TrimSpace(upstream.ExtractErrorMessage(respBody))
			upstreamMsg = logredact.SanitizeUpstreamQueries(upstreamMsg)
			upstreamDetail := ""
			if in.LogErrorBody {
				maxBytes := in.LogErrorBodyMaxBytes
				// A missing detail budget retains a bounded body excerpt.
				if maxBytes <= 0 {
					maxBytes = 2048
				}
				upstreamDetail = logredact.TruncateUTF8(string(respBody), maxBytes)
			}
			p.c.Observe(conversation.Notice{
				RuleBody:           respBody,
				Platform:           in.Platform,
				ProviderID:         in.ProviderID,
				ProviderName:       in.ProviderName,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  resp.Header.Get("x-request-id"),
				Kind:               "failover_on_400",
				Message:            upstreamMsg,
				Detail:             upstreamDetail,
			})

			if in.LogErrorBody {
				logging.LegacyPrintf("service.gateway",
					"Provider %d: 400 error, attempting failover: %s",
					in.ProviderID,
					logredact.TruncateLine(respBody, in.LogErrorBodyMaxBytes),
				)
			} else {
				logging.LegacyPrintf("service.gateway", "Provider %d: 400 error, attempting failover", in.ProviderID)
			}
			decision := p.Health(ctx, "failover", resp.StatusCode, resp.Header, respBody, reqModel)
			if decision.Generic {
				return p.HandleError(ctx, reqModel)
			}
			return nil, p.FailoverError(resp.StatusCode, respBody, decision.RetrySameProvider)
		}
	}
	return p.HandleError(ctx, reqModel)
}
