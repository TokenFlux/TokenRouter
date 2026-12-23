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
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// TestCountTokensNativeHTTPAttemptContract checks funding preflight, a single admitted mapping, and slot-free failover
// without session release on SelectOnly count attempts.
// Its callback trace must put funding before planning and selection, skip
// session release after the failed target before reselection, and reuse the
// admitted model and effort before returning the asserted count and synchronous
// request type.
func TestCountTokensNativeHTTPAttemptContract(t *testing.T) {
	fixture := &countHTTPContract{t: t, group: 42}
	key := &apikey.APIKey{ID: 7, GroupID: &fixture.group, Group: &routing.Group{ID: fixture.group, ReasoningEffortMappings: []accessview.ReasoningEffortMapping{{From: "max", To: "medium", Model: "attempt-0"}, {From: "medium", To: "low"}}}}
	ports := CountHTTPPorts{
		Executor: fixture, Funding: fixture, Diagnoser: routing.ModelAvailabilityDiagnoserFunc(unexpectedCountModelDiagnosis),
		ReadAccess: func(*gin.Context) (*apikey.APIKey, bool) { return key, true },
		BusinessError: func(*gin.Context, error, bool, func(int, string, string, bool)) bool {
			t.Fatal("未预期的选择失败")
			return false
		},
		Failure: func(*gin.Context, *failover.UpstreamFailoverError, string, bool) { t.Fatal("未预期的耗尽") },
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
	require.Equal(t, []string{"funding", "plan", "select", "forward", "select", "forward"}, fixture.events)
	require.Empty(t, fixture.platform)
	require.Len(t, fixture.bodies, 2)
	for _, body := range fixture.bodies {
		require.Equal(t, "attempt-0", gjson.GetBytes(body, "model").String())
		require.Equal(t, "medium", gjson.GetBytes(body, "output_config.effort").String())
	}
	value, ok := c.Get("ops_request_type")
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
		Executor:   fixture,
		Funding:    fixture,
		Diagnoser:  routing.ModelAvailabilityDiagnoserFunc(unexpectedCountModelDiagnosis),
		ReadAccess: func(*gin.Context) (*apikey.APIKey, bool) { return key, true },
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
		{name: "oversized", body: `{"model":"claude-haiku-4-5","messages":[{"role":"user","content":"` + strings.Repeat("a", 96) + `"}]}`, wantStatus: http.StatusRequestEntityTooLarge, wantMessage: gatewayhttp.BodyTooLargeMessage(96)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(tc.body))
			authctx.SetPrincipal(c, identity.Principal{UserID: 1}, 1, "")
			handler.CountTokens(c)
			require.Equal(t, tc.wantStatus, rec.Code)
			require.Equal(t, "error", gjson.GetBytes(rec.Body.Bytes(), "type").String())
			wantType := "invalid_request_error"
			if tc.wantStatus == http.StatusRequestEntityTooLarge {
				wantType = "request_too_large"
			}
			require.Equal(t, wantType, gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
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
	attempt.ForwardFailed(failover.Selection{Provider: provider.ProviderSnapshot{ID: 11}}, context.Canceled)
	require.Equal(t, gatewayhttp.StatusClientClosedRequest, c.Writer.Status())
	require.Empty(t, rec.Body.String())
}
