package app

import (
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	identitypostgres "github.com/TokenFlux/TokenRouter/internal/identity/postgres"
	identityprovider "github.com/TokenFlux/TokenRouter/internal/identity/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/crypto"
	redisinfra "github.com/TokenFlux/TokenRouter/internal/infra/redis"
	mcphttp "github.com/TokenFlux/TokenRouter/internal/mcp/httpapi"
	mcpredis "github.com/TokenFlux/TokenRouter/internal/mcp/rediscache"
	"github.com/TokenFlux/TokenRouter/internal/pkg/querycache"
	"github.com/TokenFlux/TokenRouter/internal/settings"
	"github.com/TokenFlux/TokenRouter/internal/site"
)

// mcp.go assembles dedicated administrator credentials, shared temporary state,
// and the MCP transport. SQL grants are read directly for authorization; Redis
// holds expiring confirmations and encrypted file results. Browser origins come
// from explicit CORS entries and configured public site URLs, preventing an
// arbitrary Host header from establishing a trusted browser origin.

// provideMCPTokens binds token storage to live account reads and durable encryption.
// An unconfigured startup key is ephemeral, so issuance and credential copying
// remain unavailable until the deployment supplies its fixed TOTP encryption key.
func provideMCPTokens(db *sql.DB, users *identity.UserService, cipher identity.SecretEncryptor, cfg *config.Config, oauth *identityprovider.MCPOAuthServer) *identity.MCPTokenService {
	if cfg == nil || !cfg.Security.SecretEncryptionKeyConfigured {
		cipher = nil
	}
	service := identity.NewMCPTokenService(identitypostgres.NewMCPTokenStore(db), users, cipher)
	service.SetOAuth(oauth)
	return service
}

// provideMCPHTTP constructs the management transport using shared identity resources.
// Origin reads fail closed for unavailable dynamic URLs; explicit configured
// origins remain usable. Wildcard CORS entries never authorize MCP browser origins.
func provideMCPHTTP(oauth *identityprovider.MCPOAuthServer, tokens *identity.MCPTokenService, client *redis.Client, cipher identity.SecretEncryptor, totp *identity.TotpService, users *identity.UserService, identitySettings *identity.RuntimeSettings, store *settings.Store, cfg *config.Config) (*mcphttp.Handler, error) {
	var err error
	cipher, err = mcpArtifactCipher(cipher, cfg)
	if err != nil {
		return nil, err
	}
	const (
		originCacheKey = "origins"
		originCacheTTL = 15 * time.Second
	)
	originCache := querycache.NewTTLMap[[]string](originCacheTTL)
	if store != nil {
		store.Subscribe(func() { originCache.Delete(originCacheKey) })
	}
	appendOrigin := func(allowed []string, raw string) []string {
		parsed, parseErr := url.Parse(strings.TrimSpace(raw))
		if parseErr != nil || parsed.Host == "" || parsed.User != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") {
			return allowed
		}
		origin := parsed.Scheme + "://" + parsed.Host
		if slices.Contains(allowed, origin) {
			return allowed
		}
		return append(allowed, origin)
	}
	origins := func(ctx context.Context) []string {
		if cached, ok := originCache.Get(originCacheKey); ok {
			return slices.Clone(cached)
		}
		allowed := slices.Clone(cfg.Security.CORS.AllowedOrigins)
		cacheable := true
		if oauth != nil {
			status, statusErr := oauth.Status(ctx)
			if statusErr == nil && status.Issuer != "" {
				allowed = appendOrigin(allowed, status.Issuer)
			} else if statusErr != nil {
				cacheable = false
			}
		}
		if store != nil {
			if value, readErr := store.GetValue(ctx, "api_base_url"); readErr == nil {
				allowed = appendOrigin(allowed, value)
			} else if !errors.Is(readErr, settings.ErrSettingNotFound) {
				// Missing public URL configuration grants no extra browser origin;
				// skip caching on transient storage errors so recovery is immediate.
				cacheable = false
			}
			if frontendURL, readErr := site.ReadFrontendURLStrict(ctx, store, func() string { return cfg.Site.FrontendURL }); readErr == nil {
				allowed = appendOrigin(allowed, frontendURL)
			} else {
				cacheable = false
			}
		}
		if cacheable {
			originCache.SetDefault(originCacheKey, slices.Clone(allowed))
		}
		return allowed
	}
	return mcphttp.NewHandler(tokens, mcpredis.NewState(client, cipher), totp, users, identitySettings, mcphttp.Options{OAuth: oauth, Origins: origins, BrowserBaseURL: func(ctx context.Context) string {
		return site.ReadFrontendURL(ctx, store, func() string { return cfg.Site.FrontendURL })
	}, Limiter: redisinfra.NewFixedWindowLimiter(client, "mcp:rate:")}), nil
}

// mcpArtifactCipher selects a stable encryption key for shared temporary MCP files.
// Configured TOTP encryption retains the existing ciphertext format and key.
// Deployments with ephemeral TOTP configuration derive a separate artifact
// key from their independently persisted signing secret using a fixed HKDF context.
//
// This choice lets backend restarts decrypt surviving Redis file records while
// keeping the HMAC signing key distinct from the AES encryption key. An invalid
// persisted secret prevents transport construction; changing deployed key material
// can make earlier temporary files unavailable until their ordinary TTL expires.
func mcpArtifactCipher(existing identity.SecretEncryptor, cfg *config.Config) (identity.SecretEncryptor, error) {
	if cfg == nil || cfg.Security.SecretEncryptionKeyConfigured {
		return existing, nil
	}
	secret, err := hex.DecodeString(cfg.MCPOAuthSigningSecret)
	if err != nil || len(secret) != 32 {
		return nil, fmt.Errorf("MCP OAuth artifact secret is unavailable")
	}
	key, err := hkdf.Key(sha256.New, secret, nil, "TokenRouter MCP artifact encryption v1", 32)
	if err != nil {
		return nil, fmt.Errorf("derive MCP artifact key: %w", err)
	}
	return crypto.NewAESEncryptor(key)
}
