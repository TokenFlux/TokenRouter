package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/modeltrace"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
)

// A key redirect can target a model that itself appears as another mapping
// source. Context-based entry points stop after the first rule and keep the
// original client identity beside the chosen target for later restoration.

// TestAPIKeyModelRedirectContextAppliesExactlyOneRule configures a target with
// another matching source rule. The result must stop at the first target, and
// both telemetry and the redirect trace must retain the client alias.
func TestAPIKeyModelRedirectContextAppliesExactlyOneRule(t *testing.T) {
	apiKey := &apikey.APIKey{ModelMapping: map[string]string{
		"codex-auto-review": "gpt-5.6-luna",
		"gpt-5.6-luna":      "must-not-chain",
	}}

	ctx, model, err := APIKeyModelRedirectContext(context.Background(), apiKey, "codex-auto-review")
	require.NoError(t, err)
	require.Equal(t, "gpt-5.6-luna", model)
	require.Equal(t, "codex-auto-review", ctx.Value(telemetry.ClientModel))
	trace, ok := modeltrace.FromContext(ctx)
	require.True(t, ok)
	require.Equal(t, "codex-auto-review", trace.ClientModel)
	require.Equal(t, "gpt-5.6-luna", trace.TargetModel)
}

// TestApplyAPIKeyModelRedirectReusesValidationMemoOnUnmatchedPrimaryModel
// verifies both direct HTTP tool-model inspection on an initially empty memo
// and full ApplyAPIKeyModelRedirect middleware execution, ensuring strict JSON
// validation runs once and stays cached for downstream handler validation.
func TestApplyAPIKeyModelRedirectReusesValidationMemoOnUnmatchedPrimaryModel(t *testing.T) {
	apiKey := &apikey.APIKey{ModelMapping: map[string]string{
		"other": "target",
	}}

	// Exercise RewriteAPIKeyAdditionalModels directly with an empty memo first so
	// regressing to an unmemoized tool-model validator leaves BodyValidationRuns at
	// zero here and forces a second validation downstream.
	toolReq := httptest.NewRequest(
		http.MethodPost,
		"/v1/responses",
		strings.NewReader(`{"model":"gpt-5","tools":[{"type":"computer_use_preview","model":"unmatched-tool"}],"input":"hi"}`),
	)
	toolReq.Header.Set("Content-Type", "application/json")
	toolReq = toolReq.WithContext(requeststate.WithBodyValidationMemo(toolReq.Context()))
	require.Zero(t, requeststate.BodyValidationRuns(toolReq.Context()))

	require.NoError(t, RewriteAPIKeyAdditionalModels(toolReq, apiKey))
	require.Equal(t, 1, requeststate.BodyValidationRuns(toolReq.Context()))

	toolBody, err := ReadLenientJSONRequestBodyWithPrealloc(toolReq, 1<<20)
	require.NoError(t, err)
	require.NoError(t, requeststate.ValidateRequestObject(toolReq.Context(), toolBody))
	require.Equal(t, 1, requeststate.BodyValidationRuns(toolReq.Context()))

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5","input":"hi"}`))
	c.Request.Header.Set("Content-Type", "application/json")

	ApplyAPIKeyModelRedirect(c, apiKey)
	require.Equal(t, 1, requeststate.BodyValidationRuns(c.Request.Context()))

	body, err := ReadLenientJSONRequestBodyWithPrealloc(c.Request, 1<<20)
	require.NoError(t, err)
	require.NoError(t, requeststate.ValidateRequestObject(c.Request.Context(), body))
	require.Equal(t, 1, requeststate.BodyValidationRuns(c.Request.Context()))
}

// TestApplyAPIKeyModelRedirectRealtimeQueryParam redirects GET /v1/realtime
// and /realtime query models, attaches the redirect trace and telemetry client
// model, and leaves c.Writer unwrapped so WebSocket hijacking remains intact.
func TestApplyAPIKeyModelRedirectRealtimeQueryParam(t *testing.T) {
	apiKey := &apikey.APIKey{ModelMapping: map[string]string{
		"voice-alias": "grok-voice-latest",
	}}
	for _, path := range []string{"/v1/realtime?model=voice-alias", "/realtime?model=voice-alias"} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, path, nil)
		origWriter := c.Writer

		gotModel, isGemini, ok := ApiKeyRequestModel(c)
		require.True(t, ok)
		require.False(t, isGemini)
		require.Equal(t, "voice-alias", gotModel)

		ApplyAPIKeyModelRedirect(c, apiKey)
		require.Equal(t, "grok-voice-latest", c.Request.URL.Query().Get("model"))
		require.Equal(t, "voice-alias", c.Request.Context().Value(telemetry.ClientModel))
		require.Same(t, origWriter, c.Writer)
	}
}

// TestRedirectConflictsOnlyRejectWinningRules exercises the middleware on
// primary and tool models. A more specific exception remains usable.
func TestRedirectConflictsOnlyRejectWinningRules(t *testing.T) {
	key := &apikey.APIKey{ModelMapping: map[string]string{"codex-*": "a", "Codex-*": "b", "codex-*-safe": "Safe"}}
	for _, tc := range []struct {
		body   string
		reject bool
	}{
		{`{"model":"Codex-task"}`, true},
		{`{"model":"other","tools":[{"model":"CODEX-task"}]}`, true},
		{`{"model":"Codex-task-safe"}`, false},
		{`{"model":"other"}`, false},
	} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(tc.body))
		c.Request.Header.Set("Content-Type", "application/json")
		ApplyAPIKeyModelRedirect(c, key)
		require.Equal(t, tc.reject, c.IsAborted())
		if tc.reject {
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Contains(t, rec.Body.String(), "MODEL_MAPPING_CONFLICT")
		}
	}
	_, _, err := APIKeyModelRedirectContext(t.Context(), key, "CODEX-task")
	require.Error(t, err)
}
