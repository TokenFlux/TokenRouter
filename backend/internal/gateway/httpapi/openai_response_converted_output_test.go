package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
)

// TestConvertedOptions_PreCommittedSSEEmitsUntimedProtocolTerminalError checks
// WriteLocalTerminalError across Messages, Responses, and Chat clients after a
// waiting SSE heartbeat has committed HTTP 200. Each client receives its native
// terminal SSE error frame (synthetic response.failed on Responses) and marks
// TerminalSSEDelivered so outer attempt wrappers suppress duplicate errors.
func TestConvertedOptions_PreCommittedSSEEmitsUntimedProtocolTerminalError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name     string              // test case name
		path     string              // request URL path
		source   protocol.ProtocolID // client protocol ID
		expected string              // expected SSE substring
	}{
		{
			name:     "messages client receives event error",
			path:     "/v1/messages",
			source:   protocol.ProtocolAnthropicMessages,
			expected: "event: error\ndata: {\"error\":{\"message\":\"upstream boom\",\"type\":\"api_error\"},\"type\":\"error\"}",
		},
		{
			name:     "responses client receives synthetic response.failed",
			path:     "/v1/responses",
			source:   protocol.ProtocolOpenAIResponses,
			expected: "event: response.failed\ndata: {\"type\":\"response.failed\"",
		},
		{
			name:     "chat client receives generic sse error",
			path:     "/v1/chat/completions",
			source:   protocol.ProtocolOpenAIChatCompletions,
			expected: "event: error\ndata: {\"error\":{\"code\":\"server_error\",\"message\":\"upstream boom\",\"type\":\"upstream_error\"}}",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, nil)
			c.Writer.Header().Set("Content-Type", "text/event-stream")
			c.Writer.WriteHeader(http.StatusOK)
			c.Writer.WriteHeaderNow()

			out := &OpenAIResponseOutput{}
			prov := &gatewayprovider.ExecutionProvider{
				Record: providercore.Record{ID: 55, Platform: "openai", Type: "apikey"},
			}
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"X-Request-Id": []string{"req-123"}}}

			opts := out.ConvertedOptions(c, prov, resp, tc.source, "gpt-5.4", "gpt-5.4", "gpt-5.4", 128)
			require.True(t, opts.CommittedSSE())
			opts.WriteError(http.StatusBadGateway, opts.DefaultErrorType, "server_error", "upstream boom")

			require.True(t, TerminalSSEDelivered(c))
			require.Contains(t, rec.Body.String(), tc.expected)
		})
	}
}
