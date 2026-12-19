package httpapi

import (
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	ip "github.com/TokenFlux/TokenRouter/internal/server/clientip"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// session_binding.go attaches request binding observations and enforces
// access-token binding at HTTP authentication.
// Access-token binding depends on the client address and User-Agent used
// during issuance. Request middleware resolves the security address once and
// normalizes the header before adding a SessionBinding, so later issuance,
// verification, and audit records can read the same request values.
//
// Forwarded-address settings come from the gateway IP-restriction
// configuration. Readers use the injected binding when present and the
// trusted-proxy address otherwise. Binding enforcement accepts tokens with no
// stored digest or no current digest, and rejects differing nonempty digests
// after attempting refresh-family revocation. Revocation failure does not turn
// that rejected request into an authenticated one.

// SessionBindingContext resolves client-address settings and injects
// normalized binding data before downstream handlers run. Supply a nonnil
// settings callback; it is evaluated for each request.
//
// The normalized User-Agent is stored only in the request context SessionBinding
// rather than mutating the incoming request header. Security IP resolution uses
// configured forwarding headers when enabled and the trusted-proxy path
// otherwise. Internal in-process MCP dispatches preserve the outer client's
// captured SessionBinding instead of overwriting it with the loopback peer.
func SessionBindingContext(settings func() ForwardedIPSettings) gin.HandlerFunc {
	return func(c *gin.Context) {
		forwardedIPSettings := settings()
		ip.SetForwardedIPSettings(c, forwardedIPSettings.TrustForwardedIP, forwardedIPSettings.Headers)
		userAgent := httpx.NormalizePersistentText(c.Request.UserAgent(), authctx.MaxPersistentUserAgentBytes)
		var binding *identity.SessionBinding
		if dispatch, ok := authctx.GetMCPDispatch(c.Request.Context()); ok {
			if existing := identity.SessionBindingFromContext(c.Request.Context()); existing != nil && strings.TrimSpace(existing.IP) != "" {
				ua := httpx.NormalizePersistentText(existing.UserAgent, authctx.MaxPersistentUserAgentBytes)
				if ua == "" {
					ua = userAgent
				}
				binding = &identity.SessionBinding{
					IP:        existing.IP,
					UserAgent: ua,
				}
			} else if clientIP := strings.TrimSpace(dispatch.ClientIP); clientIP != "" {
				binding = &identity.SessionBinding{
					IP:        clientIP,
					UserAgent: userAgent,
				}
			}
		}
		if binding == nil {
			binding = &identity.SessionBinding{
				IP:        ip.GetSecurityClientIP(c, forwardedIPSettings.TrustForwardedIP),
				UserAgent: userAgent,
			}
		}
		c.Request = c.Request.WithContext(identity.WithSessionBinding(c.Request.Context(), binding))
		c.Next()
	}
}

// RequestSessionBinding returns the binding injected into this request when
// available. Otherwise it constructs a binding from the trusted-proxy address
// and normalized User-Agent; callers receive the injected pointer directly.
func RequestSessionBinding(c *gin.Context) *identity.SessionBinding {
	if binding := identity.SessionBindingFromContext(c.Request.Context()); binding != nil {
		return binding
	}
	// Direct handler calls have no captured forwarding policy. Use Gin's trusted
	// proxy resolution so an unconfigured raw forwarding header cannot supply
	// this binding's address.
	return &identity.SessionBinding{
		IP:        ip.GetTrustedClientIP(c),
		UserAgent: httpx.NormalizePersistentText(c.Request.UserAgent(), authctx.MaxPersistentUserAgentBytes),
	}
}

// SecurityClientIP returns the address used by authentication and security
// records. It uses a nonblank injected binding address, then the trusted-proxy
// resolver when the binding is absent or its address is blank.
func SecurityClientIP(c *gin.Context) string {
	if binding := identity.SessionBindingFromContext(c.Request.Context()); binding != nil &&
		strings.TrimSpace(binding.IP) != "" {
		return binding.IP
	}
	// An absent or blank captured address cannot identify the request for security
	// records, so clientip's security resolver supplies the usable address using
	// any captured request forwarding policy (defaulting to Gin's trusted proxies).
	return ip.GetSecurityClientIP(c, false)
}

// EnforceSessionBinding reports whether an access token passes the enabled
// request-binding check. Missing claims or stored hashes pass before consulting
// runtime settings, and disabled settings or an empty current hash also pass; a
// mismatch writes a 401 response and returns false.
//
// On mismatch it attempts family revocation and optionally records the user
// and request details for audit. The caller stops processing when false is
// returned. Family-revocation errors are discarded, so the current request
// remains denied even when session cleanup fails.
func EnforceSessionBinding(
	c *gin.Context,
	authService SessionAuth,
	settingService BindingSettings,
	auditService AuthObserver,
	claims *identity.JWTClaims,
) bool {
	// Tokens issued without a binding digest always pass regardless of the
	// runtime switch, so return before querying persistent runtime settings.
	if claims == nil || claims.BindingHash == "" {
		return true
	}
	if settingService == nil || !settingService.IsSessionBindingEnabled(c.Request.Context()) {
		return true
	}
	binding := RequestSessionBinding(c)
	current := binding.Hash()
	if current == "" || current == claims.BindingHash {
		return true
	}

	// Deny this request independently of refresh-family cleanup; an unavailable
	// revocation path leaves the mismatched access token rejected here.
	if authService != nil {
		_ = authService.RevokeSessionFamily(c.Request.Context(), claims.SessionID)
	}
	if auditService != nil {
		uid := claims.UserID
		path := c.FullPath()
		// Unmatched routes have no registered pattern, so retain the actual URL path
		// to keep the binding-mismatch audit attributable to this request.
		if path == "" {
			path = c.Request.URL.Path
		}
		auditService.RecordBindingMismatch(c.Request.Context(), BindingMismatchEvent{UserID: uid, Email: claims.Email, Role: claims.Role, Method: c.Request.Method, Path: path, ClientIP: binding.IP, UserAgent: httpx.NormalizePersistentText(c.Request.UserAgent(), authctx.MaxPersistentUserAgentBytes)})
	}
	httpx.AbortWithError(c, 401, "SESSION_BINDING_MISMATCH", "Session network fingerprint changed, please login again")
	return false
}
