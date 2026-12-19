package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/internal/delivery"
)

// response_converted.go reads Anthropic Messages SSE streams (including
// Vertex and EventStream-bridged Bedrock responses) through convert.Exchange for
// any client protocol while preserving native billing usage and failover windows.
// OutputContext.NextEvent marks every non-empty payload write as CommitForRetry,
// so flushing a non-semantic leading frame such as response.created or an
// initial assistant role chunk immediately would close provider failover before
// upstream content blocks arrive.
//
// ReadConvertedStreaming stages non-semantic client frames in memory
// until the first Semantic==true frame or a clean terminal event arrives,
// evaluates provider health at most once per upstream error frame through
// StreamFailure, and keeps draining upstream usage after downstream disconnects.
// Response headers stay deferred via NewDeferredOutputContext, and committed
// HTTP 200 SSE streams receive untimed terminal client error frames on failure.

// ConvertedFailure aliases delivery.Failure so gateway callers keep their
// existing type name while sharing one failure contract across upstreams.
type ConvertedFailure = delivery.Failure

// ConvertedOutputOptions binds header copying, tool restoration,
// single-pass failure classification, and untimed terminal SSE writers to one
// converted Messages response attempt.
type ConvertedOutputOptions struct {
	ProviderID       int64  // selected provider identifier for diagnostics
	MaxFrameBytes    int    // per-frame SSE accumulation byte limit; <=0 uses default
	DefaultErrorType string // fallback client error type when classification omits one

	StreamInterval   func() time.Duration                // upstream idle interval getter; <=0 disables timeout
	UpdateWindow     func(context.Context, http.Header)  // optional passive session-window header observer
	CopyHeaders      func(http.Header, http.Header)      // copies approved upstream headers onto pending output
	RestoreToolNames func([]byte) []byte                 // restores OAuth-rewritten tool names before IR decoding
	Observe          func(protocolanthropic.Observation) // optional pre-conversion raw event observer
	CommittedSSE     func() bool                         // reports whether HTTP 200 SSE headers are already committed

	// WriteError writes an uncommitted HTTP JSON error or promotes to an untimed
	// terminal SSE error when header-wait heartbeats already committed 200 SSE.
	WriteError func(status int, errType, code, message string)
	// WriteLocalTerminalError writes an untimed client-protocol terminal SSE error
	// (including synthetic response.failed for Responses clients) onto an active stream.
	WriteLocalTerminalError func(status int, errType, code, message string)
	// WriteRawTerminalSSE delivers pre-encoded terminal SSE frame bytes through
	// the gateway's untimed terminal barrier and reports whether delivery ran.
	WriteRawTerminalSSE func(data []byte) bool

	// StreamFailure classifies an upstream Anthropic SSE error frame and evaluates
	// provider health policy at most once for that error event.
	StreamFailure func(ctx context.Context, payload []byte, message string, clientOutputStarted bool) ConvertedFailure
	// PreOutputReadFailure optionally converts a pre-semantic transport or
	// truncation error into an UpstreamFailoverError for outer provider switching.
	PreOutputReadFailure func(err error) error
	// HandleTimeout records provider stream-timeout health when an upstream stream
	// exceeds StreamInterval while the downstream client remains connected.
	HandleTimeout func(ctx context.Context, model string)
	// Warn writes structured non-fatal reader diagnostics when non-nil; a nil
	// callback falls back to logging.L().Warn so reader anomalies remain visible.
	Warn func(msg string, fields ...zap.Field)
}

// anthropicAttemptMeta retains static attempt identity and optional
// server-side tool counters (not represented on ir.Usage) for one conversion.
type anthropicAttemptMeta struct {
	identity      upstream.AttemptResult // static attempt metadata copied into built results
	startTime     time.Time              // attempt start timestamp for Duration
	fallbackModel string                 // raw model captured only when a message_start frame failed Decode
	serverTools   protocol.ServerToolUse // server_tool_use counters excluded from ir.Usage
}

// ReadConvertedBuffered folds an upstream Anthropic Messages SSE
// stream (or EventStream-bridged Bedrock stream) through exchange.Buffer into a
// single client-protocol JSON body while accumulating native billing usage and
// raw pre-conversion model observations.
//
// Upstream SSE error events run through StreamFailure once before any JSON
// bytes are written, returning Failover directly when eligible. Idle timeouts
// close resp.Body early to unblock blocked reads, while normal exits leave
// resp.Body closure to the caller.
func ReadConvertedBuffered(
	ctx context.Context,
	resp *http.Response,
	c *upstream.OutputContext,
	exchange *convert.Exchange,
	options ConvertedOutputOptions,
	originalModel, upstreamModel string,
	startTime time.Time,
) (result *upstream.AttemptResult, err error) {
	if resp == nil || resp.Body == nil {
		return nil, errors.New("upstream response body is nil")
	}
	if exchange == nil {
		return nil, errors.New("conversion exchange is nil")
	}
	if ctx == nil {
		if resp.Request != nil {
			ctx = resp.Request.Context()
		} else {
			ctx = context.Background()
		}
	}

	if options.UpdateWindow != nil {
		options.UpdateWindow(ctx, resp.Header)
	}

	requestID := anthropicResponseRequestID(resp.Header)
	errTypeDefault := defaultAnthropicConvertedErrorType(options.DefaultErrorType, exchange.Info())
	meta := newAnthropicAttemptMeta(resp, requestID, originalModel, upstreamModel, startTime, false)
	buf := exchange.Buffer()
	defer func() {
		snap := upstream.FinalizeExchangeConversion(ctx, exchange)
		if result != nil {
			result.ProtocolConversion = snap
		}
	}()
	defer func() {
		if err != nil {
			// Commit accumulated sealer losses onto exchange before
			// FinalizeExchangeConversion snapshots cumulative LossCounts.
			_, _ = buf.Close(err)
		}
	}()

	sawStop := false
	var immediateErr error
	var immediateFailover bool

	processFrame := func(frame sse.Frame) bool {
		trimmed := bytes.TrimSpace(frame.Data)
		if len(trimmed) > 0 && options.Observe != nil {
			options.Observe(protocolanthropic.ObserveEvent(string(trimmed)))
		}

		isErr, errType, errMsg := parseAnthropicErrorFrame(frame.Event, trimmed)
		if !isErr && isAnthropicIgnorableFrame(frame.Event, trimmed) {
			return false
		}

		restoredPayload := trimmed
		if options.RestoreToolNames != nil && len(restoredPayload) > 0 {
			restoredPayload = options.RestoreToolNames(restoredPayload)
		}

		if isErr {
			msg := errMsg
			if msg == "" {
				msg = strings.TrimSpace(upstream.ExtractErrorMessage(restoredPayload))
			}
			if msg == "" {
				msg = "Upstream stream error"
			}
			failure := classifyConvertedAnthropicStreamFailure(ctx, options, errTypeDefault, restoredPayload, errType, msg, false)
			if failure.Failover != nil {
				immediateErr = failure.Failover
				immediateFailover = true
				return true
			}
			writeConvertedAnthropicUnstartedError(c, options, failure.Status, failure.Type, failure.Code, failure.Message)
			immediateErr = fmt.Errorf("upstream stream error: %s", failure.Message)
			return true
		}

		if writeErr := buf.Write(sse.Frame{Event: frame.Event, Data: restoredPayload}); writeErr != nil {
			meta.observeFallbackModel(trimmed)
			warnConvertedAnthropic(options.Warn, "converted anthropic buffered: failed to fold event",
				zap.Error(writeErr),
				zap.String("request_id", requestID),
				zap.String("event_type", strings.TrimSpace(frame.Event)),
			)
			return false
		}
		meta.observeServerToolUse(frame.Event, restoredPayload)
		if !sawStop && anthropicFrameHasStop(buf.Summary(), restoredPayload) {
			sawStop = true
		}
		return false
	}

	scanErr := delivery.ScanSSEFrames(resp.Body, options.MaxFrameBytes, readAnthropicStreamInterval(options.StreamInterval), processFrame)
	if immediateErr != nil {
		if immediateFailover {
			return nil, immediateErr
		}
		return meta.partialResult(buf.Summary()), immediateErr
	}

	if errors.Is(scanErr, delivery.ErrStreamIdle) {
		if options.HandleTimeout != nil {
			options.HandleTimeout(ctx, upstreamModel)
		}
		warnConvertedAnthropic(options.Warn, "converted anthropic buffered: data interval timeout",
			zap.String("request_id", requestID),
			zap.Duration("interval", readAnthropicStreamInterval(options.StreamInterval)),
		)
		writeConvertedAnthropicUnstartedError(c, options, http.StatusBadGateway, errTypeDefault, "server_error", "Upstream stream data interval timeout")
		return meta.partialResult(buf.Summary()), scanErr
	}

	summary := buf.Summary()
	if scanErr != nil {
		if !errors.Is(scanErr, context.Canceled) && !errors.Is(scanErr, context.DeadlineExceeded) {
			warnConvertedAnthropic(options.Warn, "converted anthropic buffered: read error",
				zap.Error(scanErr),
				zap.String("request_id", requestID),
			)
		}
		// Retain a completed reply when stop_reason already arrived before a trailing
		// transport error, unless a frame exceeded the configured size cap.
		if !summary.Started || !sawStop || errors.Is(scanErr, sse.ErrFrameTooLarge) {
			if !errors.Is(scanErr, context.Canceled) && !errors.Is(scanErr, context.DeadlineExceeded) && options.PreOutputReadFailure != nil {
				if foErr := options.PreOutputReadFailure(scanErr); foErr != nil {
					return nil, foErr
				}
			}
			writeConvertedAnthropicUnstartedError(c, options, http.StatusBadGateway, errTypeDefault, "upstream_stream_error", "Upstream stream could not be read completely")
			return meta.partialResult(summary), scanErr
		}
	}

	if !summary.Started {
		if options.PreOutputReadFailure != nil {
			emptyErr := errors.New("upstream stream ended without response")
			if foErr := options.PreOutputReadFailure(emptyErr); foErr != nil {
				return nil, foErr
			}
		}
		writeConvertedAnthropicUnstartedError(c, options, http.StatusBadGateway, errTypeDefault, "server_error", "Upstream stream ended without a response")
		return nil, errors.New("upstream stream ended without response")
	}

	clientJSON, closeErr := buf.Close(nil)
	logAnthropicExchangeLossesDebug(exchange, requestID)
	if closeErr != nil {
		if scanErr == nil && options.PreOutputReadFailure != nil {
			if foErr := options.PreOutputReadFailure(closeErr); foErr != nil {
				return nil, foErr
			}
		}
		writeConvertedAnthropicUnstartedError(c, options, http.StatusBadGateway, errTypeDefault, "upstream_stream_error", "Upstream stream could not be read completely")
		partial := meta.partialResult(buf.Summary())
		if scanErr != nil {
			return partial, scanErr
		}
		return partial, closeErr
	}

	if c != nil && c.Writer != nil {
		if options.CopyHeaders != nil {
			options.CopyHeaders(c.Writer.Header(), resp.Header)
		}
		// Override copied upstream text/event-stream headers so downstream buffered
		// clients parse the reconstructed Responses or Chat payload as unary JSON.
		c.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
		c.Data(http.StatusOK, "application/json; charset=utf-8", clientJSON)
	}

	return meta.result(buf.Summary(), false), scanErr
}

// ReadConvertedStreaming converts an upstream Anthropic Messages SSE
// stream (or EventStream-bridged Bedrock stream) into client-protocol SSE frames
// via exchange.Stream while preserving leading-frame failover staging, deferred
// header commitment, and native billing usage collection.
//
// Leading non-semantic client frames stay buffered until the first Semantic==true
// frame or clean terminal arrives, letting pre-semantic upstream error frames
// switch providers without interleaving partial streams. After client write
// failures, upstream reading continues until completion or StreamInterval so
// trailing message_delta usage counters still reach billing.
func ReadConvertedStreaming(
	ctx context.Context,
	resp *http.Response,
	c *upstream.OutputContext,
	exchange *convert.Exchange,
	options ConvertedOutputOptions,
	originalModel, upstreamModel string,
	startTime time.Time,
) (result *upstream.AttemptResult, err error) {
	if resp == nil || resp.Body == nil {
		return nil, errors.New("upstream response body is nil")
	}
	if exchange == nil {
		return nil, errors.New("conversion exchange is nil")
	}
	if ctx == nil {
		if resp.Request != nil {
			ctx = resp.Request.Context()
		} else {
			ctx = context.Background()
		}
	}

	if options.UpdateWindow != nil {
		options.UpdateWindow(ctx, resp.Header)
	}

	requestID := anthropicResponseRequestID(resp.Header)
	errTypeDefault := defaultAnthropicConvertedErrorType(options.DefaultErrorType, exchange.Info())
	meta := newAnthropicAttemptMeta(resp, requestID, originalModel, upstreamModel, startTime, true)
	stream := exchange.Stream()
	var scanErr error
	defer func() {
		snap := upstream.FinalizeExchangeConversion(ctx, exchange)
		if result != nil {
			result.ProtocolConversion = snap
		}
	}()
	defer func() {
		// Close any still-open stream before FinalizeExchangeConversion runs so
		// post-disconnect read or idle failures that return a nil error still
		// commit observed response losses onto exchange; closed streams are a no-op.
		closeCause := err
		if closeCause == nil {
			closeCause = scanErr
		}
		if closeCause == nil {
			closeCause = context.Canceled
		}
		_, _ = stream.Close(closeCause)
	}()

	d := delivery.New(c, exchange, stream, delivery.Options{
		DefaultErrorType:     errTypeDefault,
		CheckWriterUnwritten: true,
		PrepareHeaders: func() {
			var copyFn func(http.Header)
			if options.CopyHeaders != nil {
				copyFn = func(dst http.Header) { options.CopyHeaders(dst, resp.Header) }
			}
			delivery.WriteStandardSSEHeaders(c, requestID, true, copyFn)
		},
		CommittedSSE:            options.CommittedSSE,
		WriteError:              options.WriteError,
		WriteLocalTerminalError: options.WriteLocalTerminalError,
		WriteRawTerminalSSE:     delivery.WrapRawTerminalSSE(options.WriteRawTerminalSSE),
		ShouldRelease: func(f sse.Frame, hasSemantic bool) bool {
			return hasSemantic || (f.Terminal && stream.Summary().Err == nil)
		},
		OnDisconnect: func(writeErr error) {
			logging.L().Debug("converted anthropic stream: client disconnected, continuing to drain upstream for billing",
				zap.Error(writeErr),
				zap.String("request_id", requestID),
				zap.Int64("provider_id", options.ProviderID),
			)
		},
		OnLosses: newAnthropicLossLogger(requestID),
	})

	var streamFailoverErr error
	var streamNonFailoverErr error
	sawStop := false

	processFrame := func(frame sse.Frame) bool {
		trimmed := bytes.TrimSpace(frame.Data)
		if len(trimmed) > 0 && options.Observe != nil {
			options.Observe(protocolanthropic.ObserveEvent(string(trimmed)))
		}

		isErr, errType, errMsg := parseAnthropicErrorFrame(frame.Event, trimmed)
		if !isErr && isAnthropicIgnorableFrame(frame.Event, trimmed) {
			return false
		}

		restoredPayload := trimmed
		if options.RestoreToolNames != nil && len(restoredPayload) > 0 {
			restoredPayload = options.RestoreToolNames(restoredPayload)
		}

		if isErr {
			if d.Disconnected() {
				// End post-disconnect usage draining quietly without attributing an
				// upstream error penalty after the downstream client already left.
				return true
			}
			msg := errMsg
			if msg == "" {
				msg = strings.TrimSpace(upstream.ExtractErrorMessage(restoredPayload))
			}
			if msg == "" {
				msg = "Upstream stream error"
			}
			failure := classifyConvertedAnthropicStreamFailure(ctx, options, errTypeDefault, restoredPayload, errType, msg, d.IsContentWritten())
			if failure.Failover != nil {
				d.DiscardStaged()
				streamFailoverErr = failure.Failover
				return true
			}
			d.DeliverFailure(failure.Status, failure.Type, failure.Code, failure.Message)
			streamNonFailoverErr = fmt.Errorf("upstream stream error: %s", failure.Message)
			return true
		}

		clientFrames, convErr := stream.Write(sse.Frame{Event: frame.Event, Data: restoredPayload})
		if convErr != nil {
			meta.observeFallbackModel(trimmed)
			warnConvertedAnthropic(options.Warn, "converted anthropic stream: failed to decode event",
				zap.Error(convErr),
				zap.String("request_id", requestID),
				zap.String("event_type", strings.TrimSpace(frame.Event)),
			)
			return false
		}
		meta.observeServerToolUse(frame.Event, restoredPayload)
		if !sawStop && anthropicFrameHasStop(stream.Summary(), restoredPayload) {
			sawStop = true
		}
		d.StageOrWrite(clientFrames)
		return false
	}

	scanErr = delivery.ScanSSEFrames(resp.Body, options.MaxFrameBytes, readAnthropicStreamInterval(options.StreamInterval), processFrame)

	if streamFailoverErr != nil {
		return nil, streamFailoverErr
	}
	if streamNonFailoverErr != nil {
		return meta.result(stream.Summary(), d.Disconnected()), streamNonFailoverErr
	}

	if errors.Is(scanErr, delivery.ErrStreamIdle) {
		if d.Disconnected() {
			return meta.result(stream.Summary(), true), nil
		}
		if options.HandleTimeout != nil {
			options.HandleTimeout(ctx, upstreamModel)
		}
		warnConvertedAnthropic(options.Warn, "converted anthropic stream: data interval timeout",
			zap.String("request_id", requestID),
			zap.Duration("interval", readAnthropicStreamInterval(options.StreamInterval)),
		)
		if !d.IsContentWritten() && options.PreOutputReadFailure != nil {
			if foErr := options.PreOutputReadFailure(scanErr); foErr != nil {
				return nil, foErr
			}
		}
		d.DeliverFailure(http.StatusBadGateway, errTypeDefault, "upstream_stream_error", "Upstream stream data interval timeout")
		return meta.result(stream.Summary(), d.Disconnected()), scanErr
	}

	if scanErr != nil {
		if d.Disconnected() {
			// A transport read error during post-disconnect usage draining finishes
			// with already accumulated tokens rather than reporting an upstream error.
			return meta.result(stream.Summary(), true), nil
		}
		if !errors.Is(scanErr, context.Canceled) && !errors.Is(scanErr, context.DeadlineExceeded) {
			warnConvertedAnthropic(options.Warn, "converted anthropic stream: read error",
				zap.Error(scanErr),
				zap.String("request_id", requestID),
			)
		}
		summary := stream.Summary()
		// Retain a completed or stop_reason-finalized reply when a trailing socket
		// error arrives before EOF, unless a frame exceeded the configured size cap.
		if !summary.Started || !sawStop || errors.Is(scanErr, sse.ErrFrameTooLarge) {
			if errors.Is(scanErr, context.Canceled) || errors.Is(scanErr, context.DeadlineExceeded) {
				d.DeliverInterruption(scanErr, http.StatusBadGateway, "upstream_stream_error", "Stream interrupted before completion", true)
				return meta.result(stream.Summary(), d.Disconnected()), scanErr
			}
			if !d.IsContentWritten() && !errors.Is(scanErr, sse.ErrFrameTooLarge) && options.PreOutputReadFailure != nil {
				if foErr := options.PreOutputReadFailure(scanErr); foErr != nil {
					return nil, foErr
				}
			}
			d.DeliverFailure(http.StatusBadGateway, errTypeDefault, "upstream_stream_error", "Upstream stream could not be read completely")
			return meta.result(stream.Summary(), d.Disconnected()), scanErr
		}
	}

	closingFrames, closeErr := stream.Close(nil)
	d.LogLosses()
	if closeErr != nil {
		warnConvertedAnthropic(options.Warn, "converted anthropic stream: close error",
			zap.Error(closeErr),
			zap.String("request_id", requestID),
		)
	}
	summary := stream.Summary()
	if sumErr := summary.Err; sumErr != nil {
		if d.Disconnected() {
			return meta.result(summary, true), nil
		}
		truncErr := fmt.Errorf("upstream stream incomplete: %s", sumErr.Message)
		if !d.IsContentWritten() && options.PreOutputReadFailure != nil {
			if foErr := options.PreOutputReadFailure(truncErr); foErr != nil {
				return nil, foErr
			}
		}
		d.DeliverDecoderError(closingFrames, sumErr)
		return meta.result(summary, d.Disconnected()), truncErr
	}

	if !d.Disconnected() {
		d.AppendStagedOrWrite(closingFrames)
		if !d.Started() {
			if d.FlushStaged() {
				d.FlushWriter()
			}
		} else if len(closingFrames) > 0 {
			d.FlushWriter()
		}
	}

	if d.Disconnected() {
		return meta.result(summary, true), nil
	}
	return meta.result(summary, false), scanErr
}

// newAnthropicAttemptMeta initializes static attempt identity for one converted
// Messages response attempt.
func newAnthropicAttemptMeta(
	resp *http.Response,
	requestID string,
	originalModel, upstreamModel string,
	startTime time.Time,
	stream bool,
) *anthropicAttemptMeta {
	var headers http.Header
	if resp != nil {
		headers = resp.Header
	}
	return &anthropicAttemptMeta{
		identity: upstream.AttemptResult{
			RequestID:       requestID,
			UpstreamHeaders: headers,
			Model:           originalModel,
			UpstreamModel:   upstreamModel,
			Stream:          stream,
		},
		startTime: startTime,
	}
}

// observeFallbackModel captures a raw model string only when Decode failed on a
// frame before EventResponseStart populated Summary.Model.
func (m *anthropicAttemptMeta) observeFallbackModel(payload []byte) {
	if m.fallbackModel != "" || !bytes.Contains(payload, []byte(`"model"`)) {
		return
	}
	if model := protocol.NormalizeResponseModel(protocol.ResponseModelString(payload, "message.model", "model")); model != "" {
		m.fallbackModel = model
	}
}

// observeServerToolUse extracts server_tool_use counts excluded from ir.Usage
// only when the literal marker appears on a successfully decoded frame.
func (m *anthropicAttemptMeta) observeServerToolUse(eventHeader string, payload []byte) {
	if !bytes.Contains(payload, []byte(`"server_tool_use"`)) {
		return
	}
	var event protocolanthropic.AnthropicStreamEvent
	if json.Unmarshal(payload, &event) != nil {
		return
	}
	if event.Type == "" {
		event.Type = strings.TrimSpace(eventHeader)
	}
	tmp := protocol.TokenUsage{ServerToolUse: m.serverTools}
	if protocolanthropic.NormalizeStreamUsage(payload, &event, &tmp) == protocol.UsageValid {
		m.serverTools = tmp.ServerToolUse
	}
}

// result projects summary into a detached AttemptResult using Summary.Usage,
// Summary.UsageState, and Summary.Model without re-parsing ordinary SSE frames.
func (m *anthropicAttemptMeta) result(summary convert.Summary, clientDisconnect bool) *upstream.AttemptResult {
	out := m.identity
	out.Usage = summary.Usage.ToTokenUsage()
	out.Usage.ServerToolUse = m.serverTools
	out.UsageState = summary.UsageState
	out.HasUsage = summary.UsageState == protocol.UsageValid
	if model := protocol.NormalizeResponseModel(summary.Model); model != "" {
		out.UpstreamResponseModel = model
	} else {
		out.UpstreamResponseModel = m.fallbackModel
	}
	out.Duration = time.Since(m.startTime)
	out.ClientDisconnect = clientDisconnect
	return &out
}

// partialResult retains explicitly reported zero counts or a raw upstream model
// declaration observed prior to buffered failure. Absent observations return nil.
func (m *anthropicAttemptMeta) partialResult(summary convert.Summary) *upstream.AttemptResult {
	out := m.result(summary, false)
	if out.UsageState != protocol.UsageValid && out.Usage == (protocol.TokenUsage{}) && out.UpstreamResponseModel == "" {
		return nil
	}
	return out
}

// isAnthropicIgnorableFrame reports whether a non-error SSE frame is empty, a
// ping header/payload, or a gateway heartbeat event.
func isAnthropicIgnorableFrame(eventHeader string, trimmed []byte) bool {
	if len(trimmed) == 0 {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(eventHeader), "ping") {
		return true
	}
	if upstream.IsSSEHeartbeatEvent(eventHeader, string(trimmed)) {
		return true
	}
	return bytes.Contains(trimmed, []byte(`"ping"`)) && bytes.Contains(trimmed, []byte(`"type"`)) && isAnthropicPingPayload(trimmed)
}

// isAnthropicPingPayload confirms a top-level "type":"ping" JSON envelope.
func isAnthropicPingPayload(trimmed []byte) bool {
	var env struct {
		Type string `json:"type"`
	}
	return jsonv2.Unmarshal(trimmed, &env, jsontext.AllowInvalidUTF8(true)) == nil && strings.TrimSpace(env.Type) == "ping"
}

// parseAnthropicErrorFrame detects an Anthropic SSE error frame and extracts
// its trimmed nested error.type and error.message. Frames lacking both an
// "error" event header and the literal "error" token skip JSON decoding.
func parseAnthropicErrorFrame(eventHeader string, trimmed []byte) (bool, string, string) {
	headerIsErr := strings.EqualFold(strings.TrimSpace(eventHeader), "error")
	if !headerIsErr && !bytes.Contains(trimmed, []byte(`"error"`)) {
		return false, "", ""
	}
	var env struct {
		Type  string `json:"type"`
		Error *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if len(trimmed) > 0 && trimmed[0] == '{' {
		_ = jsonv2.Unmarshal(trimmed, &env, jsontext.AllowInvalidUTF8(true))
	}
	evType := strings.TrimSpace(env.Type)
	if evType == "" {
		evType = strings.TrimSpace(eventHeader)
	}
	if evType != "error" {
		return false, "", ""
	}
	if env.Error != nil {
		return true, strings.TrimSpace(env.Error.Type), strings.TrimSpace(env.Error.Message)
	}
	return true, "", ""
}

// anthropicFrameHasStop reports whether summary already terminated cleanly or a
// message_delta payload carries a non-empty delta.stop_reason string.
func anthropicFrameHasStop(summary convert.Summary, payload []byte) bool {
	if summary.Terminated && summary.Err == nil {
		return true
	}
	if !bytes.Contains(payload, []byte(`"stop_reason"`)) {
		return false
	}
	var env struct {
		Delta *struct {
			StopReason *string `json:"stop_reason"`
		} `json:"delta"`
	}
	if jsonv2.Unmarshal(payload, &env, jsontext.AllowInvalidUTF8(true)) != nil {
		return false
	}
	return env.Delta != nil && env.Delta.StopReason != nil && strings.TrimSpace(*env.Delta.StopReason) != ""
}

// classifyConvertedAnthropicStreamFailure delegates to options.StreamFailure
// when present and fills non-positive status, empty type, or empty message
// defaults on non-failover results. Absent callbacks return HTTP 502 with
// rawErrType or defaultErrType so unit callers still emit structured errors.
func classifyConvertedAnthropicStreamFailure(
	ctx context.Context,
	options ConvertedOutputOptions,
	defaultErrType string,
	payload []byte,
	rawErrType, message string,
	clientOutputStarted bool,
) ConvertedFailure {
	if options.StreamFailure != nil {
		return options.StreamFailure(ctx, payload, message, clientOutputStarted).
			Normalize(http.StatusBadGateway, defaultErrType, message)
	}
	errType := strings.TrimSpace(rawErrType)
	if errType == "" {
		errType = defaultErrType
	}
	return ConvertedFailure{
		Status:  http.StatusBadGateway,
		Type:    errType,
		Code:    strings.TrimSpace(rawErrType),
		Message: message,
	}
}

// writeConvertedAnthropicUnstartedError writes a client error before semantic
// content starts, promoting to WriteLocalTerminalError when CommittedSSE is
// true, and otherwise delegating to delivery.WriteUnstartedError.
func writeConvertedAnthropicUnstartedError(
	c *upstream.OutputContext,
	options ConvertedOutputOptions,
	status int,
	errType, errCode, errMsg string,
) {
	if options.CommittedSSE != nil && options.CommittedSSE() && options.WriteLocalTerminalError != nil {
		options.WriteLocalTerminalError(status, errType, errCode, errMsg)
		return
	}
	delivery.WriteUnstartedError(c, options.WriteError, status, errType, errCode, errMsg, true)
}

// anthropicResponseRequestID returns trimmed x-request-id from headers or falls
// back to Bedrock's x-amzn-requestid correlation header when x-request-id is
// absent. Nil header maps return an empty string.
func anthropicResponseRequestID(headers http.Header) string {
	if headers == nil {
		return ""
	}
	if id := strings.TrimSpace(headers.Get("x-request-id")); id != "" {
		return id
	}
	return strings.TrimSpace(headers.Get("x-amzn-requestid"))
}

// readAnthropicStreamInterval invokes fn when non-nil and returns positive idle
// timeout durations for SSE frame polling. Nil callbacks or non-positive
// durations return zero so scanAnthropicSSEFrames runs synchronously without timers.
func readAnthropicStreamInterval(fn func() time.Duration) time.Duration {
	if fn == nil {
		return 0
	}
	if d := fn(); d > 0 {
		return d
	}
	return 0
}

// defaultAnthropicConvertedErrorType returns trimmed configured when non-empty
// for client error envelopes. Blank or whitespace-only configuration defaults
// to "server_error" across OpenAI Responses and Chat Completions client protocols.
func defaultAnthropicConvertedErrorType(configured string, _ convert.RequestInfo) string {
	if trimmed := strings.TrimSpace(configured); trimmed != "" {
		return trimmed
	}
	return "server_error"
}

// warnConvertedAnthropic routes structured reader warnings to customWarn when
// provided by caller options. Nil callbacks fall back to logging.L().Warn so
// unexpected stream anomalies still surface in gateway logs.
func warnConvertedAnthropic(customWarn func(string, ...zap.Field), msg string, fields ...zap.Field) {
	if customWarn != nil {
		customWarn(msg, fields...)
		return
	}
	logging.L().Warn(msg, fields...)
}

// newAnthropicLossLogger builds a debug-level loss reporter for delivery.LogLosses.
func newAnthropicLossLogger(requestID string) func(int, map[string]int) {
	return func(total int, counts map[string]int) {
		logging.L().Debug("anthropic protocol conversion losses recorded",
			zap.String("request_id", requestID),
			zap.Int("loss_count", total),
			zap.Any("losses_by_kind", counts),
		)
	}
}

// logAnthropicExchangeLossesDebug logs total and per-kind IR conversion Loss
// counts at debug level after response conversion completes.
func logAnthropicExchangeLossesDebug(exchange *convert.Exchange, requestID string) {
	delivery.LogLosses(exchange, newAnthropicLossLogger(requestID))
}
