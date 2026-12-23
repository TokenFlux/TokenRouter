package openai

import (
	"io"
	"net/http"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// chat_delivery.go separates original Chat frame evidence from downstream
// rewriting. A failed frame can still carry the last cumulative usage.

// chatEvidence owns terminal and receipt observations for one exchange.
type chatEvidence struct {
	usage    wire.ForwardUsage
	state    protocol.UsageState
	terminal wire.RawStreamTerminalState
	rejected *upstream.InBandError
}

// chatDelivery stages the preamble until refusal handling releases it.
// Once the first write is attempted, a short write cannot reopen replay.
type chatDelivery struct {
	out          *upstream.OutputContext
	headers      func()
	detector     *ChatSilentRefusalDetector
	pending      []string
	pendingBytes int // bounded preamble, independent of stream duration
	started      bool
	disconnected bool
}

// observe accepts a complete frame before its event header can be sent.
// A trailing valid zero is distinct from missing or invalid counters.
func (e *chatEvidence) observe(frame string, observe func([]byte, string)) ([]string, bool) {
	wire.ForEachOpenAISSEFrame(frame, func(kind string, data []byte) {
		if upstream.IsSSEHeartbeatEvent(kind, string(data)) {
			return
		}
		if u, state := wire.ReadChatUsage(string(data)); state != protocol.UsageMissing && state >= e.state {
			e.state = state
			if u != nil {
				e.usage = *u
			}
		}
		if e.rejected != nil {
			return
		}
		if kind == "error" || protocol.HasErrorObject(data) {
			failure := ClassifyStreamFailure(data, ExtractOpenAISSEErrorMessage(data))
			e.rejected = &upstream.InBandError{Status: failure.Status, Body: data}
			return
		}
		e.terminal.ObserveDataLine(string(data))
		observe(data, wire.OpenAIChatCompletionServiceTierEventType(data))
	})
	var lines []string
	var event string
	done := false
	for line := range strings.SplitSeq(frame, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if name, ok := wire.ExtractSSEEventLine(line); ok {
			event = name
		}
		if data, ok := wire.ExtractSSEDataLine(line); ok && strings.TrimSpace(data) == "[DONE]" {
			e.terminal.ObserveDataLine("[DONE]")
			done = true
		}
		if line != "" && !strings.HasPrefix(line, ":") {
			lines = append(lines, line)
		}
	}
	if e.rejected == nil && event == "error" {
		e.rejected = &upstream.InBandError{Status: http.StatusBadGateway}
	}
	return lines, done
}

func (d *chatDelivery) send(lines []string, transform func(string) string) error {
	if d.disconnected || len(lines) == 0 {
		return nil
	}
	var filter upstream.SSEHeartbeatLineFilter
	for _, line := range append(lines, "") {
		for _, raw := range filter.Push([]byte(line + "\n")) {
			text := strings.TrimSuffix(string(raw), "\n")
			d.detector.ObserveSSELine(text)
			line := wire.StripEmptyChatToolCallIdentityFromSSELine(transform(text))
			d.pending = append(d.pending, line)
			d.pendingBytes += len(line) + 1
		}
	}
	if d.started || d.detector.ShouldReleaseClientOutput() {
		d.flush()
	} else if d.pendingBytes > OpenAIFirstOutputStageMaxBytes {
		return ErrOpenAIFirstOutputStageLimit
	}
	return nil
}

func (d *chatDelivery) flush() {
	if d.disconnected || len(d.pending) == 0 {
		return
	}
	if !d.started {
		d.headers()
		d.started = true
	}
	for _, line := range d.pending {
		if n, err := io.WriteString(d.out.Writer, line+"\n"); err != nil || n != len(line)+1 {
			d.disconnected = true
			break
		}
	}
	d.pendingBytes = 0
	clear(d.pending)
	d.pending = d.pending[:0]
	if !d.disconnected {
		d.out.Writer.Flush()
	}
}
