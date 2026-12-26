package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// routes_test.go verifies standard gateway middleware ordering on standalone
// aliases and rejection of retired /openai/v1 route branches.

// TestAntigravityModelsMountsStandardMiddleware verifies GET /antigravity/models
// executes body limit, request ID, Ops error logger, and endpoint normalization
// before ForceAntigravity and authentication.
func TestAntigravityModelsMountsStandardMiddleware(t *testing.T) {
	var order []string
	record := func(name string) gin.HandlerFunc {
		return func(c *gin.Context) {
			order = append(order, name)
			c.Next()
		}
	}
	noop := func(c *gin.Context) { c.Next() }

	engine := gin.New()
	RegisterGatewayRoutes(engine, RouteEndpoints{AntigravityModels: noop}, RouteMiddleware{
		BodyLimit:             record("bodyLimit"),
		TextBodyLimit:         noop,
		ClientRequestID:       record("clientRequestID"),
		OpsErrorLogger:        record("opsErrorLogger"),
		EndpointNormalization: record("endpointNorm"),
		ForceAntigravity: func(c *gin.Context) {
			order = append(order, "forceAntigravity")
			c.AbortWithStatus(http.StatusOK)
		},
		APIKeyAuth:            record("apiKeyAuth"),
		GoogleAPIKeyAuth:      noop,
		RequireGroupAnthropic: noop,
		RequireGroupGoogle:    noop,
		Access:                func(*gin.Context) RouteAccess { return RouteAccess{} },
		InstallClientProtocol: func(*gin.Context, protocol.ProtocolID) {},
		ObserveBusinessLimit:  func(*gin.Context, string) {},
	})

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/antigravity/models", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, []string{"bodyLimit", "clientRequestID", "opsErrorLogger", "endpointNorm", "forceAntigravity"}, order)
}

// TestIsOpenAICompatibleAPIKeyRequestExcludesRetiredPrefix verifies the retired
// /openai/v1/responses prefix no longer matches while active aliases do.
func TestIsOpenAICompatibleAPIKeyRequestExcludesRetiredPrefix(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/v1/responses", true},
		{"/v1/responses/compact", true},
		{"/responses", true},
		{"/backend-api/codex/responses", true},
		{"/openai/v1/responses", false},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, tc.path, nil)
		require.Equal(t, tc.want, IsOpenAICompatibleAPIKeyRequest(c), tc.path)
	}
}

// A Base64 search request can exceed the text budget on either alias. Fetch
// must retain its smaller JSON-only budget.
func TestDeepSeekSearchUsesMediaBodyLimit(t *testing.T) {
	noop := func(c *gin.Context) { c.Next() }
	ok := func(c *gin.Context) { c.Status(http.StatusOK) }
	engine := gin.New()
	RegisterGatewayRoutes(engine, RouteEndpoints{OperationRoutes: OperationRoutes{DeepSeekSearch: ok, DeepSeekFetch: ok}}, RouteMiddleware{
		BodyLimit:       func(c *gin.Context) { c.Header("X-Body-Limit", "media") },
		TextBodyLimit:   func(c *gin.Context) { c.Header("X-Body-Limit", "text") },
		ClientRequestID: noop, OpsErrorLogger: noop, EndpointNormalization: noop,
		ForceAntigravity: noop, APIKeyAuth: noop, GoogleAPIKeyAuth: noop, RequireGroupAnthropic: noop, RequireGroupGoogle: noop,
		Access:                func(*gin.Context) RouteAccess { return RouteAccess{} },
		InstallClientProtocol: func(*gin.Context, protocol.ProtocolID) {},
		ObserveBusinessLimit:  func(*gin.Context, string) {},
	})
	for path, want := range map[string]string{
		"/tools/search": "media", "/v1/tools/search": "media",
		"/tools/fetch": "text", "/v1/tools/fetch": "text",
	} {
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, want, rec.Header().Get("X-Body-Limit"), path)
	}
}
