package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	identityhttp "github.com/TokenFlux/TokenRouter/internal/identity/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
)

// countedBindingSettings counts runtime session-binding switch queries and
// returns its configured flag.
type countedBindingSettings struct {
	enabled bool // configured runtime binding switch
	calls   int  // observed IsSessionBindingEnabled call count
}

// Request binding captures both forwarding policy and normalized User-Agent
// before authentication consumers run. The fixtures vary Gin trusted proxies
// and live configuration, checking injected address selection, header bounds,
// and direct-call behavior when no binding middleware ran.

// TestSessionBindingContextFollowsForwardedIPSwitch varies forwarding trust
// and Gin proxy configuration around one request. It checks the injected
// address, normalized agent, SecurityClientIP, and successful downstream
// execution.
func TestSessionBindingContextFollowsForwardedIPSwitch(t *testing.T) {
	for _, tc := range []struct {
		name           string   // forwarding policy case
		trustForwarded bool     // raw header trust switch
		trustedProxies []string // Gin trusted proxy addresses
		wantIP         string   // expected injected security address
	}{
		{name: "enabled switch takes over raw headers", trustForwarded: true, wantIP: "1.2.3.4"},
		{name: "disabled switch ignores untrusted headers", trustForwarded: false, wantIP: "127.0.0.1"},
		{name: "disabled switch uses configured Gin proxy", trustForwarded: false, trustedProxies: []string{"127.0.0.1"}, wantIP: "1.2.3.4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.SetForwardedClientIPSettings(tc.trustForwarded, cfg.ForwardedClientIPSettings().Headers)

			r := gin.New()
			require.NoError(t, r.SetTrustedProxies(tc.trustedProxies))
			r.Use(identityhttp.SessionBindingContext(func() identityhttp.ForwardedIPSettings {
				v := cfg.ForwardedClientIPSettings()
				return identityhttp.ForwardedIPSettings{TrustForwardedIP: v.TrustForwardedIP, Headers: v.Headers}
			}))
			r.GET("/t", func(c *gin.Context) {
				binding := identity.SessionBindingFromContext(c.Request.Context())
				require.NotNil(t, binding)
				require.Equal(t, tc.wantIP, binding.IP)
				require.Equal(t, "test-agent", binding.UserAgent)
				require.Equal(t, tc.wantIP, identityhttp.SecurityClientIP(c))
				c.Status(200)
			})

			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/t", nil)
			req.RemoteAddr = "127.0.0.1:54321"
			req.Header.Set("X-Real-IP", "1.2.3.4")
			req.Header.Set("User-Agent", "test-agent")
			r.ServeHTTP(w, req)

			require.Equal(t, 200, w.Code)
		})
	}
}

// TestSessionBindingContextSnapshotsForwardedModeAndHeaders changes live
// forwarding configuration after binding middleware captures the initial
// custom header. It checks that the request keeps its captured address while
// runtime settings reflect the change.
func TestSessionBindingContextSnapshotsForwardedModeAndHeaders(t *testing.T) {
	cfg := &config.Config{}
	cfg.SetForwardedClientIPSettings(true, []string{"X-Initial-IP"})

	r := gin.New()
	require.NoError(t, r.SetTrustedProxies(nil))
	r.Use(identityhttp.SessionBindingContext(func() identityhttp.ForwardedIPSettings {
		v := cfg.ForwardedClientIPSettings()
		return identityhttp.ForwardedIPSettings{TrustForwardedIP: v.TrustForwardedIP, Headers: v.Headers}
	}))
	r.GET("/t", func(c *gin.Context) {
		binding := identity.SessionBindingFromContext(c.Request.Context())
		require.NotNil(t, binding)
		require.Equal(t, "1.2.3.4", binding.IP)

		// Change live settings after middleware captures this request, so the later
		// client-IP reader must select the captured mode and header list.
		cfg.SetForwardedClientIPSettings(false, []string{"X-Changed-IP"})
		require.Equal(t, "1.2.3.4", clientip.GetSecurityClientIP(c, false))
		c.Status(200)
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/t", nil)
	req.RemoteAddr = "9.9.9.9:12345"
	req.Header.Set("X-Initial-IP", "1.2.3.4")
	req.Header.Set("X-Changed-IP", "4.4.4.4")
	req.Header.Set("X-Real-IP", "8.8.8.8")
	r.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code)
	runtimeSettings := cfg.ForwardedClientIPSettings()
	require.False(t, runtimeSettings.TrustForwardedIP)
	require.Equal(t, []string{"X-Changed-IP"}, runtimeSettings.Headers)
}

// TestSessionBindingContextBoundsPersistedUserAgent sends an oversized ASCII
// User-Agent through binding middleware. It checks that stored binding text
// reaches the byte cap while leaving the original request header unmodified.
func TestSessionBindingContextBoundsPersistedUserAgent(t *testing.T) {
	cfg := &config.Config{}
	r := gin.New()
	rawUA := strings.Repeat("u", 2048)
	r.Use(identityhttp.SessionBindingContext(func() identityhttp.ForwardedIPSettings {
		v := cfg.ForwardedClientIPSettings()
		return identityhttp.ForwardedIPSettings{TrustForwardedIP: v.TrustForwardedIP, Headers: v.Headers}
	}))
	r.GET("/t", func(c *gin.Context) {
		binding := identity.SessionBindingFromContext(c.Request.Context())
		require.Len(t, binding.UserAgent, authctx.MaxPersistentUserAgentBytes)
		require.Equal(t, rawUA, c.Request.UserAgent())
		c.Status(200)
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/t", nil)
	req.Header.Set("User-Agent", rawUA)
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code)
}

// TestSecurityClientIPFallsBackWithoutInjectedBinding omits binding middleware
// and supplies an untrusted forwarding header. It checks that SecurityClientIP
// returns the peer address from Gin proxy resolution.
func TestSecurityClientIPFallsBackWithoutInjectedBinding(t *testing.T) {
	r := gin.New()
	require.NoError(t, r.SetTrustedProxies(nil))
	r.GET("/t", func(c *gin.Context) {
		c.String(200, identityhttp.SecurityClientIP(c))
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/t", nil)
	req.RemoteAddr = "9.9.9.9:12345"
	req.Header.Set("X-Real-IP", "1.2.3.4")
	r.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code)
	require.Equal(t, "9.9.9.9", w.Body.String())
}

// TestRequestSessionBindingPrefersInjectedBinding enables forwarding and
// supplies a fixed address and User-Agent. It checks that the helper returns a
// hash matching those middleware-captured request values.
func TestRequestSessionBindingPrefersInjectedBinding(t *testing.T) {
	cfg := &config.Config{}
	cfg.SetForwardedClientIPSettings(true, cfg.ForwardedClientIPSettings().Headers)

	r := gin.New()
	require.NoError(t, r.SetTrustedProxies([]string{"127.0.0.1"}))
	r.Use(identityhttp.SessionBindingContext(func() identityhttp.ForwardedIPSettings {
		v := cfg.ForwardedClientIPSettings()
		return identityhttp.ForwardedIPSettings{TrustForwardedIP: v.TrustForwardedIP, Headers: v.Headers}
	}))
	r.GET("/t", func(c *gin.Context) {
		issued := &identity.SessionBinding{IP: "1.2.3.4", UserAgent: "test-agent"}
		require.Equal(t, issued.Hash(), identityhttp.RequestSessionBinding(c).Hash())
		c.Status(200)
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/t", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("X-Real-IP", "1.2.3.4")
	req.Header.Set("User-Agent", "test-agent")
	r.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code)
}

// IsSessionBindingEnabled increments calls and returns the configured switch.
func (s *countedBindingSettings) IsSessionBindingEnabled(context.Context) bool {
	s.calls++
	return s.enabled
}

// TestEnforceSessionBindingSkipsSettingsLookupWithoutStoredDigest supplies nil
// claims and unbound access-token claims alongside bound claims. Unbound tokens
// must return true without querying runtime settings, while bound tokens still
// consult settings and enforce fingerprint mismatches.
func TestEnforceSessionBindingSkipsSettingsLookupWithoutStoredDigest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	settings := &countedBindingSettings{enabled: true}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	c.Request.RemoteAddr = "127.0.0.1:12345"
	c.Request.Header.Set("User-Agent", "agent-a")

	require.True(t, identityhttp.EnforceSessionBinding(c, nil, settings, nil, nil))
	require.True(t, identityhttp.EnforceSessionBinding(c, nil, settings, nil, &identity.JWTClaims{UserID: 7}))
	require.Equal(t, 0, settings.calls)

	matching := (&identity.SessionBinding{IP: "127.0.0.1", UserAgent: "agent-a"}).Hash()
	require.True(t, identityhttp.EnforceSessionBinding(c, nil, settings, nil, &identity.JWTClaims{UserID: 7, BindingHash: matching}))
	require.Equal(t, 1, settings.calls)

	mismatched := (&identity.SessionBinding{IP: "9.9.9.9", UserAgent: "agent-b"}).Hash()
	require.False(t, identityhttp.EnforceSessionBinding(c, nil, settings, nil, &identity.JWTClaims{UserID: 7, BindingHash: mismatched}))
	require.Equal(t, 2, settings.calls)
	require.Equal(t, http.StatusUnauthorized, w.Code)
}

// TestSessionBindingContextPreservesMCPDispatchClient verifies that internal
// in-process MCP dispatches retain the outer client's captured IP (and
// dispatch ClientIP fallback) instead of overwriting them with loopback.
func TestSessionBindingContextPreservesMCPDispatchClient(t *testing.T) {
	cfg := &config.Config{}
	r := gin.New()
	require.NoError(t, r.SetTrustedProxies(nil))
	r.Use(identityhttp.SessionBindingContext(func() identityhttp.ForwardedIPSettings {
		return identityhttp.ForwardedIPSettings{TrustForwardedIP: cfg.ForwardedClientIPSettings().TrustForwardedIP}
	}))
	r.GET("/t", func(c *gin.Context) {
		binding := identity.SessionBindingFromContext(c.Request.Context())
		require.NotNil(t, binding)
		c.JSON(http.StatusOK, gin.H{"ip": binding.IP, "ua": binding.UserAgent})
	})

	// Case 1: existing SessionBinding on MCP dispatch context.
	ctx := identity.WithSessionBinding(t.Context(), &identity.SessionBinding{IP: "198.51.100.20", UserAgent: strings.Repeat("a", 600)})
	ctx = authctx.WithMCPDispatch(ctx, authctx.MCPDispatch{ClientIP: "198.51.100.20"})
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/t", nil)
	req.RemoteAddr = "127.0.0.1:40000"
	req.Header.Set("User-Agent", "inner-agent")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"ip":"198.51.100.20"`)
	require.Contains(t, w.Body.String(), `"ua":"`+strings.Repeat("a", authctx.MaxPersistentUserAgentBytes)+`"`)

	// Case 2: only dispatch.ClientIP is present (no SessionBinding yet).
	ctx2 := authctx.WithMCPDispatch(t.Context(), authctx.MCPDispatch{ClientIP: "203.0.113.9"})
	req2 := httptest.NewRequestWithContext(ctx2, http.MethodGet, "/t", nil)
	req2.RemoteAddr = "127.0.0.1:40001"
	req2.Header.Set("User-Agent", "outer-agent")
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	require.Equal(t, http.StatusOK, w2.Code)
	require.Contains(t, w2.Body.String(), `"ip":"203.0.113.9"`)
	require.Contains(t, w2.Body.String(), `"ua":"outer-agent"`)
}
