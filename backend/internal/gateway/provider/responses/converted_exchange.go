package responses

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"go.uber.org/zap"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/capture"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/compat"
	gatewaygrok "github.com/TokenFlux/TokenRouter/internal/gateway/provider/grok"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/transport"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// converted_exchange.go executes an encoded Responses request. Messages, Chat
// and Gemini share transport, repair admission, receipt capture and delivery.
// A source rebuild re-enters preparation with a new conversion scope. A Grok
// ciphertext repair instead updates only the already encoded request.

type convertedAttempt struct {
	input                   compat.ResponsesInput
	plan                    ConversionPlan
	exchange                *convert.Exchange
	body                    []byte
	started                 time.Time
	original, upstreamModel string
	stream, stripEffort     bool
	cacheKey, turnState     string
	digest, matchedDigest   string
}

func (a convertedAttempt) run(ctx context.Context, p ConvertedResponsesPorts) (*gatewayexecution.Observation, error) {
	in := a.input
	profile := in.Profile
	messages := in.Source == protocol.ProtocolAnthropicMessages
	grokMessages := messages && profile.Platform == "grok"
	body, err := p.ApplyConvertedTier(ctx, in.Source, a.upstreamModel, a.body)
	if err != nil {
		return nil, err
	}
	var grokCacheIdentity string
	if grokMessages {
		body, grokCacheIdentity, err = p.PrepareGrok(body, a.cacheKey, a.upstreamModel, profile.GrokOAuth)
		if err != nil {
			return nil, err
		}
	}
	effort := requeststate.ExtractOpenAIReasoningEffortFromBody(body)
	if !messages {
		if effort == nil && a.stripEffort {
			if norm := protocolopenai.NormalizeRecordedReasoningEffort(a.exchange.Info().Effort); norm != "" {
				effort = &norm
			}
		}
		effort = modelinput.ApplyThinkingEnabledFallback(effort, body, a.plan.BillingModel)
	}
	token, err := p.ConvertedCredential(ctx, in.Source, messages && profile.UsesCodex && !grokMessages)
	if err != nil {
		return nil, fmt.Errorf("get access token: %w", err)
	}
	var resp *http.Response
	var droppedCiphertexts int
	var captured []byte
	for attempt := 0; ; attempt++ {
		upstreamCtx, release := transport.DetachUpstreamContext(ctx)
		req, buildErr := p.BuildConverted(upstreamCtx, body, token, a.cacheKey, grokCacheIdentity, grokMessages)
		release()
		if buildErr != nil {
			if attempt > 0 {
				return nil, fmt.Errorf("build grok retry request: %w", buildErr)
			}
			return nil, fmt.Errorf("build upstream request: %w", buildErr)
		}
		if attempt == 0 {
			a.applySession(req)
		} else {
			upstream.StageSignatureRetry(ctx, a.exchange, in.Losses.Tokens+droppedCiphertexts, in.Losses.Reasoning)
		}
		resp, err = p.DispatchResponses(ctx, req, false)
		if err != nil {
			return nil, err
		}
		if !grokMessages || attempt > 0 || resp.StatusCode != http.StatusBadRequest {
			break
		}
		respBody := captureErrorBody(resp, p)
		shouldStrip := gatewaygrok.GrokBodyCodec().IsGrokInvalidEncryptedContentResponse(resp.StatusCode, respBody) ||
			gatewaygrok.GrokBodyCodec().RequestHasGrokEncryptedReasoning(body)
		if !shouldStrip {
			captured = respBody
			break
		}
		retryBody, changed, dropped := protocolopenai.StripResponsesEncryptedReasoningWithCount(body)
		if !changed || !upstream.TakeRepair(ctx, upstream.RepairEncrypted) {
			captured = respBody
			break
		}
		body = retryBody
		droppedCiphertexts = dropped
		logging.L().Info("openai messages (ir): retrying after stripping invalid Grok encrypted_content",
			zap.Int64("provider_id", a.input.Profile.ID),
			zap.Bool("cache_identity_present", strings.TrimSpace(grokCacheIdentity) != ""),
			zap.String("upstream_error_preview", transport.TruncateOpenAIWSLogValue(string(respBody), 240)),
		)
	}

	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusBadRequest {
		respBody := captured
		if respBody == nil {
			respBody = captureErrorBody(resp, p)
		}
		if retry, err := recoverAgentTask(ctx, p, resp.StatusCode, respBody, requeststate.AgentTaskRecoveryTried(ctx)); err != nil {
			return nil, err
		} else if retry {
			retryCtx := telemetry.WithProtocolConversionScope(requeststate.WithAgentTaskRecovery(ctx))
			return p.Rebuild(retryCtx, in.TextInput)
		}
		respBody = p.RedactErrorBody(ctx, respBody)
		resp.Body = io.NopCloser(bytes.NewReader(respBody))
		upstreamMsg := logredact.SanitizeUpstreamQueries(strings.TrimSpace(upstream.ExtractErrorMessage(respBody)))
		if in.Source == protocol.ProtocolAnthropicMessages && profile.Platform == "grok" &&
			gatewaygrok.GrokBodyCodec().IsGrokInvalidEncryptedContentResponse(resp.StatusCode, respBody) &&
			!gatewaygrok.GrokBodyCodec().GrokEncryptedContentStripRetried(ctx) {
			// Strip rejected thinking signatures and empty redacted blocks losslessly via
			// jsontext in an isolated conversion scope so a subsequent Grok replay
			// retains readable thinking text without summing prior attempt losses.
			if strippedBody, strippedOK, losses := protocolanthropic.StripMessagesSignatureBlocksWithLosses(in.Body, true); strippedOK && upstream.TakeRepair(ctx, upstream.RepairSignature) {
				logging.L().Info("openai messages (ir): stripping thinking signatures for Grok failover retry",
					zap.Int64("provider_id", profile.ID),
				)
				retryCtx := telemetry.WithProtocolConversionScope(gatewaygrok.GrokBodyCodec().MarkGrokEncryptedContentStripRetried(ctx))
				in.Body, in.Losses = strippedBody, losses
				return p.Rebuild(retryCtx, in.TextInput)
			}
		}

		if err := p.FailoverHTTP(ctx, resp, respBody, upstreamMsg, a.upstreamModel); err != nil {
			return nil, err
		}
		return p.SourceErrorResponse(in.Source, resp, a.plan.BillingModel)
	}
	if messages {
		if grokMessages && profile.Type == "oauth" {
			p.UpdateGrokUsage(ctx, a.upstreamModel, resp.Header, resp.StatusCode)
		}
		if profile.UsesCodex && a.cacheKey != "" {
			if state := strings.TrimSpace(resp.Header.Get("x-codex-turn-state")); state != "" {
				p.BindTurnState(ctx, a.cacheKey, state)
			}
		}
	}
	output := upstream.NewDeferredOutputContext(p.Sink())
	convOpts := p.ConvertedResponseOptions(resp, in.Source, a.original, a.plan.BillingModel, a.upstreamModel, len(in.Body))
	if ctx != nil {
		// Pass the active retry context so FinalizeExchangeConversion updates this
		// attempt's isolated scope even when resp.Request is synthetic in tests.
		convOpts.RequestContext = ctx
	}
	var nativeResult *openai.CompatResponseResult
	var handleErr error
	if a.stream {
		nativeResult, handleErr = openai.ReadConvertedStreaming(resp, output, a.exchange, convOpts, a.original, a.upstreamModel, a.started)
	} else {
		nativeResult, handleErr = openai.ReadConvertedBuffered(resp, output, a.exchange, convOpts, a.original, a.upstreamModel, a.started)
	}
	result := capture.ChatForwardResult(nativeResult, a.plan.BillingModel)
	if p.CyberPolicy() {
		if handleErr == nil {
			handleErr = gatewayexecution.ErrCyberPolicyForwarded
		}
		return nil, handleErr
	}

	if handleErr != nil {
		return result, handleErr
	}
	if result != nil {
		if a.cacheKey != "" && a.digest != "" {
			p.BindDigestKey(a.plan.APIKeyID, a.digest, a.cacheKey, a.matchedDigest)
		}
		if tier := p.ResolvedServiceTier(requeststate.ExtractOpenAIServiceTierFromBody(body)); tier != nil {
			result.ServiceTier = tier
		}
		if !messages || (effort != nil && *effort != "") {
			result.ReasoningEffort = effort
		}
	}
	recordUsage := profile.UsesCodex
	if messages {
		recordUsage = profile.Type == "oauth" && !grokMessages
	}
	if recordUsage {
		p.UpdateCodexUsage(ctx, resp.Header)
	}
	return result, nil
}

// applySession respects Chat's already isolated keys and Messages' distinct
// conversation header rules. Grok manages its own session during construction.
func (a convertedAttempt) applySession(req *http.Request) {
	messages := a.input.Source == protocol.ProtocolAnthropicMessages
	profile := a.input.Profile
	if a.cacheKey != "" && (!messages || profile.Platform != "grok") {
		key := a.cacheKey
		if messages || !a.input.CacheIsolated {
			key = openai.IsolateOpenAIUpstreamSessionID(a.plan.APIKeyID, a.plan.IdentityNamespace, key)
		}
		id := upstream.GenerateSessionUUID(key)
		req.Header.Set("session_id", id)
		if messages && req.Header.Get("conversation_id") != "" {
			req.Header.Set("conversation_id", id)
		}
	}
	if !messages {
		return
	}
	if profile.UsesCodex && profile.Platform != "grok" {
		openai.EnsureCodexIdentityHeaders(req.Header)
		openai.EnforceCodexIdentityHeaders(req.Header)
	}
	if profile.UsesCodex && a.cacheKey != "" && !a.plan.HasConversationID {
		req.Header.Del("conversation_id")
	}
	if a.turnState != "" && req.Header.Get("x-codex-turn-state") == "" {
		req.Header.Set("x-codex-turn-state", a.turnState)
	}
}

// captureErrorBody retains one bounded diagnostic before closing the wire
// body. Presentation and any later classifiers share the replayable copy.
func captureErrorBody(resp *http.Response, p ResponsesExchange) []byte {
	body := p.ReadErrorBody(resp)
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return body
}

// recoverAgentTask admits at most one registration repair per request. A
// successful repair still requires each route to rebuild its own headers.
func recoverAgentTask(ctx context.Context, p ResponsesExchange, status int, body []byte, spent bool) (bool, error) {
	if spent || !p.IsAgentIdentity(ctx) || !openai.IsAgentTaskInvalidHTTPResponse(status, body) || !upstream.TakeRepair(ctx, upstream.RepairCredentials) {
		return false, nil
	}
	if err := p.RecoverAgentTask(ctx); err != nil {
		return false, fmt.Errorf("agent identity task recovery failed: %w", err)
	}
	return true, nil
}
