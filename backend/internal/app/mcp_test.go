package app

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/config"
	identityprovider "github.com/TokenFlux/TokenRouter/internal/identity/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/crypto"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// countingMCPSettingsFixture counts GetValue calls forwarded to mcpSettingsFixture.
type countingMCPSettingsFixture struct {
	*mcpSettingsFixture
	reads atomic.Int64 // number of GetValue invocations
}

// mcp_test.go verifies browser-origin admission and durable MCP artifact encryption.
// The tests check that backend restarts can decrypt surviving files and configured
// TOTP encryption keeps its existing key. Browser admission and OAuth discovery
// use the same configured frontend origin.

// TestMCPArtifactCipherUsesDurableOAuthKey recreates encryption after a backend restart.
// A different temporary TOTP key must not prevent reading files encrypted with
// the persisted OAuth key, while a configured TOTP cipher retains its identity.
func TestMCPArtifactCipherUsesDurableOAuthKey(t *testing.T) {
	first, err := crypto.NewAESEncryptor(bytes.Repeat([]byte{1}, 32))
	require.NoError(t, err)
	second, err := crypto.NewAESEncryptor(bytes.Repeat([]byte{2}, 32))
	require.NoError(t, err)
	cfg := &config.Config{MCPOAuthSigningSecret: strings.Repeat("ab", 32)}
	a, err := mcpArtifactCipher(first, cfg)
	require.NoError(t, err)
	b, err := mcpArtifactCipher(second, cfg)
	require.NoError(t, err)
	ciphertext, err := a.Encrypt("protected fixture")
	require.NoError(t, err)
	plaintext, err := b.Decrypt(ciphertext)
	require.NoError(t, err)
	require.Equal(t, "protected fixture", plaintext)
	_, err = first.Decrypt(ciphertext)
	require.Error(t, err)
	cfg.Security.SecretEncryptionKeyConfigured = true
	original, err := mcpArtifactCipher(first, cfg)
	require.NoError(t, err)
	require.Same(t, first, original)
	cfg.Security.SecretEncryptionKeyConfigured = false
	cfg.MCPOAuthSigningSecret = ""
	_, err = mcpArtifactCipher(first, cfg)
	require.Error(t, err)
}

// TestMCPBrowserOriginUsesFrontendURL assembles the transport with a deployment site address.
// The configured browser must reach credential authentication, and the challenge
// must advertise discovery at that same public origin.
func TestMCPBrowserOriginUsesFrontendURL(t *testing.T) {
	repo := &mcpSettingsFixture{values: map[string]string{}}
	store := settings.New(repo)
	cfg := &config.Config{MCPOAuthSigningSecret: strings.Repeat("ab", 32)}
	cfg.Site.FrontendURL = "https://frontend.example"
	oauth := identityprovider.NewMCPOAuthServer(nil, nil, &mcpOAuthFrontend{store: store, frontendURL: cfg.Site.FrontendURL}, bytes.Repeat([]byte{4}, 32))
	handler, err := provideMCPHTTP(oauth, nil, nil, nil, nil, nil, nil, store, cfg)
	require.NoError(t, err)
	router := gin.New()
	require.NoError(t, handler.Mount(router, func(c *gin.Context) { c.Next() }, func(c *gin.Context) { c.Next() }))
	request := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	request.Header.Set("Origin", cfg.Site.FrontendURL)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusUnauthorized, response.Code)
	require.Contains(t, response.Header().Get("WWW-Authenticate"), "https://frontend.example/.well-known/oauth-protected-resource/mcp")
}

// GetValue increments the read counter and delegates to the embedded fixture.
func (s *countingMCPSettingsFixture) GetValue(ctx context.Context, key string) (string, error) {
	s.reads.Add(1)
	return s.mcpSettingsFixture.GetValue(ctx, key)
}

// TestMCPBrowserOriginCachesAndInvalidatesOnUpdate verifies that repeated
// browser-origin checks reuse the short-TTL cache and invalidate immediately
// when the settings store publishes an update. Publishing an API endpoint
// alone must not grant its origin access to the management transport.
func TestMCPBrowserOriginCachesAndInvalidatesOnUpdate(t *testing.T) {
	base := &mcpSettingsFixture{values: map[string]string{
		"frontend_url":  "https://first.example",
		"api_base_url":  "https://legacy.example/v1",
		"api_endpoints": `[{"name":"Public","endpoint":"https://models.example/v1"}]`,
	}}
	repo := &countingMCPSettingsFixture{mcpSettingsFixture: base}
	store := settings.New(repo)
	cfg := &config.Config{MCPOAuthSigningSecret: strings.Repeat("ab", 32)}
	cfg.Security.CORS.AllowedOrigins = []string{"https://allowed.example"}
	oauth := identityprovider.NewMCPOAuthServer(nil, nil, &mcpOAuthFrontend{store: store}, bytes.Repeat([]byte{4}, 32))
	handler, err := provideMCPHTTP(oauth, nil, nil, nil, nil, nil, nil, store, cfg)
	require.NoError(t, err)
	router := gin.New()
	require.NoError(t, handler.Mount(router, func(c *gin.Context) { c.Next() }, func(c *gin.Context) { c.Next() }))

	send := func(origin string) int {
		req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}

	require.Equal(t, http.StatusForbidden, send("https://unknown.example"))
	readsAfterFirst := repo.reads.Load()
	require.Positive(t, readsAfterFirst)
	require.Equal(t, http.StatusForbidden, send("https://models.example"))
	require.Equal(t, http.StatusForbidden, send("https://unknown.example"))
	require.Equal(t, readsAfterFirst, repo.reads.Load(), "second origin check should hit TTL cache")
	require.Equal(t, http.StatusForbidden, send("https://legacy.example"))
	// Explicit CORS entries and native clients still reach credential checks.
	require.Equal(t, http.StatusUnauthorized, send("https://allowed.example"))
	require.Equal(t, http.StatusUnauthorized, send(""))
	readsBeforeUpdate := repo.reads.Load()

	base.values["frontend_url"] = "https://second.example"
	base.values["api_endpoints"] = "[]"
	store.NotifyUpdated()
	require.Equal(t, http.StatusForbidden, send("https://legacy.example"))
	require.Greater(t, repo.reads.Load(), readsBeforeUpdate, "store update should invalidate origin cache")
	require.Equal(t, http.StatusForbidden, send("https://models.example"))
	require.Equal(t, http.StatusUnauthorized, send("https://second.example"))
}
