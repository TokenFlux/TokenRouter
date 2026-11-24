package antigravity

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol/bridge"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/gemini"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// response_converted.go reads streaming SSE and buffered Antigravity v1internal
// responses through convert.Exchange for Anthropic Messages, OpenAI Responses,
// and OpenAI Chat Completions while preserving ReadGeminiStream validation,
// wirejson-guarded billing usage extraction, pre-conversion model observation,
// and pre-semantic failover staging. OutputContext.NextEvent marks every
// non-empty payload write as CommitForRetry, so flushing a leading non-semantic
// frame such as message_start, response.created, or an opening assistant role
// chunk would prematurely close outer provider failover before real model
// output arrives.
//
// ReadConvertedStreaming buffers non-semantic client frames locally until the
// first Semantic==true frame or a validated completion terminal arrives, calls
// OutputContext.Complete upon observing finishReason so downstream heartbeats
// stop during the five-second sparse usage tail window, and invokes
// Stream.Close(nil) only after ReadGeminiStream returns so final merged usage
// and response_end frames carry trailing counters. Early-committed HTTP 200 SSE
// responses receive untimed client-protocol terminal SSE errors, started
// streams close open blocks via Stream.Close(cause) and prefer
// WriteRawTerminalSSE for continuous sequence numbers and response IDs, and
// disconnected clients stop downstream writes while continuing to drain
// upstream usage for billing.

// ErrAmbiguousUsagePayload marks upstream response frames rejected by wirejson
// duplicate-key or case-colliding usageMetadata validation so failure policy
// treats them as non-retryable parse errors rather than empty streams.
var ErrAmbiguousUsagePayload = errors.New("ambiguous upstream usage payload")

// ConvertedStreamFailure carries either a pre-semantic failover or fallback
// error or the resolved client error metadata from single-pass stream failure
// classification.
type ConvertedStreamFailure struct {
	// Failover takes precedence over Status, Type, Code, and Message when
	// non-nil so pre-semantic retryable or typed fallback errors return directly
	// to the outer loop without touching the output sink.
	Failover error  // pre-semantic failover or fallback error
	Status   int    // intended HTTP status for uncommitted JSON or Ops diagnostics
	Type     string // client-protocol error category
	Code     string // optional machine-readable error code
	Message  string // client-safe failure message
	Err      error  // optional companion error joined onto the stream failure return
}

// ConvertedOptions binds a convert.Exchange, single-pass failure policy, and
// untimed SSE error writers for ReadConvertedStreaming and ReadConvertedBuffered.
type ConvertedOptions struct {
	Exchange         *convert.Exchange // per-attempt IR request and response converter
	RequestID        string            // upstream request correlation ID for headers and logs
	DefaultErrorType string            // fallback error category when classification leaves Type blank

	// CommittedSSE reports whether downstream HTTP 200 text/event-stream headers
	// have already been committed, including by waiting keepalive heartbeats. Nil
	// falls back to inspecting c.Writer.Written directly.
	CommittedSSE func() bool
	// WriteError writes an uncommitted HTTP JSON error or promotes to an untimed
	// terminal SSE error frame when CommittedSSE is already true. Nil falls back
	// to writeConvertedAntigravityUnstartedError's standalone JSON envelope.
	WriteError func(status int, errType, code, message string)
	// WriteLocalTerminalError writes an untimed terminal SSE error frame in the
	// inbound client protocol, emitting response.failed on Responses streams. Nil
	// falls back to WriteError when stream output has not started.
	WriteLocalTerminalError func(status int, errType, code, message string)
	// WriteRawTerminalSSE delivers pre-encoded terminal SSE frame bytes from
	// Stream.Close(cause) through the gateway's untimed terminal barrier and
	// reports whether delivery ran. Returning false falls back to c.Writer.
	WriteRawTerminalSSE func(status int, errType, code, message string, data []byte) bool
	// ClassifyStreamFailure evaluates provider error policy at most once for an
	// upstream stream or inline error and returns either Failover or client error
	// fields. Nil uses streamErr's status and sanitized message directly.
	ClassifyStreamFailure func(ctx context.Context, err *upstream.GeminiStreamError, clientOutputStarted bool) ConvertedStreamFailure
}

// rawJSONObjectMember preserves exact JSON member order and raw value bytes
// during lossless jsontext v1internal unwrapping and sparse usage merging.
type rawJSONObjectMember struct {
	name  string         // decoded object member key
	value jsontext.Value // cloned raw JSON member value
}

// antigravityRawUsageAccumulator merges present non-null usageMetadata fields
// across unwrapped SSE frames using jsontext after wirejson validation succeeds.
type antigravityRawUsageAccumulator struct {
	// fields retains ordered non-null usageMetadata members observed across
	// sparse frames so output-only tail updates never erase earlier prompt or
	// cachedContentTokenCount counters when read failures return partial usage.
	fields []rawJSONObjectMember // accumulated non-null usageMetadata members
}

// ReadConvertedBuffered consumes an Antigravity v1internal SSE stream through
// ReadGeminiStream, folds unwrapped Gemini frames via conv.Exchange.Buffer, and
// writes one buffered client JSON response. Callers retain ownership of closing
// resp.Body after this method returns.
//
// ReadGeminiStream collects up to five seconds of sparse trailing usageMetadata
// frames after finishReason before Buffer.Close(nil) serializes the accumulated
// client response, sealing trc1:antigravity_claude or trc1:gemini carriers and
// storing tool-call bindings into CallMemory. Billing usage passes wirejson
// uniqueness validation before native bucket projection, while stream or decode
// failures route once through handleBufferedStreamFailure alongside partial usage.
func (s *ResponseAdapter) ReadConvertedBuffered(
	c *upstream.OutputContext,
	resp *http.Response,
	conv ConvertedOptions,
) (*StreamResult, error) {
	if resp == nil || resp.Body == nil {
		return nil, errors.New("antigravity upstream response body is nil")
	}
	if conv.Exchange == nil {
		return nil, errors.New("antigravity conversion exchange is nil")
	}
	ctx := s.Options.Context
	if ctx == nil {
		ctx = context.Background()
	}

	buf := conv.Exchange.Buffer()
	sawSemantic := false

	observed, readErr := s.readGeminiStream(resp, unwrapV1InternalConvertedPayload, func(event upstream.GeminiStreamEvent) error {
		if len(event.Data) == 0 {
			return nil
		}
		s.observeRaw(event.Data)
		sawSemantic = sawSemantic || gemini.ObservePayload(event.Data).Semantic
		payload := event.Data
		if s.Options.ReverseTools != nil {
			payload = s.Options.ReverseTools(payload)
		}
		if wErr := buf.Write(sse.Frame{Data: payload}); wErr != nil {
			return newAntigravityDecodeStreamError("Failed to parse upstream stream", wErr)
		}
		return nil
	})

	billingUsage := extractAntigravityBillingUsage(observed.UsageJSON)
	if billingUsage == nil {
		billingUsage = &upstream.TokenUsage{}
	}
	result := &StreamResult{Usage: billingUsage}
	if readErr != nil {
		return result, s.handleBufferedStreamFailure(ctx, c, conv, readErr)
	}

	clientJSON, closeErr := buf.Close(nil)
	if closeErr != nil {
		return result, s.handleBufferedStreamFailure(
			ctx,
			c,
			conv,
			newAntigravityDecodeStreamError("Failed to convert upstream response", closeErr),
		)
	}
	logAntigravityExchangeLossesDebug(conv.Exchange, conv.RequestID)

	writeBufferedResponseHeaders(c, conv.RequestID)
	c.NextEvent(sawSemantic, true)
	c.Data(http.StatusOK, "application/json; charset=utf-8", clientJSON)
	return result, nil
}

// ReadConvertedStreaming consumes an Antigravity v1internal SSE body through
// ReadGeminiStream and conv.Exchange.Stream, staging non-semantic leading
// frames locally until semantic content or a validated completion terminal
// arrives so pre-semantic failures remain eligible for outer provider failover.
//
// Observing finishReason invokes c.Complete to stop downstream keepalive
// heartbeats while ReadGeminiStream continues collecting up to five seconds of
// sparse usageMetadata tail frames, after which Stream.Close(nil) emits the
// final merged client usage and completion frames. Disconnected clients stop
// further downstream writes while continuing to drain upstream usage for
// billing, pre-committed HTTP 200 SSE streams receive untimed terminal error
// frames, and started streams close open blocks via Stream.Close(cause) before
// delivering their terminal error frame through WriteRawTerminalSSE.
func (s *ResponseAdapter) ReadConvertedStreaming(
	c *upstream.OutputContext,
	resp *http.Response,
	conv ConvertedOptions,
) (*StreamResult, error) {
	if resp == nil || resp.Body == nil {
		return nil, errors.New("antigravity upstream response body is nil")
	}
	if conv.Exchange == nil {
		return nil, errors.New("antigravity conversion exchange is nil")
	}
	ctx := s.Options.Context
	if ctx == nil {
		ctx = context.Background()
	}

	// Guard SSE header emission with sync.Once so staged preamble flushes, empty
	// completions, and mid-stream error closers initialize HTTP 200 headers once.
	var headersOnce sync.Once
	writeStreamHeaders := func() {
		headersOnce.Do(func() {
			if conv.RequestID != "" {
				c.Header("x-request-id", conv.RequestID)
			}
			c.Header("Content-Type", "text/event-stream")
			c.Header("Cache-Control", "no-cache")
			c.Header("Connection", "keep-alive")
			c.Header("X-Accel-Buffering", "no")
			c.Status(http.StatusOK)
		})
	}

	stream := conv.Exchange.Stream()
	var stagedFrames []sse.Frame
	stagedHasSemantic := false
	clientOutputStarted := false
	clientDisconnected := false
	completedKeepalive := false

	isSSECommitted := func() bool {
		return isConvertedSSECommitted(c, conv)
	}

	writeSingleClientFrame := func(f sse.Frame) bool {
		if clientDisconnected {
			return false
		}
		writeStreamHeaders()
		raw := sse.Append(nil, f)
		c.NextEvent(f.Semantic, f.Terminal)
		if _, err := c.Writer.Write(raw); err != nil {
			clientDisconnected = true
			logging.L().Info("antigravity converted stream: client disconnected, continuing to drain upstream for billing",
				zap.String("request_id", conv.RequestID),
			)
			return false
		}
		clientOutputStarted = true
		return true
	}

	flushStagedFrames := func() bool {
		if clientDisconnected || len(stagedFrames) == 0 {
			return !clientDisconnected
		}
		for _, f := range stagedFrames {
			if !writeSingleClientFrame(f) {
				stagedFrames = stagedFrames[:0]
				stagedHasSemantic = false
				return false
			}
		}
		stagedFrames = stagedFrames[:0]
		stagedHasSemantic = false
		return true
	}

	stageOrWriteClientFrames := func(frames []sse.Frame) {
		if len(frames) == 0 || clientDisconnected {
			return
		}
		wroteDirectly := false
		for _, f := range frames {
			if !clientOutputStarted {
				stagedFrames = append(stagedFrames, f)
				if f.Semantic {
					stagedHasSemantic = true
				}
				if stagedHasSemantic || f.Terminal {
					if flushStagedFrames() {
						wroteDirectly = true
					}
				}
				continue
			}
			if writeSingleClientFrame(f) {
				wroteDirectly = true
			}
		}
		if wroteDirectly && !clientDisconnected {
			c.Writer.Flush()
		}
	}

	observed, readErr := s.readGeminiStream(resp, unwrapV1InternalConvertedPayload, func(event upstream.GeminiStreamEvent) error {
		if len(event.Data) > 0 {
			s.observeRaw(event.Data)
			// Keep draining ReadGeminiStream after client disconnect so billing usage
			// and model observations complete without writing further client frames.
			if !clientDisconnected && c.Err() == nil {
				payload := event.Data
				if s.Options.ReverseTools != nil {
					payload = s.Options.ReverseTools(payload)
				}
				frames, wErr := stream.Write(sse.Frame{Data: payload})
				if wErr != nil {
					return newAntigravityDecodeStreamError("Failed to parse upstream stream", wErr)
				}
				stageOrWriteClientFrames(frames)
			}
		}
		if event.Terminal && !completedKeepalive && !clientDisconnected && c.Err() == nil {
			// Commit SSE headers or flush staged preamble frames on a valid empty
			// completion before c.Complete() flushes, stopping downstream keepalives
			// cleanly while ReadGeminiStream collects trailing usage for up to 5s.
			if !clientOutputStarted && !isSSECommitted() {
				if len(stagedFrames) > 0 {
					_ = flushStagedFrames()
				} else {
					writeStreamHeaders()
					c.Writer.WriteHeaderNow()
				}
			}
			c.Complete()
			completedKeepalive = true
		}
		if c.Err() != nil {
			clientDisconnected = true
		}
		return nil
	})

	billingUsage := extractAntigravityBillingUsage(observed.UsageJSON)
	if billingUsage == nil {
		billingUsage = &upstream.TokenUsage{}
	}

	if clientDisconnected || c.Err() != nil {
		// Discard terminal error frames on a disconnected client while still closing
		// the converter stream so conversion losses finalize cleanly.
		_, _ = stream.Close(errors.New("client disconnected"))
		logAntigravityExchangeLossesDebug(conv.Exchange, conv.RequestID)
		return &StreamResult{Usage: billingUsage, ClientDisconnect: true}, nil
	}

	if readErr != nil {
		if ctx.Err() != nil || errors.Is(readErr, context.Canceled) {
			if !clientDisconnected && clientOutputStarted {
				// Close open client blocks and deliver an untimed terminal SSE error when
				// execution context cancellation or deadline interrupts an active stream.
				s.emitStartedConvertedAbortFrames(c, conv, stream, &ir.StreamError{
					Type:    defaultConvertedAntigravityErrorType(conv.DefaultErrorType, http.StatusBadGateway),
					Code:    "upstream_stream_error",
					Message: "Stream interrupted before completion",
					Status:  http.StatusBadGateway,
				}, writeStreamHeaders)
			} else {
				// Finalize unstarted converter state on caller cancellation or execution
				// timeout, emitting one untimed terminal SSE error when HTTP 200 SSE
				// headers were already committed on an active client connection.
				_, _ = stream.Close(readErr)
				logAntigravityExchangeLossesDebug(conv.Exchange, conv.RequestID)
				if !clientDisconnected && isSSECommitted() && conv.WriteLocalTerminalError != nil {
					conv.WriteLocalTerminalError(
						http.StatusBadGateway,
						defaultConvertedAntigravityErrorType(conv.DefaultErrorType, http.StatusBadGateway),
						"upstream_stream_error",
						"Stream interrupted before completion",
					)
				}
			}
			return &StreamResult{Usage: billingUsage}, readErr
		}
		streamErr := coerceAntigravityStreamError(readErr)
		return &StreamResult{Usage: billingUsage}, s.deliverConvertedStreamFailure(
			ctx,
			c,
			conv,
			stream,
			streamErr,
			readErr,
			clientOutputStarted,
			isSSECommitted,
			writeStreamHeaders,
		)
	}

	tailFrames, closeErr := stream.Close(nil)
	if closeErr != nil {
		synthErr := newAntigravityDecodeStreamError("Failed to finalize upstream stream", closeErr)
		return &StreamResult{Usage: billingUsage}, s.deliverConvertedStreamFailure(
			ctx,
			c,
			conv,
			stream,
			synthErr,
			synthErr,
			clientOutputStarted,
			isSSECommitted,
			writeStreamHeaders,
		)
	}
	logAntigravityExchangeLossesDebug(conv.Exchange, conv.RequestID)
	stageOrWriteClientFrames(tailFrames)
	if !clientOutputStarted && len(stagedFrames) > 0 {
		if flushStagedFrames() && !clientDisconnected {
			c.Writer.Flush()
		}
	}
	return &StreamResult{
		Usage:            billingUsage,
		ClientDisconnect: clientDisconnected || c.Err() != nil,
	}, nil
}

// deliverConvertedStreamFailure classifies streamErr once and either returns a
// pre-semantic failover error without touching c.Writer or writes the resolved
// terminal error frame or uncommitted HTTP JSON error. Started streams close
// open blocks via stream.Close(cause) and prefer WriteRawTerminalSSE for the
// final error frame so sequence numbers and response IDs stay continuous.
func (s *ResponseAdapter) deliverConvertedStreamFailure(
	ctx context.Context,
	c *upstream.OutputContext,
	conv ConvertedOptions,
	stream *convert.Stream,
	streamErr *upstream.GeminiStreamError,
	rawErr error,
	clientOutputStarted bool,
	isSSECommitted func() bool,
	writeStreamHeaders func(),
) error {
	classified := s.classifyConvertedFailure(ctx, conv, streamErr, clientOutputStarted)
	if classified.Failover != nil {
		// Discard closing frames during pre-semantic failover so the sink remains
		// uncommitted for the next candidate provider attempt.
		_, _ = stream.Close(classified.Failover)
		logAntigravityExchangeLossesDebug(conv.Exchange, conv.RequestID)
		return classified.Failover
	}

	cause := &ir.StreamError{
		Type:    classified.Type,
		Code:    classified.Code,
		Message: classified.Message,
		Status:  classified.Status,
	}

	if clientOutputStarted {
		s.emitStartedConvertedAbortFrames(c, conv, stream, cause, writeStreamHeaders)
		return errors.Join(rawErr, classified.Err)
	}

	// Finalize unstarted converter state without flushing staged frames so the
	// response renders either one untimed SSE error or one HTTP JSON error.
	_, _ = stream.Close(cause)
	logAntigravityExchangeLossesDebug(conv.Exchange, conv.RequestID)
	if isSSECommitted() && conv.WriteLocalTerminalError != nil {
		conv.WriteLocalTerminalError(cause.Status, cause.Type, cause.Code, cause.Message)
		return errors.Join(rawErr, classified.Err)
	}
	writeConvertedAntigravityUnstartedError(c, conv, cause.Status, cause.Type, cause.Code, cause.Message)
	return errors.Join(rawErr, classified.Err)
}

// emitStartedConvertedAbortFrames closes open blocks on stream with cause and
// writes the resulting closing frames, routing any final terminal error frame
// through conv.WriteRawTerminalSSE when available. Already-completed streams
// return quietly, while empty or failed closes on unfinished streams fall back
// to conv.WriteLocalTerminalError.
func (s *ResponseAdapter) emitStartedConvertedAbortFrames(
	c *upstream.OutputContext,
	conv ConvertedOptions,
	stream *convert.Stream,
	cause *ir.StreamError,
	writeStreamHeaders func(),
) {
	closingFrames, closeErr := stream.Close(cause)
	logAntigravityExchangeLossesDebug(conv.Exchange, conv.RequestID)
	// Suppress fallback terminal error frames when Stream.Close reports a clean
	// prior finish without error so completed responses never append a second terminal.
	if closeErr == nil && len(closingFrames) == 0 && stream.Summary().Finish.Reason != "" && stream.Summary().Err == nil {
		return
	}
	// Fall back to WriteLocalTerminalError when Stream.Close was already consumed
	// or failed on an unfinished stream so started client streams terminate cleanly.
	if closeErr != nil || len(closingFrames) == 0 {
		if conv.WriteLocalTerminalError != nil {
			conv.WriteLocalTerminalError(cause.Status, cause.Type, cause.Code, cause.Message)
		}
		return
	}
	writeStreamHeaders()
	for i, f := range closingFrames {
		raw := sse.Append(nil, f)
		isLastTerminal := i == len(closingFrames)-1 && f.Terminal
		if isLastTerminal &&
			conv.WriteRawTerminalSSE != nil &&
			conv.WriteRawTerminalSSE(cause.Status, cause.Type, cause.Code, cause.Message, raw) {
			continue
		}
		if c == nil || c.Writer == nil {
			return
		}
		c.NextEvent(f.Semantic, f.Terminal)
		if _, wErr := c.Writer.Write(raw); wErr != nil {
			return
		}
	}
	if c != nil && c.Writer != nil {
		c.Writer.Flush()
	}
}

// handleBufferedStreamFailure classifies readErr once for buffered Antigravity
// SSE collection, returning pre-output failover errors directly or presenting
// the resolved client error response. Context cancellations or execution
// deadlines emit an untimed terminal SSE error when SSE headers were already
// committed, while upstream read timeouts with an active ctx enter single-pass
// stream failure classification.
func (s *ResponseAdapter) handleBufferedStreamFailure(
	ctx context.Context,
	c *upstream.OutputContext,
	conv ConvertedOptions,
	readErr error,
) error {
	if ctx.Err() != nil || errors.Is(readErr, context.Canceled) {
		logAntigravityExchangeLossesDebug(conv.Exchange, conv.RequestID)
		if isConvertedSSECommitted(c, conv) && conv.WriteLocalTerminalError != nil {
			conv.WriteLocalTerminalError(
				http.StatusBadGateway,
				defaultConvertedAntigravityErrorType(conv.DefaultErrorType, http.StatusBadGateway),
				"upstream_stream_error",
				"Stream interrupted before completion",
			)
		}
		return readErr
	}
	var streamErr *upstream.GeminiStreamError
	if !errors.As(readErr, &streamErr) {
		logAntigravityExchangeLossesDebug(conv.Exchange, conv.RequestID)
		return readErr
	}
	classified := s.classifyConvertedFailure(ctx, conv, streamErr, false)
	logAntigravityExchangeLossesDebug(conv.Exchange, conv.RequestID)
	if classified.Failover != nil {
		return classified.Failover
	}
	if isConvertedSSECommitted(c, conv) && conv.WriteLocalTerminalError != nil {
		conv.WriteLocalTerminalError(classified.Status, classified.Type, classified.Code, classified.Message)
		return errors.Join(readErr, classified.Err)
	}
	writeConvertedAntigravityUnstartedError(c, conv, classified.Status, classified.Type, classified.Code, classified.Message)
	return errors.Join(readErr, classified.Err)
}

// isConvertedSSECommitted reports whether downstream HTTP 200 SSE headers were
// already committed via conv.CommittedSSE or direct OutputContext writer writes.
func isConvertedSSECommitted(c *upstream.OutputContext, conv ConvertedOptions) bool {
	if conv.CommittedSSE != nil && conv.CommittedSSE() {
		return true
	}
	return c != nil && c.Writer != nil && c.Writer.Written()
}

// classifyConvertedFailure invokes conv.ClassifyStreamFailure when configured
// and fills safe default status, type, and message fields for standalone callers.
// Non-nil Failover outcomes return immediately without synthesizing client fields.
func (s *ResponseAdapter) classifyConvertedFailure(
	ctx context.Context,
	conv ConvertedOptions,
	streamErr *upstream.GeminiStreamError,
	clientOutputStarted bool,
) ConvertedStreamFailure {
	var classified ConvertedStreamFailure
	if conv.ClassifyStreamFailure != nil {
		classified = conv.ClassifyStreamFailure(ctx, streamErr, clientOutputStarted)
		if classified.Failover != nil {
			return classified
		}
	} else {
		classified.Status = streamErr.Status
		classified.Message = strings.TrimSpace(streamErr.Message)
	}
	if classified.Status <= 0 {
		classified.Status = http.StatusBadGateway
	}
	if classified.Type == "" {
		classified.Type = defaultConvertedAntigravityErrorType(conv.DefaultErrorType, classified.Status)
	}
	if classified.Message == "" {
		classified.Message = strings.TrimSpace(streamErr.Message)
	}
	if classified.Message == "" {
		classified.Message = "Upstream stream failed"
	}
	return classified
}

// writeBufferedResponseHeaders attaches requestID when non-empty and sets JSON
// Content-Type before buffered client output. Callers invoke this helper
// immediately ahead of c.NextEvent and c.Data so deferred output stays closed
// until conversion succeeds.
func writeBufferedResponseHeaders(c *upstream.OutputContext, requestID string) {
	if requestID != "" {
		c.Header("x-request-id", requestID)
	}
	c.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
}

// unwrapV1InternalConvertedPayload unwraps a v1internal {"response": ...}
// envelope via lossless jsontext token scanning while validating wirejson usage
// uniqueness on both outer and inner objects. Non-empty outer responseId values
// override inner responseId fields, and outer modelVersion values backfill
// missing inner modelVersion fields without altering numeric precision or
// unknown JSON members.
func unwrapV1InternalConvertedPayload(body []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return body, nil
	}
	if err := validateAntigravityUsagePayload(trimmed); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAmbiguousUsagePayload, err)
	}

	outerMembers, parseErr := parseOrderedJSONObject(trimmed)
	if parseErr != nil {
		return nil, fmt.Errorf("%w: %w", ErrAmbiguousUsagePayload, parseErr)
	}

	respIdx := -1
	outerResponseID := ""
	outerModelVersion := ""
	for i, m := range outerMembers {
		switch m.name {
		case "response":
			respIdx = i
		case "responseId":
			_ = unmarshalJSONString(m.value, &outerResponseID)
		case "modelVersion":
			_ = unmarshalJSONString(m.value, &outerModelVersion)
		}
	}
	if respIdx < 0 {
		return bytes.Clone(trimmed), nil
	}

	innerRaw := bytes.TrimSpace(outerMembers[respIdx].value)
	if len(innerRaw) == 0 || innerRaw[0] != '{' {
		return bytes.Clone(innerRaw), nil
	}
	if err := validateAntigravityUsagePayload(innerRaw); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAmbiguousUsagePayload, err)
	}

	if outerResponseID == "" && outerModelVersion == "" {
		return bytes.Clone(innerRaw), nil
	}

	innerMembers, innerErr := parseOrderedJSONObject(innerRaw)
	if innerErr != nil {
		return nil, fmt.Errorf("%w: %w", ErrAmbiguousUsagePayload, innerErr)
	}

	changed := false
	innerRespIDIdx := -1
	innerModelIdx := -1
	innerModelVal := ""
	for i, m := range innerMembers {
		switch m.name {
		case "responseId":
			innerRespIDIdx = i
		case "modelVersion":
			innerModelIdx = i
			_ = unmarshalJSONString(m.value, &innerModelVal)
		}
	}

	if outerResponseID != "" {
		encID, err := json.Marshal(outerResponseID)
		if err != nil {
			return nil, err
		}
		if innerRespIDIdx >= 0 {
			if !bytes.Equal(bytes.TrimSpace(innerMembers[innerRespIDIdx].value), encID) {
				innerMembers[innerRespIDIdx].value = jsontext.Value(encID)
				changed = true
			}
		} else {
			innerMembers = append(innerMembers, rawJSONObjectMember{
				name:  "responseId",
				value: jsontext.Value(encID),
			})
			changed = true
		}
	}

	if outerModelVersion != "" && innerModelVal == "" {
		encModel, err := json.Marshal(outerModelVersion)
		if err != nil {
			return nil, err
		}
		if innerModelIdx >= 0 {
			innerMembers[innerModelIdx].value = jsontext.Value(encModel)
		} else {
			innerMembers = append(innerMembers, rawJSONObjectMember{
				name:  "modelVersion",
				value: jsontext.Value(encModel),
			})
		}
		changed = true
	}

	if !changed {
		return bytes.Clone(innerRaw), nil
	}
	return encodeOrderedJSONObject(innerMembers)
}

// validateAntigravityUsagePayload enforces wirejson envelope uniqueness on
// payload, verifies nested duplicate-key absence via jsontext, and validates
// any present non-null usageMetadata object for case-colliding counter keys.
// Non-object inputs return nil, whereas ambiguous keys return an error.
func validateAntigravityUsagePayload(payload []byte) error {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	if err := wirejson.ValidateUsageEnvelope(trimmed); err != nil {
		return err
	}
	members, err := parseOrderedJSONObject(trimmed)
	if err != nil {
		return err
	}
	for _, m := range members {
		if m.name == "usageMetadata" {
			val := bytes.TrimSpace(m.value)
			if len(val) > 0 && !bytes.Equal(val, []byte("null")) {
				if err := wirejson.ValidateUsageObject(val); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// extractAntigravityBillingUsage validates data with wirejson and projects
// Gemini usageMetadata counters into billing TokenUsage via the existing native
// projection path. Empty, invalid, or ambiguous payloads return nil so tainted
// frames never contribute billing counts.
func extractAntigravityBillingUsage(data []byte) *upstream.TokenUsage {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := validateAntigravityUsagePayload(data); err != nil {
		return nil
	}
	return bridge.NativeUsageProjection(bridge.NativeExtractGeminiUsage(data))
}

// observe merges non-null usageMetadata fields from unwrappedBody after wirejson
// validation and returns the cumulative native billing TokenUsage snapshot.
// Ambiguous or non-usage payloads return (nil, false) without mutating a.fields.
func (a *antigravityRawUsageAccumulator) observe(unwrappedBody []byte) (*upstream.TokenUsage, bool) {
	if err := validateAntigravityUsagePayload(unwrappedBody); err != nil {
		return nil, false
	}
	topMembers, err := parseOrderedJSONObject(unwrappedBody)
	if err != nil {
		return nil, false
	}
	var rawUsage jsontext.Value
	for _, m := range topMembers {
		if m.name == "usageMetadata" {
			rawUsage = bytes.TrimSpace(m.value)
			break
		}
	}
	if len(rawUsage) == 0 || bytes.Equal(rawUsage, []byte("null")) {
		return nil, false
	}
	usageMembers, err := parseOrderedJSONObject(rawUsage)
	if err != nil {
		return nil, false
	}

	for _, um := range usageMembers {
		val := bytes.TrimSpace(um.value)
		if len(val) == 0 || bytes.Equal(val, []byte("null")) {
			continue
		}
		replaced := false
		for i := range a.fields {
			if a.fields[i].name == um.name {
				a.fields[i].value = um.value
				replaced = true
				break
			}
		}
		if !replaced {
			a.fields = append(a.fields, um)
		}
	}

	usageObjBytes, err := encodeOrderedJSONObject(a.fields)
	if err != nil {
		return nil, true
	}
	envelopeBytes, err := encodeOrderedJSONObject([]rawJSONObjectMember{{
		name:  "usageMetadata",
		value: jsontext.Value(usageObjBytes),
	}})
	if err != nil {
		return nil, true
	}
	return bridge.NativeUsageProjection(bridge.NativeExtractGeminiUsage(envelopeBytes)), true
}

// parseOrderedJSONObject scans a top-level JSON object from raw into ordered
// rawJSONObjectMember entries while tolerating invalid UTF-8 in string values
// and enforcing jsontext duplicate-key rejection across nested values.
// Non-object roots, syntax errors, duplicate keys, or trailing tokens return an error.
func parseOrderedJSONObject(raw []byte) ([]rawJSONObjectMember, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	if tok.Kind() != '{' {
		return nil, errors.New("expected JSON object")
	}
	var members []rawJSONObjectMember
	for dec.PeekKind() != '}' {
		kTok, kErr := dec.ReadToken()
		if kErr != nil {
			return nil, kErr
		}
		key := kTok.String()
		val, vErr := dec.ReadValue()
		if vErr != nil {
			return nil, vErr
		}
		members = append(members, rawJSONObjectMember{
			name:  key,
			value: val.Clone(),
		})
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, errors.New("unexpected trailing JSON token")
	}
	return members, nil
}

// encodeOrderedJSONObject serializes members into a compact JSON object while
// preserving each member's exact raw value bytes and tolerating invalid UTF-8
// byte sequences. Trailing encoder newlines are trimmed, while invalid raw
// member values return a jsontext encoding error.
func encodeOrderedJSONObject(members []rawJSONObjectMember) ([]byte, error) {
	var buf bytes.Buffer
	enc := jsontext.NewEncoder(&buf, jsontext.AllowInvalidUTF8(true))
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return nil, err
	}
	for _, m := range members {
		if err := enc.WriteToken(jsontext.String(m.name)); err != nil {
			return nil, err
		}
		if err := enc.WriteValue(m.value); err != nil {
			return nil, err
		}
	}
	if err := enc.WriteToken(jsontext.EndObject); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// unmarshalJSONString decodes a JSON string token from raw into dst using
// encoding/json/v2 while tolerating invalid UTF-8 byte sequences. Non-string
// JSON tokens or malformed syntax return a decode error without overwriting *dst.
func unmarshalJSONString(raw jsontext.Value, dst *string) error {
	dec := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowInvalidUTF8(true))
	return json.UnmarshalDecode(dec, dst)
}

// coerceAntigravityStreamError extracts an existing GeminiStreamError from err
// or wraps err into an HTTP 502 stream_read_error classification. Structured
// stream errors return unchanged so upstream status and body bytes survive.
func coerceAntigravityStreamError(err error) *upstream.GeminiStreamError {
	if existing, ok := errors.AsType[*upstream.GeminiStreamError](err); ok && existing != nil {
		return existing
	}
	return &upstream.GeminiStreamError{
		Status:  http.StatusBadGateway,
		Kind:    "stream_read_error",
		Message: "Failed to read upstream stream",
		Cause:   err,
	}
}

// newAntigravityDecodeStreamError wraps a stream frame or completion conversion
// failure into an HTTP 502 GeminiStreamError for single-pass policy handling.
func newAntigravityDecodeStreamError(message string, cause error) *upstream.GeminiStreamError {
	return &upstream.GeminiStreamError{
		Status:  http.StatusBadGateway,
		Kind:    "stream_invalid_json",
		Message: message,
		Cause:   cause,
	}
}

// defaultConvertedAntigravityErrorType selects the client error category when
// stream failure classification leaves Type blank. Non-empty fallbacks win
// directly; empty fallbacks map HTTP 400 onto "invalid_request_error" and every
// other status onto "upstream_error".
func defaultConvertedAntigravityErrorType(fallback string, status int) string {
	if fallback != "" {
		return fallback
	}
	if status == http.StatusBadRequest {
		return "invalid_request_error"
	}
	return "upstream_error"
}

// writeConvertedAntigravityUnstartedError delegates uncommitted client error
// presentation to conv.WriteError or writes a minimal JSON error envelope via
// encoding/json/v2 for standalone callers. Nil output contexts without
// WriteError return safely without panicking.
func writeConvertedAntigravityUnstartedError(
	c *upstream.OutputContext,
	conv ConvertedOptions,
	status int,
	errType, errCode, message string,
) {
	if conv.WriteError != nil {
		conv.WriteError(status, errType, errCode, message)
		return
	}
	if c == nil || c.Writer == nil {
		return
	}
	// standaloneErrorBody formats fallback JSON error fields when WriteError is nil.
	type standaloneErrorBody struct {
		Type    string `json:"type"`          // client error category
		Code    string `json:"code,omitzero"` // optional machine-readable code
		Message string `json:"message"`       // client-safe error message
	}
	// standaloneErrorEnvelope wraps standaloneErrorBody under a top-level "error" key.
	type standaloneErrorEnvelope struct {
		Error standaloneErrorBody `json:"error"` // top-level error object
	}
	encoded, err := json.Marshal(standaloneErrorEnvelope{
		Error: standaloneErrorBody{
			Type:    errType,
			Code:    errCode,
			Message: message,
		},
	})
	if err != nil {
		encoded = []byte(`{"error":{"type":"upstream_error","message":"Upstream request failed"}}`)
	}
	c.Data(status, "application/json; charset=utf-8", encoded)
}

// logAntigravityExchangeLossesDebug records the total conversion Loss count
// from exchange at debug level alongside requestID whenever at least one loss
// occurred. Nil exchanges and lossless conversions return immediately without
// emitting log entries.
func logAntigravityExchangeLossesDebug(exchange *convert.Exchange, requestID string) {
	if exchange == nil {
		return
	}
	losses := exchange.Losses()
	if len(losses) == 0 {
		return
	}
	logging.L().Debug("antigravity converted response: recorded conversion losses",
		zap.String("request_id", requestID),
		zap.Int("loss_count", len(losses)),
	)
}
