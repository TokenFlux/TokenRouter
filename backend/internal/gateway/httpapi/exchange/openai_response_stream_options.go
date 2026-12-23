package exchange

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	egressadapter "github.com/TokenFlux/TokenRouter/internal/egress/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/moderationflow"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/compat"
	gatewayhealth "github.com/TokenFlux/TokenRouter/internal/gateway/provider/health"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	responseprotocol "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_response_stream_options.go configures streaming Responses readers
// with staged headers and recovery callbacks.
// Native OpenAI streaming holds its first output while headers and failure
// events can still belong to a discarded attempt. Header preparation therefore
// returns a pending map for staged output and relays directly for other
// streams; the upstream reader selects when staged headers become eligible for
// commitment.
//
// Codex turn-state ownership follows that commitment, keeping another
// attempt's uncommitted state from being registered as delivered.
// Request-local model observations, heartbeat byte counts and Ops timestamps
// are bound separately from health and recovery callbacks. Grok selects its
// own idle timeout after the common configuration is read, while native OpenAI
// alone receives the first-semantic-output budget used by this reader.
// Reader-generated errors use the current HTTP writer directly, so their SSE
// frames remain outside upstream-output timing while retaining writer wrappers.

// StreamOptions binds one Responses stream to its request and selected
// provider. Callers retain c and the configured services until reading ends;
// native OpenAI enables first-output staging and its effort-based timeout,
// while Grok uses a platform idle policy.
//
// Header preparation distinguishes pending and direct output. Pending filtered
// headers include the turn-state value but defer ownership recording to
// the HTTP sink's header-application observer. Direct output also prepares a
// private header map. This lets the reader discard a staged attempt while keeping
// quota, model and timing observations associated with the request that
// eventually receives content.
func (p *OpenAIResponseOutput) StreamOptions(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider, reasoningEffort string) openai.StreamOptions {
	observer := gatewayhttp.UpstreamResponseModelObserverFromContext(c)
	if observer == nil {
		observer = gatewayhttp.BeginUpstreamResponseModelObservation(c)
	}
	options := p.sharedStreamOptions(ctx, c, provider, false)
	options.StageFirstOutput = options.NativeOpenAI
	options.CodexFailureTerminal = provider != nil && provider.View().IsOpenAIOAuthLike()
	options.GrokIdlePolicy = provider != nil && provider.Record.Platform == capability.PlatformGrok
	options.Observe = observer.ObserveOpenAI
	options.WriteLocalStreamError = func(frame []byte) (int, error) {
		return c.Writer.Write(frame)
	}
	options.IsCommitted = func() bool { return gatewayhttp.IsResponseCommitted(c) }
	options.MarkSafeFailover = func(err error) {
		// The reader has already established safe recovery after staged writes;
		// annotate its direct failover error so the outer loop can honor that decision.
		if failure, ok := err.(*failover.UpstreamFailoverError); ok {
			failure.SafeToFailoverAfterWrite = true
		}
	}
	options.ToolCorrector = p.Corrector
	options.RestoreClientTools = func(body []byte) ([]byte, error) { return gatewayhttp.RestoreGrokResponsesClientToolPayload(c, body) }
	options.StreamTimeout = func(model string) {
		if p.Observer != nil {
			p.Observer.Core.HandleStreamTimeout(ctx, gatewayprovider.ExecutionRecord(provider), model)
		}
	}
	options.IdleCooldown = func() {
		// An idle Grok stream requests a two-minute provider cooldown through
		// its health adapter before the outer execution loop chooses further recovery.
		p.GrokHealth.TempUnschedule(ctx, provider.View(), 2*time.Minute, "grok stream idle timeout")
	}
	options.IdleFailover = func(interval time.Duration) error { return gatewayhealth.GrokStreamIdleFailure(provider, interval) }
	options.FirstOutputError = func(start time.Time, model, effort string, timeout time.Duration, phase string, headers http.Header) error {
		return p.FirstOutputFailure(ctx, c, provider, start, model, effort, timeout, phase, headers)
	}
	if provider != nil && provider.View().IsGrok() {
		// Restrict Grok's web_search_call item counter to Grok providers so
		// DeepSeek or OpenAI Responses search items are never billed under Grok's rate.
		options.CountSearch = grok.CountGrokNativeSearchCallsInSSEDataDedup
	}
	if options.NativeOpenAI {
		options.FirstOutputTimeout = p.FirstOutputTimeout(reasoningEffort)
	}
	if p.Options.Configured && p.Options.StreamDataIntervalTimeout > 0 {
		// Reader timer configuration stores whole seconds.
		options.StreamInterval = time.Duration(p.Options.StreamDataIntervalTimeout) * time.Second
	}
	if options.GrokIdlePolicy {
		seconds := 0
		if p.Options.Configured {
			seconds = p.Options.StreamDataIntervalTimeout
		}
		// Grok resolves its own idle defaults after common configuration, giving
		// that platform's stream reader the timeout required by its idle-recovery policy.
		options.StreamInterval = grok.ResolveStreamIdleTimeout(seconds)
	}
	options.PrepareHeaders = func(headers http.Header, staged bool, output http.Header) http.Header {
		var pending http.Header
		// First-output staging keeps these headers separate from the live writer;
		// a discarded provider attempt must not publish its selected response metadata.
		if staged {
			if p.Headers != nil {
				pending = egressadapter.FilterHeaders(headers, p.Headers)
			} else if requestID := strings.TrimSpace(headers.Get("x-request-id")); requestID != "" {
				pending = http.Header{"X-Request-Id": {requestID}}
			}
		} else if p.Headers != nil {
			egressadapter.WriteFilteredHeaders(output, headers, p.Headers)
		}
		// Turn state follows the same pending/direct distinction as response headers,
		// and the HTTP sink records ownership only when those values can be applied.
		if staged {
			gatewayhttp.StageCodexTurnState(&pending, headers)
		} else {
			gatewayhttp.StageCodexTurnState(&output, headers)
		}
		return pending
	}
	return options
}

// sharedStreamOptions binds the same stream failure policy and model restoration
// for both readers. The path marker controls provider diagnostics only.
func (p *OpenAIResponseOutput) sharedStreamOptions(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider, passthrough bool) openai.StreamOptions {
	channel := "native_sse"
	if passthrough {
		channel = "passthrough_sse"
	}
	options := openai.StreamOptions{
		NativeOpenAI: provider != nil && provider.Record.Platform == capability.PlatformOpenAI,
		MaxLineSize:  gatewayhttp.OpenAIResponseDefaultMaxLineSize,
		Logf: func(format string, values ...any) {
			logging.LegacyPrintf("service.openai_gateway", format, values...)
		},
		WriteRejection: func(status int, kind, msg string) {
			gatewayhttp.MarkResponseCommitted(c)
			gatewayhttp.DefaultOpenAIErrorOutput().StreamError(c, status, kind, msg, gatewayhttp.CommittedSSE(c))
		},
		ClientOutputStarted: func(started bool) bool { return gatewayhttp.OpenAIStreamClientOutputStarted(c, started) },

		ClearDisconnect: func() {
			gatewayhealth.ClearProxyStreamDisconnect(p.ProxyCircuit, provider.View())
		},
		RecordDisconnect: func(err error, requestID string) {
			gatewayhealth.RecordProxyStreamDisconnect(p.ProxyCircuit, provider.View(), err, requestID)
		},
		CustomFailover: providerStreamFailover(provider),
		TerminalSideEffects: func(f openai.StreamFailure, headers http.Header, model string) {
			p.terminalEffects(c, provider, f, headers, model)
		},
		Failover: func(requestID string, body []byte, message string) error {
			return p.NewStreamPolicyFailure(c, provider, passthrough, requestID, nil, body, message)
		},
		FailoverWithModel: func(id string, f openai.StreamFailure, model string, headers http.Header) error {
			return p.recoverStreamFailure(c, provider, passthrough, id, f, model, headers)
		},
		RecordError: func(id string, f openai.StreamFailure) {
			p.RecordStreamError(c, provider, passthrough, id, "http_error", f)
		},
		CompactFallback: func(body []byte, message string) error { return NewOpenAICompactFailure(c, body, message) },
		ProjectFailure:  streamFailureProjection(c, provider),
		ErrorRule: func(f openai.StreamFailure) (int, string, string, bool) {
			return ApplyOpenAIStreamFailedErrorRule(c, provider.Record.Platform, f)
		},
		CapacitySuppressed: func(requestID, eventType string) {
			LogOpenAICapacityFailoverSuppressed(ctx, provider, channel, requestID, eventType)
		},
		MarkCyber: func(value openai.CyberObservation) {
			gatewayhttp.MarkOpsCyberPolicy(c, moderationflow.Mark{
				Code:           value.Code,
				Message:        value.Message,
				Body:           value.Body,
				UpstreamStatus: value.UpstreamStatus,
				UpstreamInTok:  value.UpstreamInTok,
				UpstreamOutTok: value.UpstreamOutTok,
			})
		},
		RestoreNamespace: func(body []byte) ([]byte, error) { return gatewayhttp.RestoreOpenAIResponsesNamespacePayload(c, body) },
		RestoreToolNames: func(body []byte, eventType string) []byte {
			return gatewayhttp.RestoreCodexToolNamesFromSSEContext(c, body, eventType)
		},
		EmptyCompleted: func(requestID string) error {
			return gatewayhttp.NewOpenAIResponsesEmptyCompletedFailoverError(c, ExecutionErrorProvider(provider), requestID)
		},

		BuildOpenAIResponseFailedSSE:        compat.BuildOpenAIResponseFailedSSE,
		WrapOpenAIUpstreamWarningIfCyber:    gatewayhealth.WrapOpenAIUpstreamWarningIfCyber,
		TruncateString:                      logredact.TruncateUTF8,
		OpenAIStreamEventIsTerminalWithType: responseprotocol.OpenAIStreamEventIsTerminalWithType,
	}
	if provider != nil {
		options.ProviderID = provider.Record.ID
	}
	if p.Options.Configured && p.Options.MaxLineSize > 0 {
		options.MaxLineSize = p.Options.MaxLineSize
	}
	return options
}
