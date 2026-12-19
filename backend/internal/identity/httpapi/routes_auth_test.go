package httpapi_test

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	identityhttp "github.com/TokenFlux/TokenRouter/internal/identity/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// routes_auth_test.go verifies unified rate-limit buckets, GET OAuth/logout
// rate-limit coverage, session route audit registration, and IsRequestHTTPS.

// TestIsRequestHTTPSRespectsSnapshotAndTLS checks that raw X-Forwarded-Proto is
// ignored without a trusted RequestOrigin snapshot, while TLS and trusted
// snapshots report HTTPS accurately.
func TestIsRequestHTTPSRespectsSnapshotAndTLS(t *testing.T) {
	gin.SetMode(gin.TestMode)

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	c.Request.Header.Set("X-Forwarded-Proto", "https")
	require.False(t, identityhttp.IsRequestHTTPS(c))

	httpx.SetRequestOrigin(c, "https://example.com", true)
	require.True(t, identityhttp.IsRequestHTTPS(c))

	tlsCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	tlsCtx.Request = httptest.NewRequest(http.MethodGet, "https://example.com/", nil)
	tlsCtx.Request.TLS = &tls.ConnectionState{}
	require.True(t, identityhttp.IsRequestHTTPS(tlsCtx))
}

// TestAuthRoutesRateLimitsAndSessionAudit checks that RegisterAuthenticationRoutes
// applies unified buckets across canonical/legacy pending routes, covers GET
// OAuth and POST /logout routes, and RegisterSessionRoutes attaches Audit.
func TestAuthRoutesRateLimitsAndSessionAudit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")

	type bucket struct {
		key    string
		limit  int
		window time.Duration
	}
	var seen []bucket
	var auditHits int
	noop := func(c *gin.Context) { c.Next() }
	guards := identityhttp.AuthRouteMiddleware{
		JWT:         noop,
		Audit:       func(c *gin.Context) { auditHits++; c.AbortWithStatus(http.StatusNoContent) },
		BackendAuth: noop,
		BackendUser: noop,
		Panel:       noop,
		Limit: func(key string, limit int, window time.Duration) gin.HandlerFunc {
			seen = append(seen, bucket{key: key, limit: limit, window: window})
			return noop
		},
	}
	endpoints := &identityhttp.AuthenticationHandler{
		Session:  &identityhttp.SessionHandler{},
		Pending:  &identityhttp.PendingHandler{},
		Bind:     &identityhttp.OAuthBindHandler{},
		LinuxDo:  &identityhttp.LinuxDoHandler{},
		WeChat:   &identityhttp.WeChatHandler{},
		OIDC:     &identityhttp.OIDCHandler{},
		Email:    &identityhttp.EmailOAuthHandler{},
		Google:   &identityhttp.GoogleOneTapHandler{},
		DingTalk: &identityhttp.DingTalkHandler{},
	}
	identityhttp.RegisterAuthenticationRoutes(v1, endpoints, &identityhttp.PasskeyHandler{}, guards, func(*gin.RouterGroup) {})
	identityhttp.RegisterSessionRoutes(v1, endpoints, guards)

	keys := make(map[string]bucket, len(seen))
	for _, b := range seen {
		if prev, ok := keys[b.key]; ok {
			require.Equal(t, prev, b, "bucket %s registered with inconsistent threshold", b.key)
		}
		keys[b.key] = b
	}
	require.Contains(t, keys, "auth-logout")
	for _, provider := range []string{"linuxdo", "wechat", "oidc", "github", "google", "dingtalk"} {
		require.Equal(t, 20, keys["oauth-"+provider+"-start"].limit)
		require.Equal(t, 30, keys["oauth-"+provider+"-callback"].limit)
	}
	require.Equal(t, 10, keys["oauth-pending-bind-login"].limit)
	require.Equal(t, 10, keys["oauth-pending-create-account"].limit)
	for _, legacy := range []string{
		"oauth-linuxdo-bind-login", "oauth-wechat-bind-login", "oauth-oidc-bind-login", "oauth-dingtalk-bind-login",
		"oauth-linuxdo-create-account", "oauth-wechat-create-account", "oauth-oidc-create-account", "oauth-dingtalk-create-account",
		"oauth-linuxdo-complete", "oauth-wechat-complete", "oauth-oidc-complete", "oauth-dingtalk-complete",
	} {
		require.NotContains(t, keys, legacy, "legacy bucket %s should share canonical pending bucket", legacy)
	}

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/revoke-all-sessions", nil))
	require.Equal(t, http.StatusNoContent, rec.Code)
	require.Equal(t, 1, auditHits)
}
