package exchange

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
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

// TestGeminiSizeMessageIsolation injects provider and request metadata that
// must never be reflected in a default or passthrough size rejection.
func TestGeminiSizeMessageIsolation(t *testing.T) {
	const raw = "Gemini request exceeds 20 MiB on https://relay.example.test/v1/projects/internal-sample/locations/europe-west1?key=secret user prompt: INPUT_CANARY"
	for _, tc := range []struct {
		name    string
		rule    *errorpolicy.ErrorPassthroughRule
		want    int
		message string
	}{
		{"default", nil, 413, "Request payload exceeds the 20 MiB limit."},
		{"passthrough", &errorpolicy.ErrorPassthroughRule{Enabled: true, ErrorCodes: []int{413}, MatchMode: errorpolicy.MatchModeAll, PassthroughBody: true, ResponseCode: new(429)}, 429, "Request payload exceeds the 20 MiB limit."},
		{"custom", gatewaytestkit.NonFailoverRule(413, "exceeds", 422, "Please reduce the attachment size."), 422, "Please reduce the attachment size."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			if tc.rule != nil {
				rules := gatewaytestkit.ErrorRules([]*errorpolicy.ErrorPassthroughRule{tc.rule})
				t.Cleanup(rules.Stop)
				gatewayhttp.BindErrorPassthroughService(c, rules)
			}
			output := &GeminiOutput{GoogleOutput: GoogleOutput{Context: c}}
			for _, pool := range []bool{false, true} {
				for _, messages := range []bool{false, true} {
					out := output.resolveGeminiRejection("gemini", 413, []byte(`{"error":{"message":"`+raw+`"}}`), raw, messages, pool)
					require.Equal(t, tc.want, out.Status)
					require.Equal(t, tc.message, out.Message)
				}
			}
		})
	}
}

// TestSizeHintRequiresLimitWording excludes arbitrary echoed sizes and
// never reconstructs anything except the captured number and unit.
func TestSizeHintRequiresLimitWording(t *testing.T) {
	for _, msg := range []string{"input contains 17 MB", "projects/private/123", "limit 42 tokens", "exceeds 1 MiB_SECRET", "exceeds 12345678901 bytes", strings.Repeat("x", 1030) + " exceeds 20 MiB"} {
		require.Equal(t, "Request payload is too large", errorpolicy.PayloadLimitMessage(msg))
	}
	require.Equal(t, "Request payload exceeds the 12.5 MB limit.", errorpolicy.PayloadLimitMessage("Maximum size: 12.5 MB; secret"))
}
