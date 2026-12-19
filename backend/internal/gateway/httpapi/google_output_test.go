package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// google_output_test.go verifies that GoogleOutput.ReadBody formats oversized
// upstream response errors according to the inbound client protocol.

// TestGoogleOutputReadBodySelectsProtocolOversizeError checks default/Google,
// Anthropic Messages, and OpenAI oversize responses when the upstream body
// exceeds limit.
func TestGoogleOutputReadBodySelectsProtocolOversizeError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source protocol.ProtocolID
		assert func(t *testing.T, body []byte)
	}{
		{
			name:   "default google envelope",
			source: "",
			assert: func(t *testing.T, body []byte) {
				require.Equal(t, int64(http.StatusBadGateway), gjson.GetBytes(body, "error.code").Int())
				require.Equal(t, httpx.HTTPStatusToGoogleStatus(http.StatusBadGateway), gjson.GetBytes(body, "error.status").String())
			},
		},
		{
			name:   "explicit gemini envelope",
			source: protocol.ProtocolGeminiGenerateContent,
			assert: func(t *testing.T, body []byte) {
				require.Equal(t, int64(http.StatusBadGateway), gjson.GetBytes(body, "error.code").Int())
				require.Equal(t, httpx.HTTPStatusToGoogleStatus(http.StatusBadGateway), gjson.GetBytes(body, "error.status").String())
			},
		},
		{
			name:   "anthropic envelope",
			source: protocol.ProtocolAnthropicMessages,
			assert: func(t *testing.T, body []byte) {
				require.Equal(t, "error", gjson.GetBytes(body, "type").String())
				require.Equal(t, "upstream_error", gjson.GetBytes(body, "error.type").String())
			},
		},
		{
			name:   "openai envelope",
			source: protocol.ProtocolOpenAIResponses,
			assert: func(t *testing.T, body []byte) {
				require.Empty(t, gjson.GetBytes(body, "type").String())
				require.Equal(t, "upstream_error", gjson.GetBytes(body, "error.type").String())
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)
			if tc.source != "" {
				req = req.WithContext(requeststate.WithClientProtocol(req.Context(), tc.source))
			}
			c.Request = req

			_, err := (GoogleOutput{Context: c}).ReadBody(strings.NewReader("0123456789"), 4)
			require.ErrorIs(t, err, httpclient.ErrResponseBodyTooLarge)
			require.Equal(t, http.StatusBadGateway, rec.Code)
			tc.assert(t, rec.Body.Bytes())
		})
	}
}
