package upstream

import (
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
)

// InBandError is a protocol failure inside a successful HTTP exchange. Keep
// the original payload for rule matching, never for the public error string.
type InBandError struct {
	Status int
	Body   []byte
	Cause  error
}

func (e *InBandError) Unwrap() error { return e.Cause }

func (e *InBandError) Error() string { return "upstream returned a protocol error" }

// HasErrorObject distinguishes a top-level failure from error:null, nested
// tool results and text that merely mentions an error.
func HasErrorObject(body []byte) bool {
	return gjson.GetBytes(body, "error").IsObject() && gjson.ValidBytes(body)
}

// JSONResponse reports a declared unary response to a streaming request.
// Use the normal bounded JSON reader before any downstream stream headers.
// Missing or unrelated MIME types retain the requested transport.
func JSONResponse(resp *http.Response) bool {
	media, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	switch strings.ToLower(strings.TrimSpace(media)) {
	case "application/json", "application/problem+json":
		return true
	}
	return false
}
