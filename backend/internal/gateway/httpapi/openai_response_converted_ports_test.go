package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
)

// TestOpenAIConvertedResponsesAdapter_CarrierToggleAndCursorConversion verifies
// IRConvertedPorts activation under UseIRConversion and lossless conversion of
// input-shaped Cursor Chat requests into Chat Completions JSON bytes.
func TestOpenAIConvertedResponsesAdapter_CarrierToggleAndCursorConversion(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	prov := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{ID: 77, Platform: "openai", Type: "apikey"},
	}

	execOff := &OpenAITextExecutor{UseIRConversion: false}
	adapterOff := execOff.newConvertedResponsesAdapter(c, prov, nil)
	portsOff, okOff := adapterOff.IRConvertedPorts()
	require.False(t, okOff)
	require.Nil(t, portsOff)

	execOn := &OpenAITextExecutor{UseIRConversion: true}
	adapterOn := execOn.newConvertedResponsesAdapter(c, prov, nil)
	portsOn, okOn := adapterOn.IRConvertedPorts()
	require.True(t, okOn)
	require.NotNil(t, portsOn)

	dialect, err := adapterOn.ResolveResponsesDialect("gpt-5.4", []byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`))
	require.NoError(t, err)
	require.True(t, dialect.Tools.Has(convert.ToolSupportHostedWebSearch))

	chatBytes, err := adapterOn.ConvertCursorResponsesToChat([]byte(`{"model":"gpt-4o","reasoning_effort":"high","input":[{"type":"message","role":"user","content":"cursor input"}]}`))
	require.NoError(t, err)
	require.Contains(t, string(chatBytes), `"messages":[`)
	require.Contains(t, string(chatBytes), `"cursor input"`)
	require.Contains(t, string(chatBytes), `"reasoning_effort":"high"`)
}
