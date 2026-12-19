package messages

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// compatible_flows.go forwards native Messages requests through compatible
// Anthropic endpoints and defines client-protocol tags shared by compatible
// Anthropic adapters. Direct Messages retains the client stream choice and
// always runs PrepareNativeMessagesReplay ahead of model-attribute preparation
// so active tool loops unpack matching trc1 continuity envelopes or downgrade
// incompatible thinking blocks before effort and cache inspection.
//
// Billing and vendor models stay separate from the client response identity.
// Each attempt closes its upstream response body and evaluates provider
// failover before client error presentation; native output readers retain
// observed usage and the vendor-declared model on their result.

// NativeAnthropicKind values select the client error writer and output conversion
// used by adapters sharing one selected native Anthropic provider attempt.
const (
	NativeMessages  NativeAnthropicKind = iota // direct Messages output
	NativeResponses                            // Responses conversion output
	NativeChat                                 // Chat conversion output
)

// NativeAnthropicKind identifies the client protocol for a native Anthropic attempt.
type NativeAnthropicKind uint8

// ForwardNativeMessages executes a direct Messages attempt against the selected
// Anthropic-compatible endpoint. Nonblank model and protocol credentials are
// required; PrepareNativeMessagesReplay carrier rewriting runs ahead of
// model-attribute preparation, empty-text stripping, search-history cleanup,
// and group prompt-cache policy, and the client stream flag selects native reading.
//
// The runner closes the upstream response body after output or error handling.
// Output effort observed after model preparation is recorded on
// RequestedReasoningEffort separately from its thinking-derived display
// fallback, and partial reader observations can accompany a stream error.
func ForwardNativeMessages(ctx context.Context, body []byte, defaultMappedModel string, p NativeAnthropicPorts) (*gatewayexecution.Observation, error) {
	profile := p.Profile()
	startTime := time.Now()

	originalModel := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	if originalModel == "" {
		p.Error(http.StatusBadRequest, "invalid_request_error", "model is required")
		return nil, fmt.Errorf("missing model in request")
	}
	clientStream := gjson.GetBytes(body, "stream").Bool()

	// Retain the caller model for output while patching the mapped vendor model
	// into Messages bytes; native preparation then evaluates controls for that
	// selected upstream identity.
	billingModel := p.BillingModel(originalModel, defaultMappedModel)
	upstreamModel := p.UpstreamModel(billingModel)
	if upstreamModel != originalModel {
		rewritten, err := sjson.SetBytes(body, "model", upstreamModel)
		if err != nil {
			return nil, fmt.Errorf("rewrite model: %w", err)
		}
		body = rewritten
	}
	// Unpack matching trc1 signatures or retain passback unsigned thinking
	// ahead of PrepareModel and ThinkingFallback so downgraded active tool
	// loops update top-level thinking before attribute and effort inspection.
	rewritten, err := p.PrepareNativeMessagesReplay(ctx, upstreamModel, body)
	if err != nil {
		return nil, err
	}
	body = rewritten

	body, err = p.PrepareModel(ctx, body, upstreamModel)
	if err != nil {
		return nil, err
	}

	// Capture output_config.effort after model preparation. When no effort is
	// captured, enabled thinking can select high for passback families that
	// lack native effort; the result keeps that display default separate from
	// the captured request control.
	requestedReasoningEffort := protocol.NormalizeClaudeOutputEffort(gjson.GetBytes(body, "output_config.effort").String())
	reasoningEffort := p.ThinkingFallback(
		requestedReasoningEffort,
		body,
		billingModel,
	)

	// Apply the Messages passthrough filters, group cache policy, and outbound
	// Fast/1M policy: empty text and unsupported search history can cause
	// compatible upstreams to reject the request, eligible Claude targets apply
	// breakpoint and TTL rules, and body fast-mode blocks/filters run before
	// request construction (which also enforces header and override policies).
	body = p.StripEmpty(body)
	body = p.FilterSearch(body, upstreamModel)
	body = p.CachePolicy(ctx, body, upstreamModel)
	policy, err := gatewayprovider.ApplyAnthropicOutboundPolicy(ctx, nil, nil, upstreamModel, body, nil)
	if err != nil {
		return nil, err
	}
	body = policy.Body

	p.Log("[Messages passthrough] provider=%d(%s) platform=%s model=%s upstream=%s stream=%v",
		profile.ID, profile.Name, profile.Platform, originalModel, upstreamModel, clientStream)

	apiKey := strings.TrimSpace(p.ProtocolAPIKey())
	if apiKey == "" {
		return nil, failover.ProviderPreparationFailure(profile.Platform)
	}
	targetURL, err := p.TargetURL()
	if err != nil {
		return nil, err
	}

	p.PrepareTransport()

	upstreamCtx, releaseUpstreamCtx := p.StreamContext(ctx, clientStream)
	upstreamReq, err := p.BuildNative(upstreamCtx, body, apiKey, targetURL)
	releaseUpstreamCtx()
	if err != nil {
		return nil, err
	}

	resp, err := p.SendNative(upstreamReq)
	if err != nil {
		return nil, p.TransportErrorNative(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		respBody, upstreamMsg := p.ReadUpstreamError(resp)
		if foErr := p.FailoverHTTP(ctx, resp, respBody, upstreamMsg, upstreamModel); foErr != nil {
			return nil, foErr
		}
		// Use the shared Anthropic error formatter, passthrough rules, Ops observations,
		// and cyber-policy detection when failover is not requested.
		return p.ErrorResponse(resp, billingModel)
	}

	output := upstream.NewDeferredOutputContext(p.Sink())
	options := p.DirectOptions()
	var observed anthropic.NativeOutput
	if clientStream {
		observed, err = anthropic.NativeAnthropicStreaming(ctx, resp, output, options, upstreamModel)
	} else {
		observed, err = anthropic.NativeAnthropicBuffered(ctx, resp, output, options, billingModel)
	}
	if observed.Usage == nil {
		return nil, err
	}
	return &gatewayexecution.Observation{
		RequestID:       resp.Header.Get("x-request-id"),
		UpstreamHeaders: resp.Header,
		ModelIdentity: gatewayexecution.ModelIdentity{
			Model: originalModel, BillingModel: billingModel, UpstreamModel: upstreamModel,
			UpstreamResponseModel: observed.UpstreamResponseModel,
		},
		ConversationResult: gatewayexecution.ConversationResult{
			ReasoningEffort: reasoningEffort, RequestedReasoningEffort: requestedReasoningEffort,
		},
		UpstreamEndpoint: "/v1/messages",
		Stream:           clientStream,
		Duration:         time.Since(startTime),
		ClientDisconnect: observed.ClientDisconnect,
		Accounting:       protocol.InputDisjoint, UsageState: observed.UsageState, NativeUsage: observed.Usage,
		Usage: AnthropicUsageToOpenAI(observed.Usage),
	}, err
}
