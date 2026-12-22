package anthropic

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	logger "github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// stream_passthrough.go forwards API-key SSE lines and collects usage through
// downstream write failures.
// API-key SSE passthrough consumes upstream heartbeats and sends business
// lines while parsing their usage for
// local accounting. The first nonempty data payload supplies legacy arrival
// timing, so an initial message_start can establish that timestamp before any
// semantic content appears.
//
// Scanner reads and downstream writes use a bounded channel. A full channel
// pauses further scans until the loop receives a line. Read timestamps govern
// the idle limit independently of downstream HTTP heartbeat activity. A failed client
// write stops further delivery but leaves upstream parsing active for final
// usage. message_stop or DONE provides completion evidence; EOF or read failure
// before that evidence returns accumulated state with an error. The reader
// signals the scanner to stop delivering on return, and its caller closes the
// body to unblock any remaining transport read.

// sseLineScanEvent carries one verbatim SSE line or read error from the
// pooled passthrough line scanner to a native Anthropic streaming loop.
type sseLineScanEvent struct {
	line string // upstream scanner line text without trailing newline
	err  error  // upstream scanner read failure
}

// StreamResponsePassthrough forwards API-key SSE lines and returns parsed
// usage and client-disconnect state. Callers provide a
// serialized output context with flushing support and close resp.Body after
// use. Nonpositive MaxLineSize uses the shared default; nonpositive timer
// settings disable those timer paths.
//
// Data lines are observed before delivery and feed the compatible usage parser.
// A write failure leaves upstream reads active, while idle timeout or
// incomplete terminal evidence returns partial usage. The HTTP boundary supplies
// downstream keepalives without changing this reader's upstream activity clock.
// A terminal observation allows later EOF or read error to complete successfully.
// The shared body observer records upstream arrivals independently of line forwarding,
// so converter output and downstream buffering cannot establish upstream latency.
func StreamResponsePassthrough(
	ctx context.Context,
	resp *http.Response,
	c *upstream.OutputContext,
	options StreamOptions,
	startTime time.Time,
	model string,
) (*StreamResult, error) {
	if options.UpdateWindow != nil {
		options.UpdateWindow(ctx, resp.Header)
	}

	if options.WriteHeaders != nil {
		options.WriteHeaders(c.Writer.Header(), resp.Header)
	}

	contentType := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if contentType == "" {
		contentType = "text/event-stream"
	}
	c.Header("Content-Type", contentType)
	if c.Writer.Header().Get("Cache-Control") == "" {
		c.Header("Cache-Control", "no-cache")
	}
	if c.Writer.Header().Get("Connection") == "" {
		c.Header("Connection", "keep-alive")
	}
	c.Header("X-Accel-Buffering", "no")
	if v := resp.Header.Get("x-request-id"); v != "" {
		c.Header("x-request-id", v)
	}

	w := c.Writer
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, errors.New("streaming not supported")
	}

	usage := &protocol.TokenUsage{}

	clientDisconnected := false
	sawTerminalEvent := false

	maxLineSize := options.MaxLineSize
	if maxLineSize <= 0 {
		maxLineSize = upstream.DefaultSSELineLimit
	}
	var lastReadAt atomic.Int64
	events, stopScanner := startSSELineScanner(resp.Body, maxLineSize, &lastReadAt)
	// Signal the scanner to stop channel delivery when processing returns. A
	// blocked body read still relies on caller-owned closure, and buffer return
	// waits for that goroutine's exit.
	defer stopScanner()

	streamInterval := options.Interval
	var intervalTimer *time.Timer
	if streamInterval > 0 {
		intervalTimer = time.NewTimer(streamInterval)
		defer intervalTimer.Stop()
	}
	var intervalCh <-chan time.Time
	if intervalTimer != nil {
		intervalCh = intervalTimer.C
	}
	// Dequeuing a line restarts interval delivery while the scanner timestamp
	// remains the idle authority. Stop and drain prior timer delivery before
	// reset so an old tick does not carry forward.
	resetIntervalTimer := func() {
		if intervalTimer == nil {
			return
		}
		if !intervalTimer.Stop() {
			select {
			case <-intervalTimer.C:
			default:
			}
		}
		intervalTimer.Reset(streamInterval)
	}

	var errorEvent bool
	var heartbeatFilter upstream.SSEHeartbeatLineFilter
	// Filtered lines retain their delimiters; only complete forwarded frames flush.
	// A write failure stops delivery while the scanner continues collecting usage.
	writeFilteredLines := func(lines [][]byte) {
		for _, raw := range lines {
			if clientDisconnected {
				return
			}
			if _, err := w.Write(RestoreToolNamesInMessagesPayload(raw, options.ToolNames)); err != nil {
				clientDisconnected = true
				logger.LegacyPrintf("service.gateway", "[Anthropic passthrough] Client disconnected during streaming, continue draining upstream for usage: provider=%d", options.ProviderID)
				return
			}
			if string(raw) == "\n" {
				flusher.Flush()
			}
		}
	}

	for {
		select {
		case ev, ok := <-events:
			if !ok {
				writeFilteredLines(heartbeatFilter.Flush())
				if !clientDisconnected {
					flusher.Flush()
				}
				// EOF completes successfully only when terminal evidence was
				// already seen. An incomplete stream retains its usage and
				// disconnect state, with elapsed idle failure selected for the
				// disconnected timeout case.
				if !sawTerminalEvent {
					if clientDisconnected && streamInterval > 0 {
						lastRead := time.Unix(0, lastReadAt.Load())
						if time.Since(lastRead) >= streamInterval {
							return &StreamResult{Usage: usage, ClientDisconnect: true}, fmt.Errorf("stream usage incomplete after timeout")
						}
					}
					return &StreamResult{Usage: usage, ClientDisconnect: clientDisconnected}, fmt.Errorf("stream usage incomplete: missing terminal event")
				}
				return &StreamResult{Usage: usage, ClientDisconnect: clientDisconnected}, nil
			}
			if ev.err != nil {
				writeFilteredLines(heartbeatFilter.Flush())
				// A terminal marker was observed before this read error. Retain
				// the collected completed result, because that later scanner
				// failure does not remove the earlier completion evidence.
				if sawTerminalEvent {
					return &StreamResult{Usage: usage, ClientDisconnect: clientDisconnected}, nil
				}
				// A client write failure left upstream reads active for
				// accounting. When the scanner also fails, return accumulated
				// usage with that disconnected error so the partial result
				// stays available.
				if clientDisconnected {
					return &StreamResult{Usage: usage, ClientDisconnect: true}, fmt.Errorf("stream usage incomplete after disconnect: %w", ev.err)
				}
				// Context interruption before terminal evidence can leave final
				// usage absent. Retain earlier counters and wrap the
				// cancellation error with a disconnect marker for attempt
				// completion handling.
				if errors.Is(ev.err, context.Canceled) || errors.Is(ev.err, context.DeadlineExceeded) {
					return &StreamResult{Usage: usage, ClientDisconnect: true}, fmt.Errorf("stream usage incomplete: %w", ev.err)
				}
				// An oversized Scanner token cannot provide another complete
				// usage line. Keep previously accumulated observations and
				// return the scan failure for caller handling of that
				// incomplete response.
				if errors.Is(ev.err, bufio.ErrTooLong) {
					logger.LegacyPrintf("service.gateway", "[Anthropic passthrough] SSE line too long: provider=%d max_size=%d error=%v", options.ProviderID, maxLineSize, ev.err)
					return &StreamResult{Usage: usage}, ev.err
				}
				return &StreamResult{Usage: usage}, fmt.Errorf("stream read error: %w", ev.err)
			}
			resetIntervalTimer()

			line := ev.line
			if name, ok := strings.CutPrefix(line, "event:"); ok && strings.TrimSpace(name) == "error" {
				errorEvent = true
				continue
			}
			if errorEvent && strings.TrimSpace(line) == "" {
				return &StreamResult{Usage: usage, ClientDisconnect: clientDisconnected}, &StreamErrorEventError{}
			}
			if data, ok := ExtractSSEDataLine(line); ok {
				if errorEvent || gjson.Get(data, "type").String() == "error" {
					return &StreamResult{Usage: usage, ClientDisconnect: clientDisconnected}, &StreamErrorEventError{RawData: data}
				}
				observation := wire.ObserveEvent(data)
				if options.Observe != nil {
					options.Observe(observation)
				}
				c.NextEvent(observation.Semantic, observation.Terminal)
				trimmed := strings.TrimSpace(data)
				if StreamEventIsTerminal("", trimmed) {
					sawTerminalEvent = true
				}
				// Legacy arrival time can start at message metadata rather than
				// content. Record it for the first nonempty non-DONE data line
				// while semantic observation continues using its separate
				// evidence flag.

				// Compatible usage parsing can reconcile prompt totals and
				// cache aliases while passthrough forwards the original line.
				// Keep that local accounting normalization independent of
				// client JSON presentation.
				wire.ParseSSEUsagePassthrough(data, usage)
				if options.ObserveState != nil {
					options.ObserveState(usage)
				}
			} else {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "event:") && StreamEventIsTerminal(strings.TrimSpace(strings.TrimPrefix(trimmed, "event:")), "") {
					sawTerminalEvent = true
				}
			}

			// A failed line or newline write ends further client delivery,
			// while the loop continues reading usage. Flush at blank lines so
			// successful output reaches complete frame boundaries during ordinary delivery.
			writeFilteredLines(heartbeatFilter.Push([]byte(line + "\n")))

		case <-intervalCh:
			lastRead := time.Unix(0, lastReadAt.Load())
			if elapsed := time.Since(lastRead); elapsed < streamInterval {
				// The scanner can read after the interval timer was scheduled
				// but before its tick is handled. Wait the remaining idle
				// duration so timeout follows that latest successful read.
				intervalTimer.Reset(streamInterval - elapsed)
				continue
			}
			if clientDisconnected {
				return &StreamResult{Usage: usage, ClientDisconnect: true}, fmt.Errorf("stream usage incomplete after timeout")
			}
			logger.LegacyPrintf("service.gateway", "[Anthropic passthrough] Stream data interval timeout: provider=%d model=%s interval=%s", options.ProviderID, model, streamInterval)
			if options.OnTimeout != nil {
				options.OnTimeout(ctx, model)
			}
			return &StreamResult{Usage: usage}, fmt.Errorf("stream data interval timeout")
		}
	}
}

// startSSELineScanner reads verbatim lines from body using a pooled 64 KiB
// initial buffer (with growth capped at maxLineSize) so native passthrough
// streams preserve unknown fields and exact data spacing while feeding
// upstream.SSEHeartbeatLineFilter. It stores each completed scan timestamp in
// lastReadAt and returns the event channel plus a stop function; callers still
// close body to unblock any pending Read and return the pooled buffer.
func startSSELineScanner(body io.Reader, maxLineSize int, lastReadAt *atomic.Int64) (<-chan sseLineScanEvent, func()) {
	scanner := bufio.NewScanner(body)
	// The pooled initial buffer keeps its 64 KiB capacity even when maxLineSize
	// is smaller; maxLineSize bounds subsequent scanner growth.
	scanBuf := httpclient.GetSSEScannerBuf64K()
	scanner.Buffer(scanBuf[:0], maxLineSize)

	events := make(chan sseLineScanEvent, 16)
	done := make(chan struct{})
	lastReadAt.Store(time.Now().UnixNano())
	go func(buf *httpclient.SSEScannerBuf64K) {
		defer httpclient.PutSSEScannerBuf64K(buf)
		defer close(events)
		for scanner.Scan() {
			lastReadAt.Store(time.Now().UnixNano())
			select {
			case events <- sseLineScanEvent{line: scanner.Text()}:
			case <-done:
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case events <- sseLineScanEvent{err: err}:
			case <-done:
			}
		}
	}(scanBuf)
	return events, func() { close(done) }
}

// ExtractSSEDataLine returns the payload after an exact leading data: prefix.
// It removes subsequent spaces and tabs while retaining the remaining bytes;
// other lines return an empty payload and false.
func ExtractSSEDataLine(line string) (string, bool) {
	if !strings.HasPrefix(line, "data:") {
		return "", false
	}
	start := len("data:")
	for start < len(line) {
		if line[start] != ' ' && line[start] != '\t' {
			break
		}
		start++
	}
	return line[start:], true
}
