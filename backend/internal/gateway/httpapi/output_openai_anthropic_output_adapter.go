package httpapi

import (
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	egressadapter "github.com/TokenFlux/TokenRouter/internal/egress/provider"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	forward "github.com/TokenFlux/TokenRouter/internal/gateway/provider/openaiforward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/bridge"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// output_openai_anthropic_output_adapter.go binds Anthropic response readers
// to HTTP headers, tool restoration and observations.
// Native Anthropic and converted OpenAI output share request-level header
// filtering and tool restoration. The option adapters supply synchronous HTTP
// callbacks while their platform readers own buffering, terminal detection and
// cancellation; selected provider observations remain tied to the retained
// execution target.

// AnthropicOptions binds conversion output to this HTTP request and supplied
// error writer. Line-size and header-filter callbacks read bound output
// settings when invoked; reverse-tool mapping reads current request state. The
// upstream converter receives clock and entropy functions and owns
// protocol conversion.
func (p *OpenAIResponseOutput) AnthropicOptions(c *gin.Context, writeError func(*gin.Context, int, string, string)) forward.AnthropicOutputOptions {
	return forward.AnthropicOutputOptions{
		Runtime: bridge.Runtime{Now: time.Now, ReadRandom: rand.Read},
		MaxLineSize: func() int {
			if p.Options.Configured && p.Options.MaxLineSize > 0 {
				return p.Options.MaxLineSize
			}
			return OpenAIResponseDefaultMaxLineSize
		},
		StreamInterval: p.TextStreamInterval,
		CopyHeaders: func(dst, src http.Header) {
			if p.Headers != nil {
				egressadapter.WriteFilteredHeaders(dst, src, p.Headers)
			}
		},
		ReverseTools: func(body []byte) []byte { return ReverseToolNamesIfPresent(c, body) },
		Error:        func(status int, kind, message string) { writeError(c, status, kind, message) },
		Warn:         func(msg string, fields ...zap.Field) { logging.L().Warn(msg, fields...) },
	}
}

// AnthropicDirectOptions binds native Anthropic reading to the selected
// provider and request. ProviderID is captured immediately, while observer
// callbacks inspect the retained provider at invocation. Bounded-body reads
// leave cleanup with their caller; interval callbacks interpret configured
// seconds, and header/tool callbacks use current bound output and request
// state.
func (p *OpenAIResponseOutput) AnthropicDirectOptions(c *gin.Context, provider *gatewayprovider.ExecutionProvider) forward.NativeAnthropicOptions {
	return forward.NativeAnthropicOptions{
		ProviderID: provider.Record.ID,
		UpdateWindow: func(ctx context.Context, h http.Header) {
			if p.Observer != nil {
				gatewayprovider.ObserveExecutionSessionWindow(ctx, p.Observer, provider, h)
			}
		},
		ReadBody: func(r io.Reader) ([]byte, error) {
			return ReadUpstreamResponseBody(r, p.Options.ReadLimit, c, AnthropicResponseTooLarge)
		},
		InvalidJSON: func(ctx context.Context, r *http.Response, body []byte, err error, model string) error {
			return gatewayprovider.NonJSONUpstreamFailure(ctx, p.Observer, r, provider, body, err, model)
		},
		ForceCache: requeststate.IsForceCacheBilling, ClassifyCache: anthropic.ClassifyResponseInputAsCacheRead,
		CopyHeaders:  func(dst, src http.Header) { WriteAnthropicPassthroughHeaders(dst, src, p.Headers) },
		ReverseTools: func(body []byte) []byte { return ReverseToolNamesIfPresent(c, body) },
		MaxLineSize: func() int {
			if p.Options.Configured && p.Options.MaxLineSize > 0 {
				return p.Options.MaxLineSize
			}
			return OpenAIResponseDefaultMaxLineSize
		},
		StreamInterval: p.TextStreamInterval,
		ExtractData:    anthropic.ExtractSSEDataLine, IsTerminal: anthropic.StreamEventIsTerminal,
		Log: func(format string, args ...any) { logging.LegacyPrintf("service.gateway", format, args...) },
		HandleTimeout: func(ctx context.Context, model string) {
			if p.Observer != nil {
				p.Observer.Core.HandleStreamTimeout(ctx, gatewayprovider.ExecutionRecord(provider), model)
			}
		},
	}
}

// ConvertedAnthropicOptions binds merged IR Anthropic readers
// (ReadConvertedAnthropicStreaming and ReadConvertedAnthropicBuffered) to
// single-pass stream failure classification, OAuth tool-name restoration, and
// untimed terminal SSE error writers on one HTTP attempt. Callers keep c,
// provider, and resp alive until reading completes and close resp.Body afterward.
func (p *OpenAIResponseOutput) ConvertedAnthropicOptions(
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	resp *http.Response,
	source protocol.ProtocolID,
	originalModel, _, upstreamModel string,
	_ int,
) forward.ConvertedAnthropicOutputOptions {
	requestID := ""
	if resp != nil {
		requestID = resp.Header.Get("x-request-id")
		if requestID == "" {
			requestID = resp.Header.Get("request-id")
		}
	}

	defaultErrType := "upstream_error"
	if source == protocol.ProtocolAnthropicMessages {
		defaultErrType = "api_error"
	}

	writeLocalTerminal := func(status int, errType, code, message string) {
		switch {
		case source == protocol.ProtocolAnthropicMessages:
			DefaultOpenAIErrorOutput().WriteAnthropicStreamingError(c, status, errType, message, true)
		case source == protocol.ProtocolOpenAIResponses || InboundIsResponses(c):
			if WriteResponsesFailedSSE(c, errType, code, message, ErrorRequestID(c), firstNonBlankModel(originalModel, ErrorRequestModel(c))) {
				return
			}
			DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, status, errType, code, message, true, false)
		default:
			DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, status, errType, code, message, true, false)
		}
	}

	writeUnstarted := func(status int, errType, code, message string) {
		if CommittedSSE(c) {
			writeLocalTerminal(status, errType, code, message)
			return
		}
		MarkResponseCommitted(c)
		if source == protocol.ProtocolAnthropicMessages {
			WriteForwardAnthropicError(c, status, errType, message)
			return
		}
		DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, status, errType, code, message, false, false)
	}

	maxFrameBytes := OpenAIResponseDefaultMaxLineSize
	if p != nil && p.Options.Configured && p.Options.MaxLineSize > 0 {
		maxFrameBytes = p.Options.MaxLineSize
	}

	var providerID int64
	if provider != nil {
		providerID = provider.Record.ID
	}

	opts := forward.ConvertedAnthropicOutputOptions{
		ProviderID:       providerID,
		MaxFrameBytes:    maxFrameBytes,
		DefaultErrorType: defaultErrType,
		StreamInterval:   p.TextStreamInterval,
		UpdateWindow: func(ctx context.Context, h http.Header) {
			if p.Observer != nil {
				gatewayprovider.ObserveExecutionSessionWindow(ctx, p.Observer, provider, h)
			}
		},
		CopyHeaders: func(dst, src http.Header) {
			if p.Headers != nil {
				egressadapter.WriteFilteredHeaders(dst, src, p.Headers)
			}
		},
		RestoreToolNames:        func(body []byte) []byte { return ReverseToolNamesIfPresent(c, body) },
		CommittedSSE:            func() bool { return CommittedSSE(c) },
		WriteError:              writeUnstarted,
		WriteLocalTerminalError: writeLocalTerminal,
		WriteRawTerminalSSE:     func(data []byte) bool { return emitLocalTerminalSSE(c, data) },
		StreamFailure: func(_ context.Context, body []byte, message string, started bool) forward.ConvertedAnthropicFailure {
			classified := p.convertedStreamFailure(c, provider, resp, source, requestID, upstreamModel, body, message, started, false)
			return forward.ConvertedAnthropicFailure{
				Failover: classified.Failover,
				Status:   classified.Status,
				Type:     classified.Type,
				Code:     classified.Code,
				Message:  classified.Message,
			}
		},
		PreOutputReadFailure: func(err error) error {
			return NewOpenAIRawTruncationFailure(c, provider, requestID, err)
		},
		Warn: func(msg string, fields ...zap.Field) { logging.L().Warn(msg, fields...) },
	}
	if p.Observer != nil && provider != nil {
		opts.HandleTimeout = func(ctx context.Context, model string) {
			p.Observer.Core.HandleStreamTimeout(ctx, gatewayprovider.ExecutionRecord(provider), model)
		}
	}
	return opts
}
