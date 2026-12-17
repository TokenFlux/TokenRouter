package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	textflow "github.com/TokenFlux/TokenRouter/internal/gateway/text"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// Count preparation and failed-attempt cleanup share HTTP state with the retry
// loop. These cases observe cancellation status and provider callback order,
// verifying mapped bodies are rebuilt from base input and a failed target's
// session is released before the next provider is used.

// TestFailoverClientGone compares active, canceled, and already written requests.
// Active input must stay unchanged, unwritten canceled input must select 499,
// and written canceled input must retain its prior status while reporting completion of the retry window.
func TestFailoverClientGone(t *testing.T) {
	t.Run("活跃请求返回false", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

		require.False(t, FailoverClientGone(c))
		require.Equal(t, http.StatusOK, c.Writer.Status(), "不应改动状态码")
	})

	t.Run("客户端已断开_返回true并标记499", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)

		require.True(t, FailoverClientGone(c))
		require.Equal(t, StatusClientClosedRequest, c.Writer.Status())
	})

	t.Run("响应已提交_不改状态码", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
		c.String(http.StatusOK, "partial")

		require.True(t, FailoverClientGone(c))
		require.Equal(t, http.StatusOK, c.Writer.Status(), "已提交的状态码不应被覆盖")
	})

	t.Run("nil安全", func(t *testing.T) {
		require.False(t, FailoverClientGone(nil))
	})
}

// TestCountTokensNativeHTTPAttemptContract checks funding preflight, a single admitted mapping, and failed-session release
// for slot-free counts.
// Its callback trace must put funding before planning and selection, release
// the first failed target before reselection, and reuse the admitted model and
// effort before returning the asserted count and synchronous request type.
func TestCountTokensNativeHTTPAttemptContract(t *testing.T) {
	fixture := &countHTTPContract{t: t, group: 42}
	key := &apikey.APIKey{ID: 7, GroupID: &fixture.group, Group: &routing.Group{ID: fixture.group, ReasoningEffortMappings: []routing.ReasoningEffortMapping{{From: "max", To: "medium", Model: "attempt-0"}, {From: "medium", To: "low"}}}}
	ports := CountHTTPPorts{
		Executor: fixture, Funding: fixture, Diagnoser: routing.ModelAvailabilityDiagnoserFunc(unexpectedCountModelDiagnosis),
		ReadAccess:           func(*gin.Context) (*apikey.APIKey, bool) { return key, true },
		ObserveCompatibility: func(*zap.Logger) {},
		BusinessError: func(*gin.Context, error, bool, func(int, string, string, bool)) bool {
			t.Fatal("未预期的选择失败")
			return false
		},
		Failure: func(*gin.Context, *forwardcore.UpstreamFailoverError, string, bool) { t.Fatal("未预期的耗尽") },
	}
	handler := NewCountTokensHandler(1<<20, 2, ports, fixture)
	response := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(response)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(`{"model":"client-model","output_config":{"effort":"max"},"messages":[{"role":"user","content":"hello"}]}`))
	c.Request = c.Request.WithContext(apikey.WithForcePlatform(c.Request.Context(), "antigravity"))
	authctx.SetPrincipal(c, identity.Principal{UserID: 1}, 1, "")
	handler.CountTokens(c)
	require.Equal(t, http.StatusOK, response.Code)
	require.JSONEq(t, `{"input_tokens":17}`, response.Body.String())
	require.Equal(t, []string{"funding", "plan", "select", "forward", "release", "select", "forward"}, fixture.events)
	require.Empty(t, fixture.platform)
	require.Len(t, fixture.bodies, 2)
	for _, body := range fixture.bodies {
		require.Equal(t, "attempt-0", gjson.GetBytes(body, "model").String())
		require.Equal(t, "medium", gjson.GetBytes(body, "output_config.effort").String())
	}
	value, ok := c.Get(opsRequestTypeKey)
	require.True(t, ok)
	require.Equal(t, int16(usage.RequestTypeSync), value)
}

// TestCountTokensPreservesValidationBoundaryErrors verifies empty, single-BOM,
// double-BOM, non-object, trailing-JSON, duplicate-key, and oversized inputs on
// CountTokensHandler so memoized validation preserves Anthropic error contracts.
func TestCountTokensPreservesValidationBoundaryErrors(t *testing.T) {
	fixture := &countHTTPContract{t: t, group: 42}
	key := &apikey.APIKey{ID: 7, GroupID: &fixture.group, Group: &routing.Group{}}
	ports := CountHTTPPorts{
		Executor:             fixture,
		Funding:              fixture,
		Diagnoser:            routing.ModelAvailabilityDiagnoserFunc(unexpectedCountModelDiagnosis),
		ReadAccess:           func(*gin.Context) (*apikey.APIKey, bool) { return key, true },
		ObserveCompatibility: func(*zap.Logger) {},
	}
	handler := NewCountTokensHandler(96, 2, ports, fixture)

	for _, tc := range []struct {
		name        string // boundary fixture label
		body        string // raw request payload
		wantStatus  int    // expected HTTP status
		wantMessage string // expected Anthropic error message
	}{
		{name: "empty", body: "", wantStatus: http.StatusBadRequest, wantMessage: "Request body is empty"},
		{name: "single_bom", body: "\xef\xbb\xbf", wantStatus: http.StatusBadRequest, wantMessage: "Request body is empty"},
		{name: "double_bom", body: "\xef\xbb\xbf\xef\xbb\xbf{\"model\":\"claude-haiku-4-5\",\"messages\":[]}", wantStatus: http.StatusBadRequest, wantMessage: "Failed to parse request body"},
		{name: "array", body: "[]", wantStatus: http.StatusBadRequest, wantMessage: "Failed to parse request body"},
		{name: "null", body: "null", wantStatus: http.StatusBadRequest, wantMessage: "Failed to parse request body"},
		{name: "trailing_json", body: `{"model":"claude-haiku-4-5"}{}`, wantStatus: http.StatusBadRequest, wantMessage: "Failed to parse request body"},
		{name: "duplicate_key", body: `{"model":"claude-haiku-4-5","model":"claude-opus-4-6","messages":[]}`, wantStatus: http.StatusBadRequest, wantMessage: `Request body contains duplicate JSON key "model"`},
		{name: "ambiguous_case", body: `{"Model":"claude-haiku-4-5","messages":[]}`, wantStatus: http.StatusBadRequest, wantMessage: `Request body contains ambiguous JSON key "Model" for protocol field "model"`},
		{name: "oversized", body: `{"model":"claude-haiku-4-5","messages":[{"role":"user","content":"` + strings.Repeat("a", 96) + `"}]}`, wantStatus: http.StatusRequestEntityTooLarge, wantMessage: BodyTooLargeMessage(96)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(tc.body))
			authctx.SetPrincipal(c, identity.Principal{UserID: 1}, 1, "")
			handler.CountTokens(c)
			require.Equal(t, tc.wantStatus, rec.Code)
			require.Equal(t, "error", gjson.GetBytes(rec.Body.Bytes(), "type").String())
			require.Equal(t, "invalid_request_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
			require.Equal(t, tc.wantMessage, gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
		})
	}
}

// TestCountAttemptForwardFailedClientDisconnectMarks499 calls ForwardFailed on
// a canceled count request before any response is written. It protects 499
// status marking and ensures no synthetic error body is written.
func TestCountAttemptForwardFailedClientDisconnectMarks499(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil).WithContext(ctx)
	attempt := &countAttempt{c: c, log: zap.NewNop()}
	attempt.ForwardFailed(textflow.Selection{Provider: provider.ProviderSnapshot{ID: 11}}, context.Canceled)
	require.Equal(t, StatusClientClosedRequest, c.Writer.Status())
	require.Empty(t, rec.Body.String())
}

// TestMarkClientDisconnect exercises active, result-flagged, and context-canceled
// responses across unwritten and committed states. It verifies FailoverClientGone
// is never bypassed by result flags and unwritten disconnects always select 499.
func TestMarkClientDisconnect(t *testing.T) {
	t.Run("active_no_disconnect", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		require.False(t, MarkClientDisconnect(c, false))
		require.Equal(t, http.StatusOK, c.Writer.Status())
	})

	t.Run("result_disconnect_unwritten_marks_499", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		require.True(t, MarkClientDisconnect(c, true))
		require.Equal(t, StatusClientClosedRequest, c.Writer.Status())
	})

	t.Run("result_disconnect_committed_keeps_200", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.String(http.StatusOK, "partial")
		require.True(t, MarkClientDisconnect(c, true))
		require.Equal(t, http.StatusOK, c.Writer.Status())
	})

	t.Run("context_canceled_and_result_disconnect_marks_499", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
		require.True(t, MarkClientDisconnect(c, true))
		require.Equal(t, StatusClientClosedRequest, c.Writer.Status())
	})
}
