package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	httptestkit "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/testkit"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// Gemini native admission carries client model, signature and conversation-
// signature state into the shared executor. These scenarios cover hits and
// misses alongside CLI path identity, checking that moderation sees
// the request before mapped execution begins.

// TestExtractGeminiCLISessionHash supplies directory patterns with and without
// privileged-user identity. It checks the combined SHA-256 value, directory-
// only result and empty result when no directory pattern is present.
func TestExtractGeminiCLISessionHash(t *testing.T) {
	tests := []struct {
		name             string // scenario subtest label
		body             string // raw native request
		privilegedUserID string // optional identity header
		wantEmpty        bool   // expected missing identity
		wantHash         string // expected captured digest
	}{
		{
			name:             "with privileged-user-id and tmp dir",
			body:             `{"contents":[{"parts":[{"text":"The project's temporary directory is: /Users/ianshaw/.gemini/tmp/f7851b009ed314d1baee62e83115f486160283f4a55a582d89fdac8b9fe3b740"}]}]}`,
			privilegedUserID: "90785f52-8bbe-4b17-b111-a1ddea1636c3",
			wantEmpty:        false,
			wantHash: func() string {
				combined := "90785f52-8bbe-4b17-b111-a1ddea1636c3:f7851b009ed314d1baee62e83115f486160283f4a55a582d89fdac8b9fe3b740"
				hash := sha256.Sum256([]byte(combined))
				return hex.EncodeToString(hash[:])
			}(),
		},
		{
			name:             "without privileged-user-id but with tmp dir",
			body:             `{"contents":[{"parts":[{"text":"The project's temporary directory is: /Users/ianshaw/.gemini/tmp/f7851b009ed314d1baee62e83115f486160283f4a55a582d89fdac8b9fe3b740"}]}]}`,
			privilegedUserID: "",
			wantEmpty:        false,
			wantHash:         "f7851b009ed314d1baee62e83115f486160283f4a55a582d89fdac8b9fe3b740",
		},
		{
			name:             "without tmp dir",
			body:             `{"contents":[{"parts":[{"text":"Hello world"}]}]}`,
			privilegedUserID: "90785f52-8bbe-4b17-b111-a1ddea1636c3",
			wantEmpty:        true,
		},
		{
			name:             "empty body",
			body:             "",
			privilegedUserID: "90785f52-8bbe-4b17-b111-a1ddea1636c3",
			wantEmpty:        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/test", nil)
			if tt.privilegedUserID != "" {
				c.Request.Header.Set("x-gemini-api-privileged-user-id", tt.privilegedUserID)
			}

			result := ExtractGeminiCLISessionHash(c, []byte(tt.body))

			if tt.wantEmpty {
				require.Empty(t, result, "expected empty session hash")
			} else {
				require.NotEmpty(t, result, "expected non-empty session hash")
				require.Equal(t, tt.wantHash, result, "session hash mismatch")
			}
		})
	}
}

// TestGeminiCLITmpDirRegex presents valid CLI paths, surrounding text and an
// insufficient digest. It checks the matched capture and rejects the short
// hash and unrelated text fixtures.
func TestGeminiCLITmpDirRegex(t *testing.T) {
	tests := []struct {
		name      string // scenario subtest label
		input     string // input fixture text
		wantMatch bool   // expected regex match
		wantHash  string // expected captured digest
	}{
		{
			name:      "valid tmp dir path",
			input:     "/Users/ianshaw/.gemini/tmp/f7851b009ed314d1baee62e83115f486160283f4a55a582d89fdac8b9fe3b740",
			wantMatch: true,
			wantHash:  "f7851b009ed314d1baee62e83115f486160283f4a55a582d89fdac8b9fe3b740",
		},
		{
			name:      "valid tmp dir path in text",
			input:     "The project's temporary directory is: /Users/ianshaw/.gemini/tmp/f7851b009ed314d1baee62e83115f486160283f4a55a582d89fdac8b9fe3b740\nOther text",
			wantMatch: true,
			wantHash:  "f7851b009ed314d1baee62e83115f486160283f4a55a582d89fdac8b9fe3b740",
		},
		{
			name:      "invalid hash length",
			input:     "/Users/ianshaw/.gemini/tmp/abc123",
			wantMatch: false,
		},
		{
			name:      "no tmp dir",
			input:     "Hello world",
			wantMatch: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			match := GeminiCLITmpDirRegex.FindStringSubmatch(tt.input)
			if tt.wantMatch {
				require.NotNil(t, match, "expected regex to match")
				require.Len(t, match, 2, "expected 2 capture groups")
				require.Equal(t, tt.wantHash, match[1], "hash mismatch")
			} else {
				require.Nil(t, match, "expected regex not to match")
			}
		})
	}
}

// TestGeminiNativePrefacePreservesModerationBeforeMapping blocks moderation on
// an intentionally invalid body. It checks request observation and prompt
// replacement ordering, then confirms the blocked response ends preparation
// before execution.
func TestGeminiNativePrefacePreservesModerationBeforeMapping(t *testing.T) {
	base := &prefaceBackend{key: prefaceKey(), block: true}
	p := &geminiPrefaceBackend{base: base}
	var concurrency *gatewayhttp.ConcurrencyHelper
	c, w := prefaceContext(`not-json`)
	c.Params = gin.Params{{Key: "modelAction", Value: "/m:generateContent"}}
	p.serve(c, concurrency)
	require.Equal(t, []string{"request:m", "endpoint", "prompt:gemini", "moderate:gemini"}, base.events)
	require.Contains(t, w.Body.String(), "blocked")
}

// Gemini carries the known sticky identity into signature validation.
func TestGeminiNativePrefaceCarriesSignatureState(t *testing.T) {
	for _, action := range []string{"generateContent", "streamGenerateContent"} {
		for _, bound := range []int64{65, 0} {
			t.Run(action+"/"+map[bool]string{true: "sticky", false: "unbound"}[bound > 0], func(t *testing.T) {
				base := &prefaceBackend{key: prefaceKey()}
				p := &geminiPrefaceBackend{base: base, bound: bound}
				concurrency := prefaceConcurrency()

				body := `{"contents":[{"role":"user","parts":[{"text":"/.gemini/tmp/` + strings.Repeat("a", 64) + `"}]}]}`
				c, w := prefaceContext(body)
				c.Params = gin.Params{{Key: "modelAction", Value: "/original:" + action}}
				subscription := &billing.UserSubscription{ID: 12}
				c.Set(gatewayhttp.ContextKeySubscription, subscription)
				c.Request = c.Request.WithContext(requeststate.WithClientProtocol(c.Request.Context(), protocol.ProtocolGeminiGenerateContent))

				p.serve(c, concurrency)

				require.Equal(t, 200, w.Code, w.Body.String())
				plan := routing.Plan(routing.PlanInput{ClientProtocol: protocol.ProtocolGeminiGenerateContent, RequestedModel: "original", GroupID: base.key.GroupID, GroupMapping: routing.GroupMappingResult{Mapped: true, MappedModel: "mapped-model"}})
				var wantHints requeststate.ExecutionHints
				wantEvents := []string{"request:original", "endpoint", "prompt:gemini", "moderate:gemini", "plan", "errors", "eligibility"}
				if bound != 0 {
					wantHints.PrefetchedStickyProviderID = requeststate.Hint[int64]{Value: bound, Set: true}
					wantHints.PrefetchedStickyGroupID = requeststate.Hint[int64]{Value: *base.key.GroupID, Set: true}
					wantEvents = append(wantEvents, "prefetch")
				}
				wantEvents = append(wantEvents, "execution")
				wantRouting := requeststate.WithRoutePlan(requeststate.WithClientProtocol(c.Request.Context(), protocol.ProtocolGeminiGenerateContent), plan)
				require.NotNil(t, p.output)
				state := p.output
				require.Equal(t, protocol.ProtocolGeminiGenerateContent, state.source)
				require.Equal(t, "mapped-model", state.forwardModel)
				require.Equal(t, action, state.action)
				require.Equal(t, requeststate.GeminiSignatureState{BoundProviderID: bound}, state.signatureState)
				require.Equal(t, plan.Mapping(), state.groupMapping)
				require.Equal(t, wantHints, requeststate.ExecutionHintsFromContext(state.Context()))
				require.Equal(t, requeststate.RoutingStateFromContext(wantRouting), requeststate.RoutingStateFromContext(state.Context()))
				route, ok := requeststate.RoutePlanFromContext(state.Context())
				require.True(t, ok)
				require.Equal(t, plan, route)
				require.EqualValues(t, 42, state.subject.UserID)
				require.Equal(t, action == "streamGenerateContent", state.reqStream)
				require.Equal(t, []byte(body), state.body)
				require.Equal(t, []byte(body), state.forwardBody)
				require.Equal(t, "original", state.reqModel)
				require.Equal(t, "gemini:"+strings.Repeat("a", 64), state.sessionHash)
				require.Equal(t, base.key, state.apiKey)
				require.NotSame(t, base.key, state.apiKey)
				require.Same(t, subscription, state.subscription)
				require.True(t, p.hadLease)
				require.Equal(t, wantEvents, base.events)
				require.NotNil(t, p.output)
				require.Same(t, c, p.output.c)
				require.Same(t, c.Writer, p.output.c.Writer)
				require.NotNil(t, p.output.reqLog)
				require.NotNil(t, p.output.streamStarted)
				require.False(t, *p.output.streamStarted)
				require.NotNil(t, p.output.geminiConcurrency)
				require.NotSame(t, concurrency, p.output.geminiConcurrency)
				require.Same(t, concurrency.Service(), p.output.geminiConcurrency.Service())
			})
		}
	}
}

// TestGeminiNativeRejectsDuplicateAndCaseVariantJSONBeforeModeration submits
// duplicate contents and lowercase systeminstruction variants to native Gemini
// generation. Validation must return HTTP 400 before prompt replacement,
// moderation, or route planning runs.
func TestGeminiNativeRejectsDuplicateAndCaseVariantJSONBeforeModeration(t *testing.T) {
	for _, body := range []string{
		`{"contents":[{"role":"user","parts":[{"text":"safe"}]}],"contents":[{"role":"user","parts":[{"text":"unsafe"}]}]}`,
		`{"systeminstruction":{"parts":[{"text":"override"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
	} {
		base := &prefaceBackend{key: prefaceKey()}
		p := &geminiPrefaceBackend{base: base}
		var concurrency *gatewayhttp.ConcurrencyHelper
		c, w := prefaceContext(body)
		c.Params = gin.Params{{Key: "modelAction", Value: "/gemini-2.5-pro:generateContent"}}
		p.serve(c, concurrency)
		require.Equal(t, 400, w.Code, body)
		require.NotContains(t, base.events, "moderate:gemini")
		require.NotContains(t, base.events, "plan")
	}
}

// TestGeminiNativeReusesValidationMemoAcrossSessionParsingAndClearsBeforeExecute
// sends a standard Gemini SDK generateContent payload without a CLI directory
// hash or prompt rewrite. Ingress validation and advisory session parsing must
// share one strict JSON scan before clearing the memo ahead of execution.
func TestGeminiNativeReusesValidationMemoAcrossSessionParsingAndClearsBeforeExecute(t *testing.T) {
	base := &prefaceBackend{key: prefaceKey()}
	var checkedInsideExecute bool
	p := &geminiPrefaceBackend{
		base:  base,
		bound: 65,
		onExecute: func(execCtx context.Context, req *textSession) {
			checkedInsideExecute = true
			require.Equal(t, 1, requeststate.BodyValidationRuns(execCtx))
			// Re-validating the forwarded slice inside Execute must run strict
			// validation again, proving ClearBodyValidationMemo ran before Execute.
			require.NoError(t, requeststate.ValidateRequestObject(execCtx, req.body))
			require.Equal(t, 2, requeststate.BodyValidationRuns(execCtx))
		},
	}
	concurrency := prefaceConcurrency()

	body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	c, w := prefaceContext(body)
	c.Params = gin.Params{{Key: "modelAction", Value: "/gemini-2.5-flash:generateContent"}}
	c.Request = c.Request.WithContext(requeststate.WithClientProtocol(c.Request.Context(), protocol.ProtocolGeminiGenerateContent))

	p.serve(c, concurrency)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, base.events, "execution")
	require.True(t, checkedInsideExecute)
	require.Equal(t, 2, requeststate.BodyValidationRuns(c.Request.Context()))
}

// TestGeminiNativeCountTokensSkipsUserSlotAndPreservesPingInterval verifies
// that prepareGemini retains the injected concurrency helper's ping interval
// (instead of resetting to 0) and skips user-slot acquisition with
// scheduler.WithSelectOnly when action is countTokens.
func TestGeminiNativeCountTokensSkipsUserSlotAndPreservesPingInterval(t *testing.T) {
	base := &prefaceBackend{key: prefaceKey()}
	var gotSelectOnly bool
	p := &geminiPrefaceBackend{
		base: base,
		onExecute: func(execCtx context.Context, _ *textSession) {
			gotSelectOnly = scheduler.IsSelectOnly(execCtx)
		},
	}
	userAcquireCalls := 0
	cache := &httptestkit.ConcurrencyHooks{
		AcquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) {
			userAcquireCalls++
			return false, nil
		},
	}
	concurrency := gatewayhttp.NewConcurrencyHelper(scheduler.NewConcurrencyService(cache), gatewayhttp.SSEPingFormatComment, 7*time.Second)

	c, w := prefaceContext(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	c.Params = gin.Params{{Key: "modelAction", Value: "/gemini-2.5-flash:countTokens"}}
	c.Request = c.Request.WithContext(requeststate.WithClientProtocol(c.Request.Context(), protocol.ProtocolGeminiGenerateContent))

	p.serve(c, concurrency)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, 1, p.eligibilityCalls)
	require.False(t, p.hadLease, "countTokens must not attach a user request lease")
	require.Zero(t, userAcquireCalls, "countTokens must not acquire a user concurrency slot")
	require.True(t, gotSelectOnly, "countTokens must execute with scheduler.WithSelectOnly")
	require.NotNil(t, p.output)
	require.Same(t, p.output.geminiConcurrency, p.output.geminiConcurrency.WithPingFormat(gatewayhttp.SSEPingFormatGemini))
	synctest.Test(t, func(t *testing.T) {
		ping, rec := prefaceContext("")
		started := false
		since := time.Now()
		_, err := p.output.geminiConcurrency.WaitForSlotWithPingTimeout(ping, "user", 42, 1, 8*time.Second, true, &started, false)
		require.Error(t, err)
		require.True(t, started)
		require.GreaterOrEqual(t, time.Since(since), 7*time.Second)
		require.Equal(t, string(gatewayhttp.SSEPingFormatGemini), rec.Body.String())
	})
}

// TestParseGeminiModelActionAndCompositeRewrite verifies unified colon and
// slash parsing, composite prefix preservation, separator retention during
// rewriting, and rejection of malformed paths.
func TestParseGeminiModelActionAndCompositeRewrite(t *testing.T) {
	for _, tc := range []struct {
		input      string
		wantModel  string
		wantAction string
		wantErr    bool
	}{
		{"gemini-2.5-pro:generateContent", "gemini-2.5-pro", "generateContent", false},
		{"gemini-2.5-pro/generateContent", "gemini-2.5-pro", "generateContent", false},
		{"grp/gemini-2.5-pro:streamGenerateContent", "grp/gemini-2.5-pro", "streamGenerateContent", false},
		{"grp/gemini-2.5-pro/generateContent", "grp/gemini-2.5-pro", "generateContent", false},
		{"grp/models:v1:countTokens", "grp/models:v1", "countTokens", false},
		{"", "", "", true},
		{"gemini-2.5-pro", "", "", true},
		{"gemini-2.5-pro:", "", "", true},
		{":generateContent", "", "", true},
		{"gemini-2.5-pro/", "", "", true},
	} {
		model, action, err := gatewayhttp.ParseGeminiModelAction(tc.input)
		if tc.wantErr {
			require.Error(t, err, tc.input)
			continue
		}
		require.NoError(t, err, tc.input)
		require.Equal(t, tc.wantModel, model, tc.input)
		require.Equal(t, tc.wantAction, action, tc.input)
	}

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/grp/gemini-2.5-pro/generateContent", nil)
	c.Params = gin.Params{{Key: "modelAction", Value: "/grp/gemini-2.5-pro/generateContent"}}
	got, err := gatewayhttp.CompositeGeminiModelFromParams(c)
	require.NoError(t, err)
	require.Equal(t, "grp/gemini-2.5-pro", got)
	gatewayhttp.RewriteCompositeGeminiParams(c, "gemini-2.5-pro")
	require.Equal(t, "/gemini-2.5-pro/generateContent", c.Param("modelAction"))

	c.Params = gin.Params{{Key: "modelAction", Value: "/grp/gemini-2.5-pro:streamGenerateContent"}}
	gatewayhttp.RewriteCompositeGeminiParams(c, "gemini-2.5-pro")
	require.Equal(t, "/gemini-2.5-pro:streamGenerateContent", c.Param("modelAction"))

	// Dead prefix param is no longer read when modelAction is absent.
	c.Params = gin.Params{{Key: "prefix", Value: "grp"}, {Key: "model", Value: "gemini-2.5-pro"}}
	_, err = gatewayhttp.CompositeGeminiModelFromParams(c)
	require.ErrorIs(t, err, apikey.ErrCompositeKeyPrefixRequired)

	require.True(t, gatewayhttp.IsCompositeKeyUnsupportedEndpoint(http.MethodGet, "/v1/realtime"))
	require.True(t, gatewayhttp.IsCompositeKeyUnsupportedEndpoint(http.MethodGet, "/realtime"))
	require.True(t, gatewayhttp.IsCompositeKeyUnsupportedEndpoint(http.MethodGet, "/v1/realtime/"))
	require.False(t, gatewayhttp.IsCompositeKeyUnsupportedEndpoint(http.MethodPost, "/v1/realtime"))
}
