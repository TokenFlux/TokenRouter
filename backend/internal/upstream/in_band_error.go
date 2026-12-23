package upstream

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"strings"
)

// in_band_error.go carries protocol failures and selects the reader for a native response.

// replayBody keeps ownership of the original response while replaying the
// bytes inspected before a streaming client selects its upstream reader.
type replayBody struct {
	io.Reader
	io.Closer
}

// InBandError is a protocol failure inside a successful HTTP exchange. Keep
// the original payload for rule matching, never for the public error string.
type InBandError struct {
	Status int
	Body   []byte
	Cause  error
}

func (e *InBandError) Unwrap() error { return e.Cause }

func (e *InBandError) Error() string { return "upstream returned a protocol error" }

// JSONResponse distinguishes a unary document from a mislabeled live SSE
// stream without collecting the stream until EOF. Only ambiguous media
// types require a bounded lookahead. Keep all bytes for the selected reader.
func JSONResponse(resp *http.Response) bool {
	media, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	switch strings.ToLower(strings.TrimSpace(media)) {
	case "application/json", "application/problem+json", "text/plain", "":
	default:
		return false
	}
	if resp.Body == nil {
		return false
	}
	reader := bufio.NewReader(resp.Body)
	resp.Body = replayBody{Reader: reader, Closer: resp.Body}
	for n := 1; n <= reader.Size(); {
		prefix, err := reader.Peek(n)
		if err != nil {
			return false
		}
		if reader.Buffered() > len(prefix) {
			prefix, _ = reader.Peek(reader.Buffered())
		}
		trimmed := bytes.TrimLeft(prefix, " \t\r\n")
		if len(trimmed) > 0 {
			return trimmed[0] == '{' || trimmed[0] == '['
		}
		n = len(prefix) + 1
	}
	return false
}
