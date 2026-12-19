package openai

import (
	"bufio"
	"io"
	"strings"

	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// response_buffered.go provides SSE scanner, sentinel, terminal-event, and
// read-error helpers shared by compatibility Responses readers.

// CompatBufferedReadError retains a body-read cause for endpoint-specific
// recovery decisions.
type CompatBufferedReadError struct {
	cause error // underlying response read failure
}

// NewCompatSSEScanner returns a line scanner with a sixty-four-KiB initial
// buffer and maxLineSize growth limit. The initial buffer can already admit
// larger lines than a smaller supplied maximum; callers own the reader
// lifetime.
func NewCompatSSEScanner(r io.Reader, maxLineSize int) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	// Start with storage sized for ordinary SSE lines before scanner growth.
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	return scanner
}

// IsCompatResponsesTerminalEvent reports whether the trimmed name ends a
// Responses exchange.
func IsCompatResponsesTerminalEvent(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "response.completed", "response.done", "response.incomplete", "response.failed", "response.cancelled", "response.canceled", "error":
		return true
	default:
		return false
	}
}

// IsCompatDoneSentinelLine reports whether one SSE data line carries the DONE
// marker.
func IsCompatDoneSentinelLine(line string) bool {
	payload, ok := wire.ExtractSSEDataLine(line)
	return ok && strings.TrimSpace(payload) == "[DONE]"
}

// Error returns the message of this buffered read failure cause.
func (e *CompatBufferedReadError) Error() string { return e.cause.Error() }

// Unwrap returns the buffered read cause for typed error inspection.
func (e *CompatBufferedReadError) Unwrap() error { return e.cause }

// CompatTerminalResponse prefers the event response or synthesizes a failed
// response for bare error events. Nil events and other event types return nil;
// missing error text receives the fixed upstream-failure message.
func CompatTerminalResponse(event *wire.ResponsesStreamEvent, payload []byte) *wire.ResponsesResponse {
	if event == nil {
		return nil
	}
	if event.Response != nil {
		return event.Response
	}
	switch strings.TrimSpace(event.Type) {
	case "response.failed", "error":
		message := ExtractOpenAISSEErrorMessage(payload)
		if message == "" {
			message = "Upstream response failed"
		}
		return &wire.ResponsesResponse{
			Status: "failed",
			Error:  &wire.ResponsesError{Code: event.Code, Message: message},
		}
	default:
		return nil
	}
}
