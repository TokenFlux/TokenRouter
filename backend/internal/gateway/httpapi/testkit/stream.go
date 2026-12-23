package testkit

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

// stream.go exercises HTTP middleware and protocol exchanges with a virtual clock.

// RunStream binds a protocol and stream intent to a request, then runs the
// supplied Gin middleware for the handler's full lifetime inside synctest.
func RunStream(t *testing.T, path string, p protocol.ProtocolID, agent string, stream bool, stages, heartbeat gin.HandlerFunc, handle func(*testing.T, *gin.Context, *httptest.ResponseRecorder)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		rec := httptest.NewRecorder()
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
