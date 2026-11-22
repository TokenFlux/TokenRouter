package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	openaiexecution "github.com/TokenFlux/TokenRouter/internal/gateway/provider/openaiforward"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// openai_native_anthropic_ports_test.go verifies IRConvertedAnthropicPorts
// activation under UseIRConversion, dialect passback detection, signature-error
// matching, and CommittedSSE terminal error promotion on both compatible and
// native Messages boundaries.

// TestOpenAINativeAnthropicAdapter_IRCarrierDialectAndCommittedSSE verifies
// that openAINativeAnthropicAdapter activates IRConvertedAnthropicPorts only
// when enabled and resolves Claude and DeepSeek passback dialects accurately.
// Pre-semantic errors after SSE header commitment must promote to response.failed
// terminal SSE frames on both compatible and Messages boundaries.
func TestOpenAINativeAnthropicAdapter_IRCarrierDialectAndCommittedSSE(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	requests := newAuxiliaryFixture(auxiliaryFixtureInputs{}).Requests
	claudeProv := &gatewayprovider.ExecutionProvider{
		Record: provider.Record{
			ID:       91,
			Platform: "openai",
			Type:     "apikey",
		},
	}

	adapterOff := &openAINativeAnthropicAdapter{
		openAIMessagesExecutionAdapter: &openAIMessagesExecutionAdapter{
			s:        &OpenAITextExecutor{Requests: requests, UseIRConversion: false},
			c:        c,
			provider: claudeProv,
		},
		kind:    openaiexecution.NativeResponses,
		enabled: false,
	}
	portsOff, okOff := adapterOff.IRConvertedAnthropicPorts()
	require.False(t, okOff)
	require.Nil(t, portsOff)

	adapterOn := &openAINativeAnthropicAdapter{
		openAIMessagesExecutionAdapter: &openAIMessagesExecutionAdapter{
			s:        &OpenAITextExecutor{Requests: requests, UseIRConversion: true},
			c:        c,
			provider: claudeProv,
		},
		kind:    openaiexecution.NativeResponses,
		enabled: true,
	}
	portsOn, okOn := adapterOn.IRConvertedAnthropicPorts()
	require.True(t, okOn)
	require.NotNil(t, portsOn)

	claudeDialect, claudePassback, err := adapterOn.ResolveAnthropicDialect(
		context.Background(),
		"claude-opus-4-6",
		[]byte(`{"model":"claude-opus-4-6","input":"hi"}`),
	)
	require.NoError(t, err)
	assert.False(t, claudePassback)
	assert.Equal(t, ir.SchemeAnthropic, claudeDialect.ReplayScheme)

	dsAdapter := &openAINativeAnthropicAdapter{
		openAIMessagesExecutionAdapter: &openAIMessagesExecutionAdapter{
			s: &OpenAITextExecutor{Requests: requests, UseIRConversion: true},
			c: c,
			provider: &gatewayprovider.ExecutionProvider{
				Record: provider.Record{ID: 92, Platform: "deepseek", Type: "apikey"},
			},
		},
		kind:    openaiexecution.NativeResponses,
		enabled: true,
	}
	dsDialect, dsPassback, err := dsAdapter.ResolveAnthropicDialect(
		context.Background(),
		"deepseek-reasoner",
		[]byte(`{"model":"deepseek-reasoner","input":"hi"}`),
	)
	require.NoError(t, err)
	assert.True(t, dsPassback)
	assert.Equal(t, convert.HistoryToolTurns, dsDialect.ReasoningHistory)
	assert.Empty(t, dsDialect.ReplayScheme)

	assert.True(t, adapterOn.IsSignatureError(
		context.Background(),
		[]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid `+"`signature`"+` in `+"`thinking`"+` block"}}`),
	))
	assert.False(t, adapterOn.IsSignatureError(
		context.Background(),
		[]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens must be positive"}}`),
	))

	// Commit HTTP 200 text/event-stream headers first (simulating a waiting keepalive
	// heartbeat) and verify both SourceError and MessageForwardBoundary promote to response.failed SSE.
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.WriteHeader(http.StatusOK)
	c.Writer.WriteHeaderNow()
	require.True(t, CommittedSSE(c))

	adapterOn.SourceError(protocol.ProtocolOpenAIResponses, http.StatusBadGateway, "upstream_error", "stream broke after keepalive")
	assert.Contains(t, rec.Body.String(), "event: response.failed")
	assert.Contains(t, rec.Body.String(), "stream broke after keepalive")

	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	c2.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c2.Writer.Header().Set("Content-Type", "text/event-stream")
	c2.Writer.WriteHeader(http.StatusOK)
	c2.Writer.WriteHeaderNow()

	boundary := NewMessageForwardBoundary(c2, nil)
	require.True(t, boundary.CommittedSSE())
	boundary.WriteConvertedError(protocol.ProtocolOpenAIResponses, "claude-sonnet-4-6", http.StatusBadGateway, "server_error", "", "messages boundary promoted")
	assert.Contains(t, rec2.Body.String(), "event: response.failed")
	assert.Contains(t, rec2.Body.String(), "messages boundary promoted")
}
