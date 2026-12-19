package qoder

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/internal/delivery"
)

// response_converted.go reads streaming and buffered Qoder COSY SSE responses
// through convert.Exchange for Anthropic Messages, OpenAI Responses, OpenAI
// Chat Completions, and Gemini GenerateContent while preserving raw billing
// usage extraction, pre-conversion upstream model observation, wrapped APIError
// classification, and pre-semantic failover staging. Flushing a leading
// non-semantic frame such as message_start, response.created, or an opening
// assistant role chunk before model content arrives would close outer provider
// failover prematurely if the next frame carries a retryable upstream error.
//
// ReadConvertedStreaming holds leading non-semantic client frames in memory
// until the first Semantic==true frame or normal completion terminal arrives,
// commits HTTP 200 SSE headers lazily via NewDeferredOutputContext, emits
// untimed terminal SSE errors when early keepalive heartbeats already committed
// SSE headers, closes open blocks via Stream.Close(cause) on mid-stream aborts,
// and drains trailing upstream usage frames after client disconnection.

// ConvertedResponseOptions binds a convert.Exchange and gateway SSE commitment
// callbacks for ReadConvertedStreaming and ReadConvertedBuffered.
type ConvertedResponseOptions struct {
	Exchange  *convert.Exchange // per-attempt IR request and response converter
	RequestID string            // correlation identifier for headers and debug logs

	// CommittedSSE reports whether downstream HTTP 200 text/event-stream headers
	// were already committed before semantic output began. Nil falls back to
	// inspecting c.Writer.Written directly.
	CommittedSSE func() bool
	// DeferRetryableCommittedError leaves pre-semantic refreshable or switchable
	// upstream errors unwritten on an early keepalive-committed SSE stream so
	// UnifiedTextExecutor can refresh credentials or fail over to another provider.
	DeferRetryableCommittedError bool
	// WriteLocalTerminalError writes an untimed terminal SSE error frame in the
	// inbound client protocol when an unstarted stream fails after SSE commitment.
	WriteLocalTerminalError func(status int, errType, code, message string)
	// WriteRawTerminalSSE delivers pre-encoded terminal SSE frame bytes from
	// Stream.Close(cause) through the gateway's untimed terminal SSE barrier.
	WriteRawTerminalSSE func(data []byte) bool
}

// QoderConvertedResult carries observed native billing usage, service flags,
// pre-conversion model declarations, and client disconnect evidence from one
// converted Qoder response read.
type QoderConvertedResult struct {
	Usage                 protocol.TokenUsage           // normalized native billing token buckets
	HasUsage              bool                          // true when at least one usage envelope arrived
	Served                bool                          // true when semantic output or buffered completion succeeded
	UpstreamResponseModel string                        // first non-empty raw model declared by Qoder before conversion
	ClientDisconnect      bool                          // true when downstream client writes failed during delivery
	ProtocolConversion    *telemetry.ProtocolConversion // bounded protocol transformation diagnostics
}

// qoderScanStep carries one SSE frame read or terminal scanner status from
// qoderFrameScanner to its owning reader goroutine.
type qoderScanStep struct {
	// frame, err, and ok encode one reader.Scan outcome: ok is true with nil err
	// when frame holds a scanned SSE event, whereas ok is false at clean EOF or
	// alongside a non-nil scanner err.
	frame sse.Frame // scanned SSE frame when ok is true
	err   error     // scanner I/O or line-limit failure
	ok    bool      // true when frame holds a newly scanned event
}

// qoderFrameScanner steps sse.Reader one frame at a time on demand so normal
// stream completion and frame-level errors stop scanning before resp.Body closes
// while blocked reads still unblock on context cancellation.
type qoderFrameScanner struct {
	// wantNext, out, stop, done, and inFlight coordinate single-step SSE reads:
	// the owner sends on wantNext, sets inFlight until out delivers, and closes
	// stop during close while the scanner goroutine closes done on exit.
	wantNext chan struct{}      // unbuffered request token for one scan step
	out      chan qoderScanStep // unbuffered channel delivering the completed step
	stop     chan struct{}      // owner-closed signal terminating a parked scanner
	done     chan struct{}      // scanner-closed signal confirming goroutine exit
	inFlight bool               // true while a requested Scan step awaits out
}

// ReadConvertedStreaming reads a Qoder COSY SSE response stream through
// opts.Exchange.Stream, stages leading non-semantic frames until semantic
// progress or normal completion arrives, and writes client SSE frames through c.
// The supplied resp.Body is always closed before ReadConvertedStreaming returns.
//
// When downstream client writes fail mid-stream, ReadConvertedStreaming stops
// further client emission and continues draining upstream frames within ctx to
// capture final billing usage. Pre-semantic errors discard staged frames and
// preserve wrapped *APIError classifications for refresh or failover, while
// post-semantic failures close open client blocks and route their terminal SSE
// error frame through opts.WriteRawTerminalSSE when configured.
func ReadConvertedStreaming(
	ctx context.Context,
	c *upstream.OutputContext,
	resp *http.Response,
	opts ConvertedResponseOptions,
) (result *QoderConvertedResult, err error) {
	if resp == nil || resp.Body == nil {
		return nil, errors.New("qoder response body is nil")
	}
	if opts.Exchange == nil {
		CloseQoderResponse(resp)
		return nil, errors.New("qoder conversion exchange is nil")
	}
	if ctx == nil {
		if resp.Request != nil {
			ctx = resp.Request.Context()
		} else {
			ctx = context.Background()
		}
	}

	scanner := newQoderFrameScanner(resp.Body)
	defer scanner.close(resp)
	defer func() {
		snap := upstream.FinalizeExchangeConversion(ctx, opts.Exchange)
		if result != nil {
			result.ProtocolConversion = snap
		}
	}()

	stream := opts.Exchange.Stream()
	logLosses := newQoderLossLogger(opts.RequestID)
	d := delivery.New(c, opts.Exchange, stream, delivery.Options{
		CommitHeadersBeforeRawTerminal: true,
		PrepareHeaders: func() {
			delivery.WriteStandardSSEHeaders(c, opts.RequestID, false, nil)
		},
		CommittedSSE:            opts.CommittedSSE,
		WriteLocalTerminalError: opts.WriteLocalTerminalError,
		WriteRawTerminalSSE:     delivery.WrapRawTerminalSSE(opts.WriteRawTerminalSSE),
		OnDisconnect: func(error) {
			logging.L().Info("qoder converted stream: client disconnected, continuing to drain upstream for billing",
				zap.String("request_id", opts.RequestID),
			)
		},
		OnLosses: logLosses,
	})

	emitPreOutputCommittedTerminalError := func(cause error) {
		if !d.IsSSECommitted() || opts.WriteLocalTerminalError == nil {
			return
		}
		// Leave early keepalive-committed SSE streams untouched on pre-semantic
		// refreshable or switchable errors when outer gateway orchestration will
		// attempt credential refresh or provider failover first.
		if opts.DeferRetryableCommittedError && ctx.Err() == nil && (MayRefreshAttempt(cause) || MaySwitchAttempt(cause)) {
			return
		}
		status, errType, code, msg := classifyQoderLocalTerminalError(cause)
		opts.WriteLocalTerminalError(status, errType, code, msg)
	}

	finishFailure := func(closingFrames []sse.Frame, cause error) (*QoderConvertedResult, error) {
		summary := stream.Summary()
		if d.Started() {
			d.WriteClosingErrorFrames(closingFrames, nil)
			return qoderResultFromSummary(summary, true, d.Disconnected()), cause
		}
		d.DiscardStaged()
		emitPreOutputCommittedTerminalError(cause)
		return &QoderConvertedResult{UpstreamResponseModel: summary.Model}, cause
	}

	var readErr error
	for {
		step, ctxErr := scanner.next(ctx)
		if ctxErr != nil {
			readErr = ctxErr
			break
		}
		if step.err != nil {
			readErr = step.err
			break
		}
		if !step.ok {
			break
		}

		// Keep draining upstream SSE frames after downstream client disconnect so
		// final billing usage settles without encoding further client frames.
		if !d.Disconnected() {
			batch, wErr := stream.Write(step.frame)
			if wErr != nil {
				readErr = translateProtocolQoderError(wErr)
				break
			}
			d.StageOrWrite(batch)
		} else if dErr := stream.Drain(step.frame); dErr != nil && strings.Contains(dErr.Error(), "invalid SSE usage JSON") {
			readErr = translateProtocolQoderError(dErr)
			break
		}

		if stream.Summary().Terminated {
			break
		}
	}

	if d.Disconnected() {
		// Finalize converter loss accounting on a disconnected client while
		// suppressing downstream terminal error writes.
		_, _ = stream.Close(errors.New("client disconnected"))
		d.LogLosses()
		summary := stream.Summary()
		if readErr != nil {
			return qoderResultFromSummary(summary, d.Started() || summary.HasContent, true), readErr
		}
		return qoderResultFromSummary(summary, true, true), nil
	}

	if readErr != nil {
		// Ignore secondary Close errors after a read failure so open blocks flush
		// (when started) and accumulated Losses commit onto opts.Exchange.
		closingFrames, _ := stream.Close(readErr)
		d.LogLosses()
		return finishFailure(closingFrames, readErr)
	}

	tailFrames, closeErr := stream.Close(nil)
	d.LogLosses()
	if closeErr != nil {
		return finishFailure(tailFrames, translateProtocolQoderError(closeErr))
	}

	summary := stream.Summary()
	if summary.Err != nil {
		truncErr := errors.New(FirstNonEmptyQoder(summary.Err.Message, "qoder stream ended before terminal marker"))
		return finishFailure(tailFrames, truncErr)
	}

	d.StageOrWrite(tailFrames)
	summary = stream.Summary()
	return qoderResultFromSummary(summary, summary.HasContent, d.Disconnected()), nil
}

// ReadConvertedBuffered reads a Qoder COSY SSE response stream through
// opts.Exchange.Buffer, folds all decoded events into a single client JSON
// response body, and emits HTTP 200 application/json through sink. The supplied
// resp.Body is always closed before ReadConvertedBuffered returns.
//
// Upstream wrapped *APIError frames, malformed SSE payloads, silent truncations
// before a terminal marker, or context cancellations return an error before
// committing downstream JSON headers. Once upstream SSE folding and client JSON
// encoding succeed, downstream sink write failures mark ClientDisconnect while
// keeping Served=true so completed upstream generation settles accurately.
func ReadConvertedBuffered(
	ctx context.Context,
	sink upstream.OutputSink,
	resp *http.Response,
	opts ConvertedResponseOptions,
) (result *QoderConvertedResult, err error) {
	if resp == nil || resp.Body == nil {
		return nil, errors.New("qoder response body is nil")
	}
	if opts.Exchange == nil {
		CloseQoderResponse(resp)
		return nil, errors.New("qoder conversion exchange is nil")
	}
	if ctx == nil {
		if resp.Request != nil {
			ctx = resp.Request.Context()
		} else {
			ctx = context.Background()
		}
	}

	scanner := newQoderFrameScanner(resp.Body)
	defer scanner.close(resp)
	defer func() {
		snap := upstream.FinalizeExchangeConversion(ctx, opts.Exchange)
		if result != nil {
			result.ProtocolConversion = snap
		}
	}()

	buf := opts.Exchange.Buffer()
	logLosses := newQoderLossLogger(opts.RequestID)
	abortBuffered := func(cause error) (*QoderConvertedResult, error) {
		// Ignore secondary Buffer.Close errors during abort cleanup so conversion
		// losses commit onto opts.Exchange without masking the primary stream failure.
		_, _ = buf.Close(cause)
		delivery.LogLosses(opts.Exchange, logLosses)
		return &QoderConvertedResult{
			UpstreamResponseModel: buf.Summary().Model,
		}, cause
	}

	for {
		step, ctxErr := scanner.next(ctx)
		if ctxErr != nil {
			return abortBuffered(ctxErr)
		}
		if step.err != nil {
			return abortBuffered(step.err)
		}
		if !step.ok {
			break
		}

		if wErr := buf.Write(step.frame); wErr != nil {
			return abortBuffered(translateProtocolQoderError(wErr))
		}

		if buf.Summary().Terminated {
			break
		}
	}

	responseBody, err := buf.Close(nil)
	delivery.LogLosses(opts.Exchange, logLosses)
	summary := buf.Summary()
	if err != nil {
		return &QoderConvertedResult{
			UpstreamResponseModel: summary.Model,
		}, translateProtocolQoderError(err)
	}

	out := qoderResultFromSummary(summary, true, false)
	header := http.Header{
		"Content-Type": []string{"application/json; charset=utf-8"},
	}
	if opts.RequestID != "" {
		header.Set("x-request-id", opts.RequestID)
	}
	// Preserve Served and observed billing usage when downstream JSON emission
	// fails after upstream generation and encoding have already completed.
	if writeErr := sink.Begin(upstream.OutputHead{Status: http.StatusOK, Header: header}); writeErr != nil {
		out.ClientDisconnect = true
	} else if writeErr = sink.Emit(upstream.OutputEvent{
		Data:           responseBody,
		Semantic:       true,
		CommitForRetry: true,
		Terminal:       true,
	}); writeErr != nil {
		out.ClientDisconnect = true
	}
	return out, nil
}

// newQoderFrameScanner starts a background step-driven SSE frame reader over
// body using upstream.DefaultSSELineLimit. Callers own shutting down the goroutine and
// closing the response body through close when reading finishes.
func newQoderFrameScanner(body io.Reader) *qoderFrameScanner {
	s := &qoderFrameScanner{
		wantNext: make(chan struct{}),
		out:      make(chan qoderScanStep),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	// Park between reader.Scan steps on wantNext and stop so frame-level errors
	// and [DONE] markers halt reads before close invokes resp.Body.Close.
	go func() {
		defer close(s.done)
		reader := sse.NewReaderLimit(body, upstream.DefaultSSELineLimit)
		for {
			select {
			case <-s.stop:
				return
			case <-s.wantNext:
			}
			if reader.Scan() {
				f := reader.Frame()
				step := qoderScanStep{
					frame: sse.Frame{
						Event: f.Event,
						Data:  bytes.Clone(f.Data),
					},
					ok: true,
				}
				select {
				case s.out <- step:
				case <-s.stop:
					return
				}
				continue
			}
			var scanErr error
			if err := reader.Err(); err != nil {
				if errors.Is(err, sse.ErrFrameTooLarge) {
					scanErr = fmt.Errorf("SSE event exceeds max line size (%d bytes): %w", upstream.DefaultSSELineLimit, err)
				} else {
					scanErr = err
				}
			}
			select {
			case s.out <- qoderScanStep{err: scanErr, ok: false}:
			case <-s.stop:
			}
			return
		}
	}()
	return s
}

// next requests one SSE frame scan step from the background reader goroutine
// and returns the scanned frame, EOF status, or context cancellation error.
// Callers invoke next serially from the owning response-reader goroutine until
// step.ok is false, step.err is non-nil, or an explicit Qoder done marker arrives.
//
// Sending on wantNext marks inFlight true until the matching step arrives from
// out. When ctx cancels while reader.Scan is blocked on a live network or pipe
// stream, inFlight remains true so close closes resp.Body first to unblock the
// read instead of waiting on a blocked scanner goroutine.
func (s *qoderFrameScanner) next(ctx context.Context) (qoderScanStep, error) {
	select {
	case <-ctx.Done():
		return qoderScanStep{}, ctx.Err()
	case s.wantNext <- struct{}{}:
		s.inFlight = true
	}
	select {
	case step := <-s.out:
		s.inFlight = false
		return step, nil
	case <-ctx.Done():
		return qoderScanStep{}, ctx.Err()
	}
}

// close terminates the scanner goroutine and closes resp.Body once. When no
// scan step is in flight, close waits for the parked goroutine to exit before
// closing resp.Body so synchronous non-thread-safe test readers never race.
func (s *qoderFrameScanner) close(resp *http.Response) {
	close(s.stop)
	if s.inFlight {
		// Close resp.Body first when next exited via ctx.Done while reader.Scan was
		// blocked on a pipe or network socket so the read unblocks immediately.
		CloseQoderResponse(resp)
		return
	}
	<-s.done
	CloseQoderResponse(resp)
}

// qoderResultFromSummary projects a detached convert.Summary into a
// QoderConvertedResult without re-parsing raw SSE usage frames.
func qoderResultFromSummary(summary convert.Summary, served, disconnected bool) *QoderConvertedResult {
	return &QoderConvertedResult{
		Usage:                 summary.Usage.ToTokenUsage(),
		HasUsage:              summary.UsageState == protocol.UsageValid,
		Served:                served,
		UpstreamResponseModel: summary.Model,
		ClientDisconnect:      disconnected,
	}
}

// classifyQoderLocalTerminalError maps a pre-semantic Qoder failure onto an
// intended HTTP status, client error type, optional error code, and sanitized
// message for untimed terminal SSE error emission. Nil or unrecognized errors
// fall back to a generic 502 upstream_error classification, while deadlines map
// to 504 timeout.
func classifyQoderLocalTerminalError(err error) (int, string, string, string) {
	if err == nil {
		return http.StatusBadGateway, "upstream_error", "", "Upstream request failed"
	}
	if reqErr, ok := errors.AsType[*RequestError](err); ok {
		return http.StatusBadRequest, "invalid_request_error", reqErr.Code, FirstNonEmptyQoder(reqErr.Message, "Invalid request")
	}
	if apiErr, ok := errors.AsType[*APIError](err); ok {
		msg := FirstNonEmptyQoder(apiErr.Message, "Qoder upstream request failed")
		switch {
		case apiErr.IsAgentLimit() || apiErr.StatusCode == http.StatusTooManyRequests:
			return http.StatusTooManyRequests, "rate_limit_error", apiErr.Code, msg
		case apiErr.IsEntitlementDenied() || apiErr.StatusCode == http.StatusForbidden:
			return http.StatusForbidden, "permission_error", apiErr.Code, msg
		case apiErr.StatusCode == http.StatusUnauthorized:
			return http.StatusBadGateway, "upstream_error", apiErr.Code, msg
		case apiErr.StatusCode >= 400 && apiErr.StatusCode < 500:
			return apiErr.StatusCode, "invalid_request_error", apiErr.Code, msg
		default:
			return http.StatusBadGateway, "upstream_error", apiErr.Code, msg
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, "upstream_error", "timeout", "Upstream request timed out"
	}
	return http.StatusBadGateway, "upstream_error", "", "Upstream request failed"
}

// newQoderLossLogger builds a debug-level loss reporter for delivery.LogLosses.
func newQoderLossLogger(requestID string) func(int, map[string]int) {
	return func(total int, _ map[string]int) {
		logging.L().Debug("qoder converted exchange losses",
			zap.String("request_id", requestID),
			zap.Int("loss_count", total),
		)
	}
}
