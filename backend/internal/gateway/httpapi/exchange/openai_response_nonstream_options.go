package exchange

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	egressadapter "github.com/TokenFlux/TokenRouter/internal/egress/provider"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/health"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	responseprotocol "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_response_nonstream_options.go configures buffered Responses reading
// and resolves failed terminal output.
// Buffered Responses failures can arrive inside a successful HTTP transport
// response, including Compact exchanges. Provider health first classifies the
// terminal payload; commitment then determines whether that classification can
// request another provider or must produce a protocol error for the existing
// client response.
//
// NonStreamOptions binds body limits, response restoration and Compact output
// to the same request. Each failure is handled before any successful
// response ID or billing observation can be published.

// failedResponseTerminal classifies a failed terminal object for buffered
// Responses output. Callers supply the selected provider, live request and
// response headers after reading the terminal payload. Generic policy
// rejection commits its dedicated envelope before returning an error.
//
// An uncommitted response can return a failover signal when provider policy
// and event evidence permit it, with applied health effects passed directly
// into the builder. Otherwise the classified status and matched rule determine the
// JSON or Compact envelope. Cyber diagnostics remain protected.
func (p *OpenAIResponseOutput) failedResponseTerminal(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider, resp *http.Response, event string, terminalPayload []byte, msg, mappedModel string, passthrough bool) error {
	if hit, _, _ := openai.DetectOpenAICyberPolicy(terminalPayload); hit || gatewayhttp.IsResponseCommitted(c) {
		return health.WrapOpenAIUpstreamWarningIfCyber(resp.StatusCode, terminalPayload, msg, p.ProtocolError(resp, c, msg))
	}
	if passthrough || event == "error" {
		failure := openai.ClassifyStreamFailure(terminalPayload, msg)
		if retry := p.nonStreamingTerminalFailure(c, resp, provider, passthrough, event, failure, mappedModel); retry != nil {
			return retry
		}
		return p.writeTerminalRejection(c, provider, resp, terminalPayload, msg, passthrough, failure)
	}
	evidence, decision := p.ApplyStreamFailurePolicy(
		ctx, provider, mappedModel, resp.Header, terminalPayload, msg,
	)
	policyStatus := evidence.Status
	if decision.ShouldReturnGenericError() {
		gatewayhttp.MarkResponseCommitted(c)
		writeOpenAIPassthroughErrorEnvelope(c, http.StatusInternalServerError, resp.Header, "Upstream gateway error")
		return fmt.Errorf("upstream compact response failed: status=%d (not in custom error codes)", policyStatus)
	}
	// A terminal inside HTTP 200 still permits provider recovery before response
	// commitment; pass health evidence so the next builder does not apply it again.
	if decision.ShouldFailover(health.ExecutionErrorPolicy(provider), policyStatus, evidence.ShouldFailover(false)) && !openai.IsOpenAIContextWindowError(msg, terminalPayload) {
		return p.NewStreamPolicyFailureWithModel(
			c, provider, false, strings.TrimSpace(resp.Header.Get("x-request-id")), resp.Header,
			terminalPayload, msg,
			&AppliedOpenAIResponseEffects{Failure: evidence, StatusCode: policyStatus, StopScheduling: decision.StopScheduling},
		)
	}
	return p.writeTerminalRejection(c, provider, resp, terminalPayload, msg, false, evidence)
}

// writeTerminalRejection retains upstream evidence independently of display
// rules. A committed Compact heartbeat keeps its original wire status.
func (p *OpenAIResponseOutput) writeTerminalRejection(c *gin.Context, provider *gatewayprovider.ExecutionProvider, resp *http.Response, terminalPayload []byte, msg string, passthrough bool, evidence openai.StreamFailure) error {
	policyStatus := evidence.Status
	p.RecordStreamError(c, provider, passthrough, resp.Header.Get("x-request-id"), "http_error", evidence)
	out, _ := resolveConvertedFailure(c, provider.Record.Platform, policyStatus, terminalPayload, msg, "upstream_error")
	gatewayhttp.MarkResponseCommitted(c)
	writeOpenAIPassthroughErrorEnvelope(c, out.Status, resp.Header, out.Message)
	return fmt.Errorf("upstream response failed: %d", policyStatus)
}

// NonStreamOptions binds buffered Responses reading and restoration to one
// HTTP attempt. The caller retains c and the configured services through
// reading and output, owns response-body closure, and may receive a terminal
// failover error before any final response is written.
func (p *OpenAIResponseOutput) NonStreamOptions(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider) openai.NonStreamOptions {
	options := openai.NonStreamOptions{
		OAuthProvider:       provider != nil && provider.Record.Type == capability.ProviderTypeOAuth,
		GrokCompact:         provider != nil && provider.View().IsGrok() && gatewayhttp.IsOpenAIResponsesCompactPath(c),
		PreserveContentType: p.Options.Configured && !p.Options.ResponseHeadersEnabled,
		ReadBody: func(reader io.Reader) ([]byte, error) {
			return gatewayhttp.ReadUpstreamResponseBody(reader, p.Options.ReadLimit, c, gatewayhttp.OpenAIResponseTooLarge)
		},
		ObserveTier: func(body []byte) { gatewayhttp.ObserveOpenAIServiceTierInContext(c, body, "response.completed") },
		ObserveSSE:  func(body string) { gatewayhttp.ObserveOpenAISSEBody(c, body) },
		ConvertCompact: func(body []byte) ([]byte, error) {
			encoded, losses, err := (grok.BodyCodec{NewID: uuid.NewString}).ConvertGrokResponseToOpenAICompact(body)
			if len(losses) > 0 {
				upstream.ObserveResponsesOperation(ctx, protocol.ProtocolResponsesCompact, capability.PlatformGrok, losses)
			}
			return encoded, err
		},
		RestoreClientTools: func(body []byte) ([]byte, error) { return gatewayhttp.RestoreGrokResponsesClientToolPayload(c, body) },
		RestoreOpenAITools: func(body []byte) ([]byte, error) { return gatewayhttp.RestoreOpenAIResponsesClientToolPayload(c, body) },
		RestoreNamespace:   func(body []byte) ([]byte, error) { return gatewayhttp.RestoreOpenAIResponsesNamespacePayload(c, body) },
		RestoreToolNames:   func(body []byte) []byte { return gatewayhttp.RestoreCodexToolNamesFromContext(c, body) },
		CorrectToolCalls:   p.Corrector.CorrectResponseBody,
		ResponseHeaders: func(output, input http.Header) {
			egressadapter.WriteFilteredHeaders(output, input, p.Headers)
			p.Turns.Relay(c, provider, input)
		},
		WriteCompactBridge: func(status int, body []byte) bool {
			return gatewayhttp.WriteOpenAICompactSSEBridge(c, status, body, gatewayhttp.MarkOpsStreamError)
		},
		ExtractError:    openai.ExtractOpenAISSEErrorMessage,
		CompactFallback: func(body []byte, message string) error { return NewOpenAICompactFailure(c, body, message) },
		FailedTerminal: func(resp *http.Response, event string, body []byte, message, model string) error {
			return p.failedResponseTerminal(ctx, c, provider, resp, event, body, message, model, false)
		},
		SupplementCompaction: func(body []byte, stream string) []byte {
			return responseprotocol.SupplementCompactionItemFromSSE(gatewayhttp.IsOpenAIResponsesCompactPath(c), body, stream)
		},
	}
	if provider != nil && provider.View().IsGrok() {
		// Restrict Grok's web_search_call item counter to Grok providers so
		// non-Grok Responses search items are never miscounted as Grok searches.
		options.CountJSONSearch = grok.CountGrokNativeSearchCallsFromJSONBytes
		options.CountSSESearch = grok.CountGrokNativeSearchCallsFromSSEBody
	}
	return options
}
