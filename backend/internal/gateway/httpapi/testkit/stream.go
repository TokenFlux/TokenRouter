package testkit

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// FailedWriter models disconnection after response headers.
type FailedWriter struct{ gin.ResponseWriter }

// RoundTripFunc supplies an in-memory HTTP exchange.
type RoundTripFunc func(*http.Request) (*http.Response, error)

// StreamRecorder synchronizes live observations with writes made by a
// background heartbeat. Direct recorder access is reserved for joined writers.
type StreamRecorder struct {
	*httptest.ResponseRecorder
	mu sync.Mutex
}

// stream.go exercises HTTP middleware and protocol exchanges with a virtual clock.

// RunStream binds a protocol and stream intent to a request, then runs the
// supplied Gin middleware for the handler's full lifetime inside synctest.
func RunStream(t *testing.T, path string, p protocol.ProtocolID, agent string, stream bool, stages, heartbeat gin.HandlerFunc, handle func(*testing.T, *gin.Context, *StreamRecorder)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		rec := NewStreamRecorder()
		engine := gin.New()
		engine.POST(path, stages, heartbeat, func(c *gin.Context) {
			c.Request = c.Request.WithContext(requeststate.WithClientProtocol(c.Request.Context(), p))
			timing.StagesFromContext(c.Request.Context()).SetStream(stream)
			handle(t, c, rec)
		})
		req := httptest.NewRequest(http.MethodPost, path, nil)
		if agent != "" {
			req.Header.Set("User-Agent", agent)
		}
		engine.ServeHTTP(rec, req)
	})
}

// Write reports that the downstream pipe is closed.
func (w FailedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// RoundTrip calls the configured transport.
func (f RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// AssertSSEBody verifies that every non-blank line in body is
// valid SSE syntax with parseable JSON payloads, catching trailing raw JSON.
func AssertSSEBody(t *testing.T, body string) {
	t.Helper()
	for line := range strings.SplitSeq(body, "\n") {
		if line == "" || strings.HasPrefix(line, ":") || strings.HasPrefix(line, "event: ") {
			continue
		}
		require.True(t, strings.HasPrefix(line, "data: "), "expected SSE framing, found raw line %q in %q", line, body)
		payload := strings.TrimPrefix(line, "data: ")
		require.True(t, json.Valid([]byte(payload)), "SSE data line must hold valid JSON: %q", payload)
	}
}

// NewStreamRecorder returns a recorder with no accepted response bytes.
func NewStreamRecorder() *StreamRecorder {
	return &StreamRecorder{ResponseRecorder: httptest.NewRecorder()}
}

// Write appends a complete byte slice before exposing it to snapshots.
func (r *StreamRecorder) Write(data []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ResponseRecorder.Write(data)
}

// WriteString serializes the string fast path with byte writes and snapshots.
func (r *StreamRecorder) WriteString(data string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ResponseRecorder.WriteString(data)
}

// Flush publishes the recorder's flush flag under the same lock as the body.
func (r *StreamRecorder) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ResponseRecorder.Flush()
}

// Snapshot returns a stable view of the delivered payload and flush flag.
func (r *StreamRecorder) Snapshot() (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.Body.String(), r.Flushed
}

// Text returns the payload delivered so far, including waiting frames.
func (r *StreamRecorder) Text() string {
	text, _ := r.Snapshot()
	return text
}
