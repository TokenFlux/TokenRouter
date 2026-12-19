package delivery

import (
	"bytes"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// delivery.go implements the shared ConvertedDelivery state machine for
// IR-converted upstream SSE responses. OutputContext.NextEvent marks every
// non-empty write as CommitForRetry, so flushing a leading non-semantic frame
// immediately would prematurely close outer provider failover before visible
// content or tool calls arrive.
//
// ConvertedDelivery centralizes deferred HTTP 200 SSE header commitment,
// leading non-semantic frame staging, downstream disconnect tracking for
// continued billing drain, untimed terminal SSE error delivery via a single
// RawTerminalSSEWriter signature, uncommitted JSON error fallbacks, and
// Exchange loss summarization. Platform readers supply only their upstream
// frame source, header preparation callback, and protocol-specific hooks.

// ErrStreamIdle reports that an upstream SSE stream stayed silent past its
// configured per-frame read-idle interval.
var ErrStreamIdle = errors.New("stream data interval timeout")

// Failure carries either a pre-semantic failover error or the resolved client
// status, error category, code, message, and optional companion error returned
// by single-pass stream failure classification.
type Failure struct {
	// Failover takes precedence over Status, Type, Code, and Message when
	// non-nil so pre-semantic retryable errors return directly to the outer loop.
	Failover error  // pre-semantic failover or fallback error
	Status   int    // HTTP status used when no SSE framing has been committed
	Type     string // client-protocol error category
	Code     string // optional machine-readable error code
	Message  string // sanitized client-facing failure description
	Err      error  // optional companion error joined onto the stream failure return
}

// RawTerminalSSEWriter delivers pre-encoded terminal SSE frame bytes through
// the gateway's untimed terminal barrier and reports whether delivery ran.
// Returning false instructs ConvertedDelivery to write the frame to OutputContext.
type RawTerminalSSEWriter func(status int, errType, code, message string, data []byte) bool

// Options configures callbacks and protocol-specific release hooks for one
// ConvertedDelivery instance.
type Options struct {
	DefaultErrorType string // fallback client error category when failure omits Type

	// CommitHeadersBeforeRawTerminal invokes c.Writer.WriteHeaderNow right
	// before delivering a final terminal frame through WriteRawTerminalSSE.
	CommitHeadersBeforeRawTerminal bool
	// CheckWriterUnwritten skips the fallback JSON error envelope in
	// WriteUnstartedError when c.Writer.Written is already true.
	CheckWriterUnwritten bool

	// PrepareHeaders populates and stages HTTP 200 SSE response headers on the
	// first write. ConvertedDelivery wraps invocation in sync.Once.
	PrepareHeaders func()
	// CommittedSSE reports whether downstream HTTP 200 text/event-stream headers
	// are already committed, including by waiting keepalive heartbeats. Nil
	// falls back to inspecting c.Writer.Written directly.
	CommittedSSE func() bool
	// WriteError writes an uncommitted HTTP JSON error or promotes to an untimed
	// terminal SSE error when CommittedSSE is true. Nil falls back to encoding a
	// standalone JSON error envelope directly onto OutputContext.
	WriteError func(status int, errType, code, message string)
	// WriteLocalTerminalError writes an untimed client-protocol terminal SSE
	// error frame onto an active or pre-committed stream.
	WriteLocalTerminalError func(status int, errType, code, message string)
	// WriteRawTerminalSSE delivers pre-encoded terminal SSE frame bytes through
	// the gateway's untimed terminal barrier.
	WriteRawTerminalSSE RawTerminalSSEWriter

	// ShouldRelease reports whether buffered leading frames should flush after
	// appending frame. hasSemantic is true when any staged frame had Semantic set.
	// Nil defaults to releasing on hasSemantic || frame.Terminal.
	ShouldRelease func(frame sse.Frame, hasSemantic bool) bool
	// OnSemantic runs once for each frame with Semantic==true seen by
	// StageOrWrite or AppendStagedOrWrite.
	OnSemantic func()
	// OnDisconnect runs once when a downstream frame write fails and the reader
	// transitions into silent upstream drain mode.
	OnDisconnect func(err error)
	// OnLosses runs after stream closure when Exchange recorded at least one loss.
	OnLosses func(total int, byKind map[string]int)
}

// ConvertedDelivery coordinates deferred SSE headers, leading-frame staging,
// disconnect tracking, and terminal error delivery for one convert.Stream.
type ConvertedDelivery struct {
	out      *upstream.OutputContext // active downstream output writer wrapper
	exchange *convert.Exchange       // owning Exchange for conversion loss reporting
	stream   *convert.Stream         // incremental IR-to-client SSE converter
	opts     Options                 // immutable per-attempt callbacks and flags

	headersOnce  sync.Once   // ensures PrepareHeaders runs at most once
	staged       []sse.Frame // buffered leading frames held before output starts
	hasSemantic  bool        // whether any frame currently in staged is semantic
	started      bool        // true once any payload or terminal frame was emitted
	disconnected bool        // true once downstream writes failed or were halted
}

// New constructs a ConvertedDelivery bound to out, exchange, stream, and opts.
func New(out *upstream.OutputContext, exchange *convert.Exchange, stream *convert.Stream, opts Options) *ConvertedDelivery {
	return &ConvertedDelivery{
		out:      out,
		exchange: exchange,
		stream:   stream,
		opts:     opts,
	}
}

// Normalize fills non-positive status, empty type, and empty message defaults
// on non-failover outcomes. Non-nil Failover values are returned unchanged.
func (f Failure) Normalize(defaultStatus int, defaultType, defaultMessage string) Failure {
	if f.Failover != nil {
		return f
	}
	if f.Status <= 0 {
		if defaultStatus > 0 {
			f.Status = defaultStatus
		} else {
			f.Status = http.StatusBadGateway
		}
	}
	if f.Type == "" {
		f.Type = defaultType
	}
	if f.Message == "" {
		f.Message = defaultMessage
	}
	return f
}

// StreamError converts a non-failover Failure into an *ir.StreamError.
func (f Failure) StreamError() *ir.StreamError {
	return &ir.StreamError{
		Type:    f.Type,
		Code:    f.Code,
		Message: f.Message,
		Status:  f.Status,
	}
}

// WrapRawTerminalSSE adapts a payload-only raw terminal writer onto the
// canonical RawTerminalSSEWriter signature. A nil fn returns nil.
func WrapRawTerminalSSE(fn func(data []byte) bool) RawTerminalSSEWriter {
	if fn == nil {
		return nil
	}
	return func(_ int, _, _, _ string, data []byte) bool {
		return fn(data)
	}
}

// WriteStandardSSEHeaders copies optional headers via copyFn, sets x-request-id
// when non-empty, applies standard text/event-stream headers, and sets HTTP 200.
// When preserveExisting is true, existing Cache-Control, Connection, and
// x-request-id headers populated by copyFn remain intact.
func WriteStandardSSEHeaders(c *upstream.OutputContext, requestID string, preserveExisting bool, copyFn func(http.Header)) {
	if c == nil || c.Writer == nil {
		return
	}
	if copyFn != nil {
		copyFn(c.Writer.Header())
	}
	if requestID != "" && (!preserveExisting || c.Writer.Header().Get("x-request-id") == "") {
		c.Header("x-request-id", requestID)
	}
	c.Header("Content-Type", "text/event-stream")
	if !preserveExisting || c.Writer.Header().Get("Cache-Control") == "" {
		c.Header("Cache-Control", "no-cache")
	}
	if !preserveExisting || c.Writer.Header().Get("Connection") == "" {
		c.Header("Connection", "keep-alive")
	}
	c.Header("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)
}

// IsSSECommitted reports whether HTTP 200 SSE headers are already committed via
// committedSSE or directly on c.Writer.
func IsSSECommitted(c *upstream.OutputContext, committedSSE func() bool) bool {
	if committedSSE != nil && committedSSE() {
		return true
	}
	return c != nil && c.Writer != nil && c.Writer.Written()
}

// WriteUnstartedError delegates uncommitted error presentation to writeError
// when provided, or encodes a minimal OpenAI-shaped JSON error envelope directly
// onto c when c.Writer is non-nil. When checkNotWritten is true and c.Writer has
// already written, the fallback envelope is suppressed.
func WriteUnstartedError(
	c *upstream.OutputContext,
	writeError func(status int, errType, code, message string),
	status int,
	errType, errCode, message string,
	checkNotWritten bool,
) {
	if writeError != nil {
		writeError(status, errType, errCode, message)
		return
	}
	if c == nil || c.Writer == nil || (checkNotWritten && c.Writer.Written()) {
		return
	}
	type fallbackErrorDetail struct {
		Type    string `json:"type"`          // client error category
		Code    string `json:"code,omitzero"` // optional machine-readable error code
		Message string `json:"message"`       // client-safe error message
	}
	type fallbackErrorEnvelope struct {
		Error fallbackErrorDetail `json:"error"` // top-level JSON error wrapper
	}
	encoded, err := jsonv2.Marshal(fallbackErrorEnvelope{
		Error: fallbackErrorDetail{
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

// LogLosses invokes emit with the total and per-kind IR conversion loss counts
// on exchange when at least one loss was recorded. Nil exchanges, nil callbacks,
// and lossless exchanges return without allocating a map.
func LogLosses(exchange *convert.Exchange, emit func(total int, byKind map[string]int)) {
	if exchange == nil || emit == nil {
		return
	}
	losses := exchange.Losses()
	if len(losses) == 0 {
		return
	}
	counts := make(map[string]int, min(len(losses), 4))
	for _, loss := range losses {
		counts[string(loss.Kind)]++
	}
	emit(len(losses), counts)
}

// ScanSSEFrames reads complete SSE frames from body via sse.NewReaderLimit and
// calls onFrame until onFrame returns true, EOF is reached, or an error occurs.
// When interval is positive, a background reader goroutine updates lastReadAt
// on every upstream frame and closes body if silence reaches interval, returning
// ErrStreamIdle so blocked socket reads unblock promptly.
func ScanSSEFrames(
	body io.ReadCloser,
	maxFrameBytes int,
	interval time.Duration,
	onFrame func(sse.Frame) bool,
) error {
	reader := sse.NewReaderLimit(body, maxFrameBytes)
	if interval <= 0 {
		for reader.Scan() {
			if onFrame(reader.Frame()) {
				return nil
			}
		}
		return reader.Err()
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	type scannedEvent struct {
		frame sse.Frame
		err   error
	}
	events := make(chan scannedEvent, 16)
	done := make(chan struct{})
	var lastReadMu sync.Mutex
	lastReadAt := time.Now()

	sendEvent := func(ev scannedEvent) bool {
		select {
		case events <- ev:
			return true
		case <-done:
			return false
		}
	}

	// Stamp lastReadAt when each upstream frame finishes scanning so slow
	// downstream client writes never trigger a false upstream idle timeout.
	go func() {
		defer close(events)
		for reader.Scan() {
			lastReadMu.Lock()
			lastReadAt = time.Now()
			lastReadMu.Unlock()
			f := reader.Frame()
			f.Data = bytes.Clone(f.Data)
			if !sendEvent(scannedEvent{frame: f}) {
				return
			}
		}
		if err := reader.Err(); err != nil {
			_ = sendEvent(scannedEvent{err: err})
		}
	}()
	defer close(done)

	for {
		select {
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			if ev.err != nil {
				return ev.err
			}
			if onFrame(ev.frame) {
				return nil
			}
		case <-ticker.C:
			lastReadMu.Lock()
			idle := time.Since(lastReadAt)
			lastReadMu.Unlock()
			if idle < interval {
				continue
			}
			_ = body.Close()
			return ErrStreamIdle
		}
	}
}

// Started reports whether any payload or terminal frame has been emitted.
func (d *ConvertedDelivery) Started() bool { return d.started }

// MarkStarted marks downstream output as started after an external terminal write.
func (d *ConvertedDelivery) MarkStarted() { d.started = true }

// Disconnected reports whether downstream writes failed or were halted.
func (d *ConvertedDelivery) Disconnected() bool { return d.disconnected }

// MarkDisconnected transitions delivery into silent upstream drain mode.
func (d *ConvertedDelivery) MarkDisconnected() { d.disconnected = true }

// HasStaged reports whether leading non-semantic frames are currently buffered.
func (d *ConvertedDelivery) HasStaged() bool { return len(d.staged) > 0 }

// IsSSECommitted reports whether HTTP 200 SSE headers are already committed.
func (d *ConvertedDelivery) IsSSECommitted() bool {
	return IsSSECommitted(d.out, d.opts.CommittedSSE)
}

// IsContentWritten reports whether retry-marked payload output has started.
func (d *ConvertedDelivery) IsContentWritten() bool {
	return d.started || (d.out != nil && d.out.Writer != nil && d.out.Writer.ContentWritten())
}

// EnsureHeaders runs PrepareHeaders at most once when configured.
func (d *ConvertedDelivery) EnsureHeaders() {
	if d.opts.PrepareHeaders == nil {
		return
	}
	d.headersOnce.Do(d.opts.PrepareHeaders)
}

// CommitHeadersNow ensures SSE headers are prepared and commits them immediately.
func (d *ConvertedDelivery) CommitHeadersNow() {
	d.EnsureHeaders()
	if d.out != nil && d.out.Writer != nil {
		d.out.Writer.WriteHeaderNow()
	}
}

// CommitForKeepaliveStop flushes any staged preamble or commits SSE headers
// before the caller invokes OutputContext.Complete on a validated empty completion.
func (d *ConvertedDelivery) CommitForKeepaliveStop() {
	if d.started || d.IsSSECommitted() {
		return
	}
	if len(d.staged) > 0 {
		_ = d.FlushStaged()
		return
	}
	d.CommitHeadersNow()
}

// DiscardStaged drops buffered leading frames without emitting them.
func (d *ConvertedDelivery) DiscardStaged() {
	d.staged = d.staged[:0]
	d.hasSemantic = false
}

// FlushWriter flushes the underlying OutputWriter when still connected.
func (d *ConvertedDelivery) FlushWriter() {
	if !d.disconnected && d.out != nil && d.out.Writer != nil {
		d.out.Writer.Flush()
	}
}

// LogLosses reports accumulated Exchange losses via Options.OnLosses.
func (d *ConvertedDelivery) LogLosses() {
	LogLosses(d.exchange, d.opts.OnLosses)
}

// WriteFrame writes a single client SSE frame directly when still connected.
// On write failure it sets Disconnected, invokes OnDisconnect, and returns false.
func (d *ConvertedDelivery) WriteFrame(f sse.Frame) bool {
	if d.disconnected || d.out == nil || d.out.Writer == nil {
		return false
	}
	d.EnsureHeaders()
	raw := sse.Append(nil, f)
	d.out.NextEvent(f.Semantic, f.Terminal)
	if _, err := d.out.Writer.Write(raw); err != nil {
		d.disconnected = true
		if d.opts.OnDisconnect != nil {
			d.opts.OnDisconnect(err)
		}
		return false
	}
	d.started = true
	return true
}

// FlushStaged writes all buffered leading frames in order and clears the staging
// buffer. It returns true when delivery remains connected after flushing.
func (d *ConvertedDelivery) FlushStaged() bool {
	if d.disconnected || len(d.staged) == 0 {
		return !d.disconnected
	}
	for _, f := range d.staged {
		if !d.WriteFrame(f) {
			d.DiscardStaged()
			return false
		}
	}
	d.DiscardStaged()
	return true
}

// StageOrWrite buffers frames before output starts until ShouldRelease permits
// flushing, and writes subsequent frames immediately. It flushes OutputWriter
// once if any frame was written while remaining connected.
func (d *ConvertedDelivery) StageOrWrite(frames []sse.Frame) {
	if len(frames) == 0 || d.disconnected {
		return
	}
	wroteAny := false
	for _, f := range frames {
		if f.Semantic && d.opts.OnSemantic != nil {
			d.opts.OnSemantic()
		}
		if !d.started {
			d.staged = append(d.staged, f)
			if f.Semantic {
				d.hasSemantic = true
			}
			release := d.hasSemantic || f.Terminal
			if d.opts.ShouldRelease != nil {
				release = d.opts.ShouldRelease(f, d.hasSemantic)
			}
			if release && d.FlushStaged() {
				wroteAny = true
			}
			continue
		}
		if d.WriteFrame(f) {
			wroteAny = true
		}
	}
	if wroteAny {
		d.FlushWriter()
	}
}

// AppendStagedOrWrite appends frames onto the staging buffer when output has
// not yet started (so callers can run final checks such as silent-refusal
// detection before flushing), or writes them immediately when already started.
func (d *ConvertedDelivery) AppendStagedOrWrite(frames []sse.Frame) {
	if len(frames) == 0 || d.disconnected {
		return
	}
	if !d.started {
		for _, f := range frames {
			if f.Semantic && d.opts.OnSemantic != nil {
				d.opts.OnSemantic()
			}
			d.staged = append(d.staged, f)
			if f.Semantic {
				d.hasSemantic = true
			}
		}
		return
	}
	for _, f := range frames {
		if !d.WriteFrame(f) {
			return
		}
	}
}

// WriteClosingErrorFrames delivers closing frames produced by Stream.Close on a
// started stream, routing the final terminal frame through WriteRawTerminalSSE
// when configured so gateway-synthesized failures stay untimed while preserving
// sequence numbers. Empty closingFrames fall back to WriteLocalTerminalError.
func (d *ConvertedDelivery) WriteClosingErrorFrames(closingFrames []sse.Frame, fallback *ir.StreamError) {
	if d.disconnected {
		return
	}
	if len(closingFrames) == 0 {
		if d.opts.WriteLocalTerminalError != nil && fallback != nil {
			d.opts.WriteLocalTerminalError(fallback.Status, fallback.Type, fallback.Code, fallback.Message)
		}
		return
	}
	var status int
	var errType, code, msg string
	if fallback != nil {
		status = fallback.Status
		errType = fallback.Type
		code = fallback.Code
		msg = fallback.Message
	}
	d.EnsureHeaders()
	wroteAny := false
	for i, f := range closingFrames {
		raw := sse.Append(nil, f)
		isLastTerminal := i == len(closingFrames)-1 && f.Terminal
		if isLastTerminal && d.opts.WriteRawTerminalSSE != nil {
			if d.opts.CommitHeadersBeforeRawTerminal {
				d.CommitHeadersNow()
			}
			if d.opts.WriteRawTerminalSSE(status, errType, code, msg, raw) {
				d.started = true
				continue
			}
		}
		if d.out == nil || d.out.Writer == nil {
			return
		}
		d.out.NextEvent(f.Semantic, f.Terminal)
		if _, err := d.out.Writer.Write(raw); err != nil {
			d.disconnected = true
			return
		}
		d.started = true
		wroteAny = true
	}
	if wroteAny {
		d.FlushWriter()
	}
}

// EmitStartedAbort closes the underlying stream with cause, logs losses, and
// emits the resulting closing frames on a started stream. Already-finished
// clean streams return without emitting a duplicate terminal error, while
// failed or empty closes on unfinished streams fall back to WriteLocalTerminalError.
func (d *ConvertedDelivery) EmitStartedAbort(cause *ir.StreamError) {
	if d.disconnected {
		return
	}
	closingFrames, closeErr := d.stream.Close(cause)
	d.LogLosses()
	if closeErr == nil && len(closingFrames) == 0 {
		sum := d.stream.Summary()
		if sum.Finish.Reason != "" && sum.Err == nil {
			return
		}
	}
	if closeErr != nil || len(closingFrames) == 0 {
		if d.opts.WriteLocalTerminalError != nil && cause != nil {
			d.opts.WriteLocalTerminalError(cause.Status, cause.Type, cause.Code, cause.Message)
		}
		return
	}
	d.WriteClosingErrorFrames(closingFrames, cause)
}

// DeliverFailure finalizes the stream on a non-failover error and delivers
// either started closing frames, a pre-committed untimed local terminal SSE
// error, or an uncommitted JSON error envelope.
func (d *ConvertedDelivery) DeliverFailure(status int, errType, errCode, errMsg string) {
	if errType == "" {
		errType = d.opts.DefaultErrorType
	}
	if status <= 0 {
		status = http.StatusBadGateway
	}
	cause := &ir.StreamError{
		Type:    errType,
		Code:    errCode,
		Message: errMsg,
		Status:  status,
	}
	if d.disconnected {
		_, _ = d.stream.Close(cause)
		d.LogLosses()
		return
	}
	if d.started {
		d.EmitStartedAbort(cause)
		return
	}
	d.DiscardStaged()
	_, _ = d.stream.Close(cause)
	d.LogLosses()
	if d.IsSSECommitted() && d.opts.WriteLocalTerminalError != nil {
		d.opts.WriteLocalTerminalError(status, errType, errCode, errMsg)
		d.started = true
		return
	}
	WriteUnstartedError(d.out, d.opts.WriteError, status, errType, errCode, errMsg, d.opts.CheckWriterUnwritten)
	d.started = true
}

// DeliverDecoderError presents a terminal error already emitted by Stream.Write
// or Stream.Close (where Stream.Close has already returned closingFrames and
// recorded sumErr). Started streams write closingFrames, while unstarted streams
// discard staged frames and emit a local terminal SSE error or JSON envelope.
func (d *ConvertedDelivery) DeliverDecoderError(closingFrames []sse.Frame, sumErr *ir.StreamError) {
	if sumErr == nil {
		return
	}
	errType := d.opts.DefaultErrorType
	if sumErr.Type != "" && sumErr.Type != "stream_error" {
		errType = sumErr.Type
	}
	status := sumErr.Status
	if status <= 0 {
		status = http.StatusBadGateway
	}
	if d.started {
		d.WriteClosingErrorFrames(closingFrames, &ir.StreamError{
			Type:    errType,
			Code:    sumErr.Code,
			Message: sumErr.Message,
			Status:  status,
		})
		return
	}
	d.DiscardStaged()
	if d.IsSSECommitted() && d.opts.WriteLocalTerminalError != nil {
		d.opts.WriteLocalTerminalError(status, errType, sumErr.Code, sumErr.Message)
		d.started = true
		return
	}
	WriteUnstartedError(d.out, d.opts.WriteError, status, errType, sumErr.Code, sumErr.Message, d.opts.CheckWriterUnwritten)
	d.started = true
}

// DeliverInterruption terminates a stream on context cancellation or deadline
// expiry, closing open blocks when started or emitting one untimed local
// terminal SSE error when HTTP 200 SSE headers were already committed.
func (d *ConvertedDelivery) DeliverInterruption(closeCause error, status int, code, message string, closeBeforeLocal bool) {
	if d.disconnected {
		return
	}
	if status <= 0 {
		status = http.StatusBadGateway
	}
	if d.started {
		d.EmitStartedAbort(&ir.StreamError{
			Type:    d.opts.DefaultErrorType,
			Code:    code,
			Message: message,
			Status:  status,
		})
		return
	}
	if d.IsSSECommitted() && d.opts.WriteLocalTerminalError != nil {
		if closeBeforeLocal {
			_, _ = d.stream.Close(closeCause)
			d.LogLosses()
		}
		d.opts.WriteLocalTerminalError(status, d.opts.DefaultErrorType, code, message)
	}
}
