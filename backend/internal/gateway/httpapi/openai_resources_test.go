package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	httptestkit "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/testkit"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// Image requests contend for a process-local limit before upstream execution.
// A one-slot fixture keeps its first acquisition active while making a second
// request, checking that saturation produces the OpenAI rate-limit response.

// TestOpenAIGatewayHandlerAcquireImageGenerationSlot_Returns429WhenFull holds
// the only image slot while attempting another acquisition. It checks the
// rejected release callback, HTTP 429, error type, and client-visible
// concurrency message.
func TestOpenAIGatewayHandlerAcquireImageGenerationSlot_Returns429WhenFull(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)

	resource := &OpenAIHTTPResources{Images: &scheduler.ImageConcurrencyLimiter{}, ImageOptions: &OpenAIImageAdmissionOptions{Enabled: true, Limit: 1}}

	release, acquired := resource.AcquireImage(c, false)
	require.True(t, acquired)
	require.NotNil(t, release)
	defer release()

	blockedRelease, blocked := resource.AcquireImage(c, false)

	require.False(t, blocked)
	require.Nil(t, blockedRelease)
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Equal(t, "rate_limit_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
	require.Contains(t, rec.Body.String(), "Image generation concurrency limit exceeded")
}

// TestOpenAIHTTPResources_AcquireUserProtocolErrors verifies that user-slot
// failures render Anthropic envelopes for ProtocolAnthropicMessages and OpenAI
// envelopes for OpenAI protocols.
func TestOpenAIHTTPResources_AcquireUserProtocolErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		source   protocol.ProtocolID
		wantType string
	}{
		{name: "anthropic", source: protocol.ProtocolAnthropicMessages, wantType: "error"},
		{name: "openai", source: protocol.ProtocolOpenAIResponses, wantType: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &httptestkit.ConcurrencySequence{
				UserSeq:     []bool{false},
				WaitAllowed: false,
			}
			svc := scheduler.NewConcurrencyService(cache)
			res := &OpenAIHTTPResources{Concurrency: NewConcurrencyHelper(svc, SSEPingFormatComment, 5*time.Millisecond)}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			c.Request = req.WithContext(requeststate.WithClientProtocol(req.Context(), tc.source))
			started := false

			release, ok := res.AcquireUser(c, 42, 1, false, &started, zap.NewNop())
			require.False(t, ok)
			require.Nil(t, release)
			require.Equal(t, http.StatusTooManyRequests, rec.Code)
			require.Equal(t, tc.wantType, gjson.GetBytes(rec.Body.Bytes(), "type").String())
			require.NotEmpty(t, gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
		})
	}
}
