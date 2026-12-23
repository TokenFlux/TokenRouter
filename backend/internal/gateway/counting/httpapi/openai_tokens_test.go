package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	gatewaysession "github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
)

// openai_tokens_test.go verifies authentication and continuation checks
// against the same selection fixture as the count dispatch contract.
func newNativeTokenEntryProbe(t *testing.T, body string) (*tokenExecutionContract, *OpenAITokensHandler, *gin.Context, *httptest.ResponseRecorder, io.ReadCloser) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/input_tokens", strings.NewReader(body))
	c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 7, Concurrency: 2})
	c.Set(string(keyhttp.ContextKeyAPIKey), &apikey.APIKey{ID: 9, UserID: 7})
	fixture := &tokenExecutionContract{t: t, continuation: true}
	h := NewOpenAITokensHandler(OpenAITokenOptions{MaxBodyBytes: 1 << 20, MaxSwitches: 2}, OpenAITokenPorts{Execution: fixture, Funding: fixture}, fixture)
	return fixture, h, c, rec, c.Request.Body
}

// TestResponsesInputTokens_PreviousResponseIDValidation checks that non-string
// values, message IDs, and unowned response IDs fail closed with HTTP 400
// before funding or provider selection, while owned response IDs pass through
// to InputTokensExecution.
func TestResponsesInputTokens_PreviousResponseIDValidation(t *testing.T) {
	t.Run("rejects non-string previous_response_id", func(t *testing.T) {
		p, h, c, w, _ := newNativeTokenEntryProbe(t, `{"model":"gpt-5.4","previous_response_id":123,"input":"hi"}`)
		h.ResponsesInputTokens(c)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), "previous_response_id must be a string")
		require.NotContains(t, p.events, "funding")
		require.NotContains(t, p.events, "select")
	})

	t.Run("rejects message_id spelling", func(t *testing.T) {
		p, h, c, w, _ := newNativeTokenEntryProbe(t, `{"model":"gpt-5.4","previous_response_id":"msg_123","input":"hi"}`)
		h.ResponsesInputTokens(c)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), "previous_response_id must be a response.id")
		require.NotContains(t, p.events, "funding")
		require.NotContains(t, p.events, "select")
	})

	t.Run("rejects unowned response_id", func(t *testing.T) {
		p, h, c, w, _ := newNativeTokenEntryProbe(t, `{"model":"gpt-5.4","previous_response_id":"resp_unowned","input":"hi"}`)
		h.ResponsesInputTokens(c)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), "previous_response_id is not available for this user")
		require.NotContains(t, p.events, "funding")
		require.NotContains(t, p.events, "select")
	})

	t.Run("admits owned response_id and forwards to selection", func(t *testing.T) {
		store := gatewaysession.NewOpenAIWSStateStore(nil)
		require.NoError(t, store.BindHTTPResponseOwner(context.Background(), 0, "resp_owned_7", 7, 9, 0))

		p, h, c, w, _ := newNativeTokenEntryProbe(t, `{"model":"gpt-5.4","previous_response_id":"resp_owned_7","input":"hi"}`)
		h.backend.ResponseOwner = func() gatewaysession.HTTPResponseOwnerReader { return store }
		h.ResponsesInputTokens(c)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, p.events, "select")
		require.Equal(t, "resp_owned_7", p.previous)
		require.Contains(t, p.events, "forward")
	})
}
