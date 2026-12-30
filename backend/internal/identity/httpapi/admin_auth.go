package httpapi

import (
	"context"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/server/adminapi"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// admin_auth.go authenticates public administrator requests against the
// current account. A WebSocket JWT subprotocol takes precedence over the
// Bearer header, including when that JWT fails validation.

// AdminAuth verifies management access and session binding before
// publishing a JWT principal to the remainder of the route chain.
// @project-doc docs/domains/identity_and_tenancy.md#authentication_boundaries
func AdminAuth(
	authService SessionAuth,
	userService UserReader,
	settingService BindingSettings,
	auditService AuthObserver,
) gin.HandlerFunc {
	return func(c *gin.Context) {
		var token string
		if IsWebSocketUpgradeRequest(c) {
			token = ExtractJWTFromWebSocketSubprotocol(c)
		}
		if token == "" {
			scheme, value, ok := strings.Cut(c.GetHeader("Authorization"), " ")
			if ok && strings.EqualFold(scheme, "Bearer") {
				token = strings.TrimSpace(value)
			}
		}
		if token == "" {
			httpx.AbortWithError(c, 401, "UNAUTHORIZED", "Authorization required")
			return
		}
		if !ValidateJWTForAdmin(c, token, authService, userService, settingService, auditService) {
			return
		}
		p, _ := authctx.GetPrincipal(c)
		runAdminRequest(c, func(ctx context.Context, op *adminapi.Operation) bool {
			u, err := userService.GetByID(ctx, p.UserID)
			if err != nil || u == nil || !u.IsActive() {
				return false
			}
			if u.IsAdmin() {
				return true
			}
			a, err := identity.ReadAdminAccess(ctx, userService, u.ID)
			return err == nil && DelegableOperation(a, op)
		})
	}
}

// IsWebSocketUpgradeRequest reports whether headers resemble a WebSocket
// upgrade request. Nil contexts or requests return false; Upgrade is trimmed
// and compared case-insensitively, and Connection is checked for an upgrade
// substring.
func IsWebSocketUpgradeRequest(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	upgrade := strings.ToLower(strings.TrimSpace(c.GetHeader("Upgrade")))
	if upgrade != "websocket" {
		return false
	}
	connection := strings.ToLower(c.GetHeader("Connection"))
	return strings.Contains(connection, "upgrade")
}

// ExtractJWTFromWebSocketSubprotocol returns the first nonempty credential in
// a case-sensitive jwt. subprotocol entry. It trims comma-separated entries
// and their credentials; missing headers or a nil context return an empty
// string.
func ExtractJWTFromWebSocketSubprotocol(c *gin.Context) string {
	if c == nil {
		return ""
	}
	raw := strings.TrimSpace(c.GetHeader("Sec-WebSocket-Protocol"))
	if raw == "" {
		return ""
	}

	// Browsers can supply credentials through WebSocket subprotocol entries. Read
	// the separate jwt. entry so the application protocol name can be negotiated
	// independently of the token.
	for part := range strings.SplitSeq(raw, ",") {
		p := strings.TrimSpace(part)
		if after, ok := strings.CutPrefix(p, "jwt."); ok {
			token := strings.TrimSpace(after)
			if token != "" {
				return token
			}
		}
	}
	return ""
}

// ValidateJWTForAdmin verifies current account status, management grants
// and configured session binding. False means the request was
// aborted with its authentication error; success records a JWT principal and
// auth_method before the caller runs downstream handlers.
func ValidateJWTForAdmin(
	c *gin.Context,
	token string,
	authService SessionAuth,
	userService UserReader,
	settingService BindingSettings,
	auditService AuthObserver,
) bool {
	claims, user, ok := validateCurrentJWT(c, token, authService, userService, settingService, auditService)
	if !ok {
		return false
	}

	if !user.IsAdmin() {
		access, err := identity.ReadAdminAccess(c.Request.Context(), userService, user.ID)
		if err != nil {
			httpx.AbortWithError(c, 503, "SERVICE_UNAVAILABLE", "Authorization unavailable")
			return false
		}
		if !access.CanEnter() {
			httpx.AbortWithError(c, 403, "FORBIDDEN", "Admin access required")
			return false
		}
		if !authorizeDelegated(c, access) {
			return false
		}
	}

	authctx.SetPrincipal(c, identity.Principal{UserID: user.ID, Role: user.Role, SessionID: claims.SessionID, CredentialKind: "jwt"}, user.Concurrency, user.Email)
	c.Set("auth_method", "jwt")

	return true
}
