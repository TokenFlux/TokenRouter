package googleforward_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/googleforward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	protocolcore "github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
)

// The assertion checks that the forwarding fixture supplies the complete
// execution-provider store method set through its implemented and embedded
// methods.
var _ gatewayprovider.ExecutionProviderStore = (*stubAntigravityProviderRepo)(nil)

// rateLimitCall records one provider cooldown deadline for forwarding
// assertions.
type rateLimitCall struct {
	providerID int64     // observed execution provider identifier
	resetAt    time.Time // observed cooldown expiration time
}

// modelRateLimitCall records one provider/model scope deadline for forwarding
// assertions.
type modelRateLimitCall struct {
	providerID int64     // observed execution provider identifier
	modelKey   string    // observed model cooldown key
	resetAt    time.Time // observed cooldown expiration time
}

// extraUpdateCall records one provider extra-state update supplied by retry
// feedback.
type extraUpdateCall struct {
	providerID int64 // observed execution provider identifier
	// updates retains the supplied map for later assertions; the fixture
	// caller keeps its values stable until those observations have been
	// inspected.
	updates map[string]any // borrowed extra update values
}

// stubAntigravityProviderRepo records health writes exercised by Antigravity
// native forwarding tests.
type stubAntigravityProviderRepo struct {
	// ExecutionProviderStore embeds unused methods; the fixture records the
	// exercised health writes and exposes unexpected repository calls
	// through its nil embedded implementation.
	gatewayprovider.ExecutionProviderStore // unused provider repository methods

	rateCalls []rateLimitCall // recorded provider cooldown writes
	// recorded model cooldown writes
	modelRateLimitCalls []modelRateLimitCall
	extraUpdateCalls    []extraUpdateCall // recorded extra update writes
}

// stubSmartRetryCache records sticky binding deletion performed during
// Antigravity retry feedback.
type stubSmartRetryCache struct {
	// GatewayCache embeds unused methods; DeleteSessionProviderID records
	// the tested sticky removal while unexpected cache operations dispatch
	// through the nil embedded implementation.
	session.GatewayCache // unused sticky cache operations
	// recorded sticky binding deletions
	deleteCalls []deleteSessionCall
}

// deleteSessionCall identifies one group/session binding deletion observed by
// the fixture.
type deleteSessionCall struct {
	groupID     int64  // observed sticky group identifier
	sessionHash string // observed sticky session discriminator
}

// TestAntigravityGatewayService_ForwardGemini_UsesConfiguredProjectFallback
// forwards native input using the configured project fallback credential. The
// captured v1internal request contains that selected project and exactly one
// upstream body is sent.
func TestAntigravityGatewayService_ForwardGemini_UsesConfiguredProjectFallback(t *testing.T) {
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)

	body, err := json.Marshal(map[string]any{
		"contents": []map[string]any{
			{"role": "user", "parts": []map[string]any{{"text": "hello"}}},
		},
	})
	require.NoError(t, err)
	c.Request = httptest.NewRequest(http.MethodPost, "/antigravity/v1beta/models/gemini-2.5-flash:streamGenerateContent", bytes.NewReader(body))

	upstreamBody := []byte("data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":1,\"candidatesTokenCount\":1}}}\n\n")
	upstream := &queuedHTTPUpstreamStub{
		responses: []*http.Response{
			{
				StatusCode: http.StatusOK,

				Header: http.Header{"Content-Type": []string{"text/event-stream"}},

				Body: io.NopCloser(bytes.NewReader(upstreamBody)),
			},
		},
	}
	svc := newAntigravityFixture(antigravityDependencies{
		settingService: newExecutionReadersFixture(&antigravitySettingRepoStub{}), options: fixtureOptions(&googleforward.Options{MaxLineSize: 500 * 1024 * 1024}),

		tokenProvider: newAntigravityTokenSourceForTest(nil),

		httpUpstream: upstream,
	})

	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           101,

			Name: "acc-configured-project",

			Platform: capability.PlatformAntigravity,

			Type: capability.ProviderTypeOAuth,

			Status: billing.StatusActive,

			Concurrency: 1,

			Credentials: map[string]any{
				"access_token": "token",

				"antigravity_project_id": "configured-project",

				"model_mapping": map[string]any{
					"gemini-2.5-flash": "gemini-2.5-flash",
				},
			},
		},
	}

	result, err := svc.ForwardGemini(context.Background(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), provider, "gemini-2.5-flash", "streamGenerateContent", true, body, false)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.requestBodies, 1)

	var wrapped map[string]any
	require.NoError(t, json.Unmarshal(upstream.requestBodies[0], &wrapped))
	require.Equal(t, "configured-project", wrapped["project"])
}

// TestAntigravityGatewayService_ForwardGemini_ImageUsesDefaultMappingAndOAuth
// forwards native image input with OAuth credentials and an inline-image
// response. Captured headers/action and project/model envelope match the
// provider, response modalities survive, and image count is one.
func TestAntigravityGatewayService_ForwardGemini_ImageUsesDefaultMappingAndOAuth(t *testing.T) {
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"draw a cat"}]}],"generationConfig":{"responseModalities":["TEXT","IMAGE"],"imageConfig":{"aspectRatio":"1:1"}}}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-3.1-flash-image:generateContent", bytes.NewReader(body))

	upstream := &queuedHTTPUpstreamStub{
		responses: []*http.Response{{
			StatusCode: http.StatusOK,

			Header: http.Header{"Content-Type": []string{"text/event-stream"}},

			Body: io.NopCloser(strings.NewReader(
				"data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"inlineData\":{\"mimeType\":\"image/png\",\"data\":\"aGVsbG8=\"}}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":1,\"candidatesTokenCount\":1}}}\n\n",
			)),
		}},

		onCall: func(req *http.Request, _ *queuedHTTPUpstreamStub) {
			require.Equal(t, "Bearer test-access-token", req.Header.Get("Authorization"))
			require.Equal(t, "application/json", req.Header.Get("Content-Type"))
			require.Contains(t, req.URL.String(), "/v1internal:streamGenerateContent?alt=sse")
		},
	}
	svc := newAntigravityFixture(antigravityDependencies{
		settingService: newExecutionReadersFixture(&antigravitySettingRepoStub{}), options: fixtureOptions(&googleforward.Options{MaxLineSize: 500 * 1024 * 1024}),

		tokenProvider: newAntigravityTokenSourceForTest(nil),

		httpUpstream: upstream,
	})
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           104,

			Name: "antigravity-image",

			Platform: capability.PlatformAntigravity,

			Type: capability.ProviderTypeOAuth,

			Status: billing.StatusActive,

			Concurrency: 1,

			Credentials: map[string]any{
				"access_token": "test-access-token",
				"project_id":   "test-project",
			},
		},
	}

	result, err := svc.ForwardGemini(context.Background(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), provider, "gemini-3.1-flash-image", "generateContent", true, body, false)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "gemini-3.1-flash-image", result.Model)
	require.Equal(t, "gemini-3.1-flash-image", result.UpstreamModel)
	require.Equal(t, 1, result.ImageCount)
	require.Len(t, upstream.requestBodies, 1)

	var wrapped map[string]any
	require.NoError(t, json.Unmarshal(upstream.requestBodies[0], &wrapped))
	require.Equal(t, "test-project", wrapped["project"])
	require.Equal(t, "gemini-3.1-flash-image", wrapped["model"])
	request, ok := wrapped["request"].(map[string]any)
	require.True(t, ok)
	generationConfig, ok := request["generationConfig"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"TEXT", "IMAGE"}, generationConfig["responseModalities"])
}

// TestAntigravityGatewayService_ForwardGemini_PreservesServerSideToolInvocationConfig
// forwards mixed native tools with includeServerSideToolInvocations enabled.
// The captured request retains the camelCase option and omits an alternate
// snake_case key after platform cleanup.
func TestAntigravityGatewayService_ForwardGemini_PreservesServerSideToolInvocationConfig(t *testing.T) {
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"tools":[{"functionDeclarations":[{"name":"get_weather","parameters":{"type":"object","additionalProperties":false}}]},{"googleSearch":{}}],"toolConfig":{"includeServerSideToolInvocations":true}}`)
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)
	body = bytes.ReplaceAll(body, []byte{92}, nil)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewReader(body))

	upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{
		StatusCode: http.StatusOK,

		Header: http.Header{"Content-Type": []string{"text/event-stream"}},

		Body: io.NopCloser(strings.NewReader("data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{}}}\n\n")),
	}}}
	svc := newAntigravityFixture(antigravityDependencies{
		settingService: newExecutionReadersFixture(&antigravitySettingRepoStub{}), options: fixtureOptions(&googleforward.Options{MaxLineSize: 500 * 1024 * 1024}),

		tokenProvider: newAntigravityTokenSourceForTest(nil),

		httpUpstream: upstream,
	})
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           103,
			Name:         "native-gemini",
			Platform:     capability.PlatformAntigravity,
			Type:         capability.ProviderTypeOAuth,
			Status:       billing.StatusActive,
			Concurrency:  1,

			Credentials: map[string]any{
				"access_token":  "token",
				"project_id":    "project-103",
				"model_mapping": map[string]any{"gemini-2.5-flash": "gemini-2.5-flash"},
			},
		},
	}

	result, err := svc.ForwardGemini(context.Background(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), provider, "gemini-2.5-flash", "generateContent", false, body, false)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.requestBodies, 1)

	var wrapped map[string]any
	require.NoError(t, json.Unmarshal(upstream.requestBodies[0], &wrapped))
	request, ok := wrapped["request"].(map[string]any)
	require.True(t, ok)
	toolConfig, ok := request["toolConfig"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, true, toolConfig["includeServerSideToolInvocations"])
	require.NotContains(t, toolConfig, "include_server_side_tool_invocations")
}

// TestAntigravityGatewayService_ForwardGemini_CleansParametersJSONSchemaBooleanEnum
// forwards a native Gemini request carrying functionDeclarations[].parametersJsonSchema
// with a boolean enum parameter matching MCP worktree schemas. The outbound
// v1internal request must migrate parametersJsonSchema to parameters, preserve
// the boolean parameter type with a description hint, and pass strict
// antigravity-schema validation.
func TestAntigravityGatewayService_ForwardGemini_CleansParametersJSONSchemaBooleanEnum(t *testing.T) {
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"create worktree"}]}],"tools":[{"functionDeclarations":[{"name":"mcp__codex_tui_create_worktree","parametersJsonSchema":{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","additionalProperties":false,"properties":{"allowAsync":{"type":"boolean","enum":[true]}},"required":["allowAsync"]}}]}]}`)
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:streamGenerateContent", bytes.NewReader(body))

	upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{}}}\n\n")),
	}}}
	svc := newAntigravityFixture(antigravityDependencies{
		settingService: newExecutionReadersFixture(&antigravitySettingRepoStub{}),
		options:        fixtureOptions(&googleforward.Options{MaxLineSize: 500 * 1024 * 1024}),
		tokenProvider:  newAntigravityTokenSourceForTest(nil),
		httpUpstream:   upstream,
	})
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           104,
			Name:         "native-gemini-json-schema",
			Platform:     capability.PlatformAntigravity,
			Type:         capability.ProviderTypeOAuth,
			Status:       billing.StatusActive,
			Concurrency:  1,
			Credentials: map[string]any{
				"access_token":  "token",
				"project_id":    "project-104",
				"model_mapping": map[string]any{"gemini-2.5-flash": "gemini-2.5-flash"},
			},
		},
	}

	result, err := svc.ForwardGemini(context.Background(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), provider, "gemini-2.5-flash", "streamGenerateContent", true, body, false)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.requestBodies, 1)

	innerRaw := gjson.GetBytes(upstream.requestBodies[0], "request").Raw
	require.NotEmpty(t, innerRaw)
	require.Empty(t, testkit.ValidateGeminiRequest([]byte(innerRaw), testkit.RequestValidationOptions{
		DialectRules: []string{"antigravity-schema"},
	}))
	require.False(t, gjson.Get(innerRaw, "tools.0.functionDeclarations.0.parametersJsonSchema").Exists())
	require.Equal(t, "boolean", gjson.Get(innerRaw, "tools.0.functionDeclarations.0.parameters.properties.allowAsync.type").String())
	require.False(t, gjson.Get(innerRaw, "tools.0.functionDeclarations.0.parameters.properties.allowAsync.enum").Exists())
	require.Equal(t, "[Constraint: enum: true]", gjson.Get(innerRaw, "tools.0.functionDeclarations.0.parameters.properties.allowAsync.description").String())
}

// TestAntigravityGatewayService_ForwardGemini_MissingProjectReturnsLocalError
// supplies native input with credentials lacking project data. Forwarding
// returns ErrProjectIDRequired and local status 400 before any upstream request
// body is recorded.
func TestAntigravityGatewayService_ForwardGemini_MissingProjectReturnsLocalError(t *testing.T) {
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)

	body, err := json.Marshal(map[string]any{
		"contents": []map[string]any{
			{"role": "user", "parts": []map[string]any{{"text": "hello"}}},
		},
	})
	require.NoError(t, err)
	c.Request = httptest.NewRequest(http.MethodPost, "/antigravity/v1beta/models/gemini-2.5-flash:streamGenerateContent", bytes.NewReader(body))

	upstream := &queuedHTTPUpstreamStub{}
	svc := newAntigravityFixture(antigravityDependencies{
		tokenProvider: newAntigravityTokenSourceForTest(nil),
		httpUpstream:  upstream,
	})

	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           102,

			Name: "acc-missing-project",

			Platform: capability.PlatformAntigravity,

			Type: capability.ProviderTypeOAuth,

			Status: billing.StatusActive,

			Concurrency: 1,

			Credentials: map[string]any{
				"access_token": "token",
				"model_mapping": map[string]any{
					"gemini-2.5-flash": "gemini-2.5-flash",
				},
			},
		},
	}

	result, err := svc.ForwardGemini(context.Background(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), provider, "gemini-2.5-flash", "streamGenerateContent", true, body, false)
	require.Nil(t, result)
	require.ErrorIs(t, err, antigravity.ErrProjectIDRequired)
	require.Equal(t, http.StatusBadRequest, writer.Code)
	require.Empty(t, upstream.requestBodies)
	require.Contains(t, writer.Body.String(), "project_id")
	require.NotContains(t, writer.Body.String(), `"project":""`)
}

// TestAntigravityGatewayService_ForwardGemini_ModelRateLimitTriggersFailover
// supplies a native model with an existing cooldown beyond short retry
// handling. The returned gateway failover carries status 503 and leaves forced
// cache billing false for this nonsticky call.
func TestAntigravityGatewayService_ForwardGemini_ModelRateLimitTriggersFailover(t *testing.T) {
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)

	body, err := json.Marshal(map[string]any{
		"contents": []map[string]any{
			{"role": "user", "parts": []map[string]any{{"text": "hi"}}},
		},
	})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewReader(body))
	c.Request = req

	// The rate-limit precheck requests a switch before upstream transport.
	svc := newAntigravityFixture(antigravityDependencies{
		tokenProvider: newAntigravityTokenSourceForTest(nil),

		httpUpstream: &httpUpstreamStub{resp: nil, err: nil},
	})

	// A 30-second cooldown exceeds the seven-second retry threshold.
	futureResetAt := time.Now().Add(30 * time.Second).Format(time.RFC3339)
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           2,

			Name: "acc-gemini-rate-limited",

			Platform: capability.PlatformAntigravity,

			Type: capability.ProviderTypeOAuth,

			Status: billing.StatusActive,

			Concurrency: 1,

			Credentials: map[string]any{
				"access_token": "token",
				"project_id":   "proj",
			},

			Extra: map[string]any{
				"model_rate_limits": map[string]any{
					"gemini-2.5-flash": map[string]any{
						"rate_limit_reset_at": futureResetAt,
					},
				},
			},
		},
	}

	result, err := svc.ForwardGemini(context.Background(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), provider, "gemini-2.5-flash", "generateContent", false, body, false)
	require.Nil(t, result, "ForwardGemini should not return result when model rate limited")
	require.NotNil(t, err, "ForwardGemini should return error")

	var failoverErr *forwardcore.UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr, "error should be UpstreamFailoverError to trigger provider switch")
	require.Equal(t, http.StatusServiceUnavailable, failoverErr.StatusCode)
	// A non-sticky switch does not force cache billing.
	require.False(t, failoverErr.ForceCacheBilling, "ForceCacheBilling should be false for non-sticky session")
}

// TestAntigravityGatewayService_ForwardGemini_StickySessionForceCacheBilling
// supplies the same long native cooldown with sticky selection enabled. The
// returned status-503 gateway failover retains the forced cache-billing flag
// for the provider switch.
func TestAntigravityGatewayService_ForwardGemini_StickySessionForceCacheBilling(t *testing.T) {
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)

	body, err := json.Marshal(map[string]any{
		"contents": []map[string]any{
			{"role": "user", "parts": []map[string]any{{"text": "hi"}}},
		},
	})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewReader(body))
	c.Request = req

	svc := newAntigravityFixture(antigravityDependencies{
		tokenProvider: newAntigravityTokenSourceForTest(nil),

		httpUpstream: &httpUpstreamStub{resp: nil, err: nil},
	})

	// A 30-second cooldown exceeds the seven-second retry threshold.
	futureResetAt := time.Now().Add(30 * time.Second).Format(time.RFC3339)
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           4,

			Name: "acc-gemini-sticky-rate-limited",

			Platform: capability.PlatformAntigravity,

			Type: capability.ProviderTypeOAuth,

			Status: billing.StatusActive,

			Concurrency: 1,

			Credentials: map[string]any{
				"access_token": "token",
				"project_id":   "proj",
			},

			Extra: map[string]any{
				"model_rate_limits": map[string]any{
					"gemini-2.5-flash": map[string]any{
						"rate_limit_reset_at": futureResetAt,
					},
				},
			},
		},
	}

	// Mark this request as sticky.
	result, err := svc.ForwardGemini(context.Background(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), provider, "gemini-2.5-flash", "generateContent", false, body, true)
	require.Nil(t, result, "ForwardGemini should not return result when model rate limited")
	require.NotNil(t, err, "ForwardGemini should return error")

	// A sticky-provider switch forces cache billing.
	var failoverErr *forwardcore.UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr, "error should be UpstreamFailoverError to trigger provider switch")
	require.Equal(t, http.StatusServiceUnavailable, failoverErr.StatusCode)
	require.True(t, failoverErr.ForceCacheBilling, "ForceCacheBilling should be true for sticky session switch")
}

// TestAntigravityGatewayService_ForwardGemini_ClearsStickySessionOnGeminiRateLimit
// returns model throttle evidence with an active group/session binding. Health
// records model and family cooldown keys, and retry feedback removes the
// supplied sticky binding once before failover.
func TestAntigravityGatewayService_ForwardGemini_ClearsStickySessionOnGeminiRateLimit(t *testing.T) {
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)

	body, err := json.Marshal(map[string]any{
		"contents": []map[string]any{
			{"role": "user", "parts": []map[string]any{{"text": "hi"}}},
		},
	})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-3-flash:generateContent", bytes.NewReader(body))
	c.Request = req

	respBody := []byte(`{
		"error": {
			"status": "RESOURCE_EXHAUSTED",
			"details": [
				{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "metadata": {"model": "gemini-3-flash"}, "reason": "RATE_LIMIT_EXCEEDED"},
				{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "15s"}
			]
		}
	}`)
	upstream := &httpUpstreamStub{resp: &http.Response{
		StatusCode: http.StatusTooManyRequests,

		Header: http.Header{},

		Body: io.NopCloser(bytes.NewReader(respBody)),
	}}
	repo := &stubAntigravityProviderRepo{}
	cache := &stubSmartRetryCache{}
	svc := newAntigravityFixture(antigravityDependencies{
		tokenProvider: newAntigravityTokenSourceForTest(nil),

		httpUpstream: upstream,

		providerRepo: repo,

		cache: cache,
	})

	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           44,

			Name: "acc-gemini-runtime-rate-limited",

			Platform: capability.PlatformAntigravity,

			Type: capability.ProviderTypeOAuth,

			Status: billing.StatusActive,

			Schedulable: true,

			Concurrency: 1,

			Credentials: map[string]any{
				"access_token": "token",

				"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),

				"project_id": "proj",
			},

			Extra: map[string]any{
				"mixed_scheduling": true,
			},
		},
	}

	result, err := svc.ForwardGemini(context.Background(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), provider, "gemini-3-flash", "generateContent", false, body, true, forwardcore.WithGeminiSession(77, "gemini:sticky-runtime"))

	require.Nil(t, result)
	var failoverErr *forwardcore.UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusServiceUnavailable, failoverErr.StatusCode)
	require.Len(t, repo.modelRateLimitCalls, 2)
	require.Equal(t, "gemini-3-flash", repo.modelRateLimitCalls[0].modelKey)
	require.Equal(t, "antigravity:gemini", repo.modelRateLimitCalls[1].modelKey)
	require.Len(t, cache.deleteCalls, 1)
	require.Equal(t, int64(77), cache.deleteCalls[0].groupID)
	require.Equal(t, "gemini:sticky-runtime", cache.deleteCalls[0].sessionHash)
}

// TestAntigravityGatewayService_ForwardGemini_BillsWithMappedModel maps native
// input to another provider model and reads a successful stream. Completion
// metadata keeps the original client model and reports the mapped model as
// UpstreamModel.
func TestAntigravityGatewayService_ForwardGemini_BillsWithMappedModel(t *testing.T) {
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)

	body, err := json.Marshal(map[string]any{
		"contents": []map[string]any{
			{"role": "user", "parts": []map[string]any{{"text": "hello"}}},
		},
	})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewReader(body))
	c.Request = req

	upstreamBody := []byte("data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":8,\"candidatesTokenCount\":3}}}\n\n")
	resp := &http.Response{
		StatusCode: http.StatusOK,

		Header: http.Header{"X-Request-Id": []string{"req-bill-2"}},

		Body: io.NopCloser(bytes.NewReader(upstreamBody)),
	}

	svc := newAntigravityFixture(antigravityDependencies{
		settingService: newExecutionReadersFixture(&antigravitySettingRepoStub{}), options: fixtureOptions(&googleforward.Options{MaxLineSize: 500 * 1024 * 1024}),

		tokenProvider: newAntigravityTokenSourceForTest(nil),

		httpUpstream: &httpUpstreamStub{resp: resp},
	})

	const mappedModel = "gemini-3-pro-high"
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           6,

			Name: "acc-gemini-billing",

			Platform: capability.PlatformAntigravity,

			Type: capability.ProviderTypeOAuth,

			Status: billing.StatusActive,

			Concurrency: 1,

			Credentials: map[string]any{
				"access_token": "token",

				"project_id": "proj",

				"model_mapping": map[string]any{
					"gemini-2.5-flash": mappedModel,
				},
			},
		},
	}

	result, err := svc.ForwardGemini(context.Background(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), provider, "gemini-2.5-flash", "generateContent", true, body, false)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "gemini-2.5-flash", result.Model)
	require.Equal(t, mappedModel, result.UpstreamModel)
}

// TestAntigravityGatewayService_ForwardGemini_RetriesCorruptedThoughtSignature
// returns signature failure followed by a successful response on the same
// provider. Two captured requests show corrupt signatures replaced by the
// compatibility sentinel and diagnostics record signature_error.
func TestAntigravityGatewayService_ForwardGemini_RetriesCorruptedThoughtSignature(t *testing.T) {
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)

	body, err := json.Marshal(map[string]any{
		"contents": []map[string]any{
			{"role": "user", "parts": []map[string]any{{"text": "hello"}}},

			{"role": "model", "parts": []map[string]any{{"text": "thinking", "thought": true, "thoughtSignature": "sig_bad_1"}}},

			{
				"role":  "model",
				"parts": []map[string]any{{"functionCall": map[string]any{"name": "toolA", "args": map[string]any{"x": 1}}, "thoughtSignature": "sig_bad_2"}},
			},
		},
	})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/antigravity/v1beta/models/gemini-3.1-pro-preview:streamGenerateContent", bytes.NewReader(body))
	c.Request = req

	firstRespBody := []byte(`{"response":{"error":{"code":400,"message":"Corrupted thought signature.","status":"INVALID_ARGUMENT"}}}`)
	secondRespBody := []byte("data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":8,\"candidatesTokenCount\":3}}}\n\n")

	upstream := &queuedHTTPUpstreamStub{
		responses: []*http.Response{
			{
				StatusCode: http.StatusBadRequest,

				Header: http.Header{
					"Content-Type": []string{"application/json"},
					"X-Request-Id": []string{"req-sig-1"},
				},

				Body: io.NopCloser(bytes.NewReader(firstRespBody)),
			},

			{
				StatusCode: http.StatusOK,

				Header: http.Header{
					"Content-Type": []string{"text/event-stream"},
					"X-Request-Id": []string{"req-sig-2"},
				},

				Body: io.NopCloser(bytes.NewReader(secondRespBody)),
			},
		},
	}

	svc := newAntigravityFixture(antigravityDependencies{
		settingService: newExecutionReadersFixture(&antigravitySettingRepoStub{}), options: fixtureOptions(&googleforward.Options{MaxLineSize: 500 * 1024 * 1024}),

		tokenProvider: newAntigravityTokenSourceForTest(nil),

		httpUpstream: upstream,
	})

	const originalModel = "gemini-3.1-pro-preview"
	const mappedModel = "gemini-3.1-pro-high"
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           7,

			Name: "acc-gemini-signature",

			Platform: capability.PlatformAntigravity,

			Type: capability.ProviderTypeOAuth,

			Status: billing.StatusActive,

			Concurrency: 1,

			Credentials: map[string]any{
				"access_token": "token",

				"project_id": "proj",

				"model_mapping": map[string]any{
					originalModel: mappedModel,
				},
			},
		},
	}

	result, err := svc.ForwardGemini(context.Background(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), provider, originalModel, "streamGenerateContent", true, body, false)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, originalModel, result.Model)
	require.Equal(t, mappedModel, result.UpstreamModel)
	require.Len(t, upstream.requestBodies, 2, "signature error should trigger exactly one retry")

	firstReq := string(upstream.requestBodies[0])
	secondReq := string(upstream.requestBodies[1])
	require.Contains(t, firstReq, `"thoughtSignature":"sig_bad_1"`)
	require.Contains(t, firstReq, `"thoughtSignature":"sig_bad_2"`)
	require.Contains(t, secondReq, `"thoughtSignature":"skip_thought_signature_validator"`)
	require.NotContains(t, secondReq, `"thoughtSignature":"sig_bad_1"`)
	require.NotContains(t, secondReq, `"thoughtSignature":"sig_bad_2"`)

	raw, ok := c.Get(gatewayhttp.OpsUpstreamErrorsKey)
	require.True(t, ok)
	events, ok := raw.([]*ops.OpsUpstreamErrorEvent)
	require.True(t, ok)
	require.NotEmpty(t, events)
	require.Equal(t, "signature_error", events[0].Kind)
}

// TestAntigravityGatewayService_ForwardGemini_SignatureRetryPropagatesFailover
// injects a model cooldown during the first signature-failure exchange.
// Recovery emits sticky failover with two diagnostic stages while the recorder
// confirms no second upstream request was sent.
func TestAntigravityGatewayService_ForwardGemini_SignatureRetryPropagatesFailover(t *testing.T) {
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)

	body, err := json.Marshal(map[string]any{
		"contents": []map[string]any{
			{"role": "user", "parts": []map[string]any{{"text": "hello"}}},

			{"role": "model", "parts": []map[string]any{{"text": "thinking", "thought": true, "thoughtSignature": "sig_bad_1"}}},
		},
	})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/antigravity/v1beta/models/gemini-3.1-pro-preview:streamGenerateContent", bytes.NewReader(body))
	c.Request = req

	firstRespBody := []byte(`{"response":{"error":{"code":400,"message":"Corrupted thought signature.","status":"INVALID_ARGUMENT"}}}`)

	const originalModel = "gemini-3.1-pro-preview"
	const mappedModel = "gemini-3.1-pro-high"
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           8,

			Name: "acc-gemini-signature-failover",

			Platform: capability.PlatformAntigravity,

			Type: capability.ProviderTypeOAuth,

			Status: billing.StatusActive,

			Concurrency: 1,

			Credentials: map[string]any{
				"access_token": "token",

				"project_id": "proj",

				"model_mapping": map[string]any{
					originalModel: mappedModel,
				},
			},
		},
	}

	upstream := &queuedHTTPUpstreamStub{
		responses: []*http.Response{
			{
				StatusCode: http.StatusBadRequest,

				Header: http.Header{
					"Content-Type": []string{"application/json"},
					"X-Request-Id": []string{"req-sig-failover-1"},
				},

				Body: io.NopCloser(bytes.NewReader(firstRespBody)),
			},
		},

		onCall: func(_ *http.Request, stub *queuedHTTPUpstreamStub) {
			if stub.callCount != 1 {
				return
			}
			// Advance the model window beyond short-retry handling
			// during transport, making recovery inspect the
			// replaced Extra map and stop before a second upstream
			// dispatch.
			futureResetAt := time.Now().Add(30 * time.Second).Format(time.RFC3339)
			provider.Record.Extra = map[string]any{
				"model_rate_limits": map[string]any{
					mappedModel: map[string]any{
						"rate_limit_reset_at": futureResetAt,
					},
				},
			}
		},
	}

	svc := newAntigravityFixture(antigravityDependencies{
		settingService: newExecutionReadersFixture(&antigravitySettingRepoStub{}), options: fixtureOptions(&googleforward.Options{MaxLineSize: 500 * 1024 * 1024}),

		tokenProvider: newAntigravityTokenSourceForTest(nil),

		httpUpstream: upstream,
	})

	result, err := svc.ForwardGemini(context.Background(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), provider, originalModel, "streamGenerateContent", true, body, true)
	require.Nil(t, result)

	var failoverErr *forwardcore.UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr, "signature retry should propagate failover instead of falling back to the original 400")
	require.Equal(t, http.StatusServiceUnavailable, failoverErr.StatusCode)
	require.True(t, failoverErr.ForceCacheBilling)
	require.Len(t, upstream.requestBodies, 1, "retry should stop at preflight failover and not issue a second upstream request")

	raw, ok := c.Get(gatewayhttp.OpsUpstreamErrorsKey)
	require.True(t, ok)
	events, ok := raw.([]*ops.OpsUpstreamErrorEvent)
	require.True(t, ok)
	require.Len(t, events, 2)
	require.Equal(t, "signature_error", events[0].Kind)
	require.Equal(t, "failover", events[1].Kind)
}

// TestAntigravityGatewayService_ForwardGemini_RecordsReasoningEffort executes
// native Gemini requests through Antigravity in buffered, streaming, and
// strip-effort modes. Generation results must keep normalized thinkingLevel
// even when effort_model_mapping_strip_effort removes the wrapped wire field,
// while countTokens leaves ReasoningEffort nil.
func TestAntigravityGatewayService_ForwardGemini_RecordsReasoningEffort(t *testing.T) {
	tests := []struct {
		name          string // scenario label for diagnostics
		action        string // Gemini native URL action
		stream        bool   // whether client requested streaming SSE
		body          string // native Gemini request JSON
		stripEffort   bool   // whether provider strips wire thinkingLevel after mapping
		wantEffort    string // expected recorded ReasoningEffort; empty expects nil
		wantWireLevel bool   // whether wrapped upstream request retains thinkingLevel
	}{
		{
			name:          "buffered HIGH",
			action:        "generateContent",
			stream:        false,
			body:          `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"}}}`,
			wantEffort:    "high",
			wantWireLevel: true,
		},
		{
			name:          "streaming HIGH",
			action:        "streamGenerateContent",
			stream:        true,
			body:          `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"}}}`,
			wantEffort:    "high",
			wantWireLevel: true,
		},
		{
			name:          "strip effort preserves recorded effort",
			action:        "generateContent",
			stream:        false,
			body:          `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"}}}`,
			stripEffort:   true,
			wantEffort:    "high",
			wantWireLevel: false,
		},
		{
			name:   "countTokens leaves effort nil",
			action: "countTokens",
			stream: false,
			body:   `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"}}}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			writer := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(writer)
			body := []byte(tc.body)
			c.Request = httptest.NewRequest(http.MethodPost, "/antigravity/v1beta/models/gemini-3.1-pro:"+tc.action, bytes.NewReader(body))

			upstreamBody := []byte("data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":1,\"candidatesTokenCount\":1}}}\n\n")
			upstream := &queuedHTTPUpstreamStub{
				responses: []*http.Response{
					{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       io.NopCloser(bytes.NewReader(upstreamBody)),
					},
				},
			}
			svc := newAntigravityFixture(antigravityDependencies{
				settingService: newExecutionReadersFixture(&antigravitySettingRepoStub{}),
				options:        fixtureOptions(&googleforward.Options{MaxLineSize: 500 * 1024 * 1024}),
				tokenProvider:  newAntigravityTokenSourceForTest(nil),
				httpUpstream:   upstream,
			})
			creds := map[string]any{
				"access_token": "token",
				"project_id":   "proj",
				"model_mapping": map[string]any{
					"gemini-3.1-pro": "gemini-3.1-pro",
				},
			}
			if tc.stripEffort {
				creds[providercore.EffortModelMappingCredentialKey] = map[string]any{
					"gemini-3.1-pro": map[string]any{"high": "gemini-3.1-pro-high"},
				}
				creds[providercore.EffortModelMappingStripEffortCredentialKey] = true
			}
			provider := &gatewayprovider.ExecutionProvider{
				Record: providercore.Record{
					LoadLocation: time.LoadLocation,
					ID:           102,
					Name:         "acc-gemini-effort",
					Platform:     capability.PlatformAntigravity,
					Type:         capability.ProviderTypeOAuth,
					Status:       billing.StatusActive,
					Concurrency:  1,
					Credentials:  creds,
				},
			}
			ctx := requeststate.WithRoutingReasoningEffort(
				context.Background(),
				requeststate.ExtractRoutingReasoningEffort(body, protocolcore.ProtocolGeminiGenerateContent),
			)

			result, err := svc.ForwardGemini(ctx, gatewayhttp.NewGoogleBoundary(c, svc.Options, true), provider, "gemini-3.1-pro", tc.action, tc.stream, body, false)
			require.NoError(t, err)
			require.NotNil(t, result)
			if tc.wantEffort == "" {
				require.Nil(t, result.ReasoningEffort)
				return
			}
			require.NotNil(t, result.ReasoningEffort)
			require.Equal(t, tc.wantEffort, *result.ReasoningEffort)
			require.Len(t, upstream.requestBodies, 1)
			hasLevel := gjson.GetBytes(upstream.requestBodies[0], "request.generationConfig.thinkingConfig.thinkingLevel").Exists() ||
				gjson.GetBytes(upstream.requestBodies[0], "request.generation_config.thinking_config.thinking_level").Exists()
			require.Equal(t, tc.wantWireLevel, hasLevel)
		})
	}
}

// SetRateLimited records the selected provider and cooldown deadline for
// assertions.
func (s *stubAntigravityProviderRepo) SetRateLimited(ctx context.Context, id int64, resetAt time.Time) error {
	s.rateCalls = append(s.rateCalls, rateLimitCall{providerID: id, resetAt: resetAt})
	return nil
}

// SetModelRateLimit records the selected provider, model key, and cooldown
// deadline.
func (s *stubAntigravityProviderRepo) SetModelRateLimit(ctx context.Context, id int64, modelKey string, resetAt time.Time, reason ...string) error {
	s.modelRateLimitCalls = append(s.modelRateLimitCalls, modelRateLimitCall{providerID: id, modelKey: modelKey, resetAt: resetAt})
	return nil
}

// UpdateExtra records provider identity and retains the supplied update map
// for assertions. The caller keeps its values stable until those observations
// have been inspected after forwarding.
func (s *stubAntigravityProviderRepo) UpdateExtra(ctx context.Context, id int64, updates map[string]any) error {
	s.extraUpdateCalls = append(s.extraUpdateCalls, extraUpdateCall{providerID: id, updates: updates})
	return nil
}

// DeleteSessionProviderID records the group and session discriminator removed
// by retry feedback.
func (c *stubSmartRetryCache) DeleteSessionProviderID(_ context.Context, groupID int64, sessionHash string) error {
	c.deleteCalls = append(c.deleteCalls, deleteSessionCall{groupID: groupID, sessionHash: sessionHash})
	return nil
}
