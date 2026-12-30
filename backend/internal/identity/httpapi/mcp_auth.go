package httpapi

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/server/adminapi"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// mcp_auth.go admits server-created MCP dispatches through the ordinary
// administrator route chain. Fresh token and owner reads keep permissions
// consistent with revocation and account changes between discovery and execution.
// Public requests without the private context record use normal authentication,
// so MCP credentials do not become REST administrator credentials.

// MCPAdminAuth accepts a route-bound internal dispatch or delegates public
// requests to normal administrator authentication. Approval sessions belong to
// the validated token owner and remain subject to the existing step-up middleware.
func MCPAdminAuth(tokens *identity.MCPTokenService, normal gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		dispatch, internal := authctx.GetMCPDispatch(c.Request.Context())
		if !internal {
			normal(c)
			return
		}
		if dispatch.Route != c.FullPath() || dispatch.Method != c.Request.Method {
			httpx.AbortWithError(c, 403, "MCP_ROUTE_MISMATCH", "Operation does not match the selected route")
			return
		}
		token, user, err := tokens.AuthorizeReference(c.Request.Context(), dispatch.Source, dispatch.TokenID, dispatch.Credential)
		if err != nil || !token.Allows(dispatch.OperationID) {
			httpx.AbortWithError(c, 403, "MCP_OPERATION_FORBIDDEN", "Operation is not authorized")
			return
		}
		if dispatch.TokenVersion != "" && token.UpdatedAt.UTC().Format(time.RFC3339Nano) != dispatch.TokenVersion {
			httpx.AbortWithError(c, 403, "MCP_APPROVAL_STALE", "Token settings changed before execution")
			return
		}
		if !user.IsAdmin() || token.RoleScoped {
			if token.Delegated == nil {
				httpx.AbortWithError(c, 403, "MCP_OPERATION_FORBIDDEN", "Missing management grant")
				return
			}
			access := token.Delegated.Intersect(token.Permissions)
			if !authorizeDelegated(c, access) {
				return
			}
		}
		authctx.SetPrincipal(c, identity.Principal{UserID: user.ID, Role: user.Role, CredentialKind: "mcp_token", SessionID: dispatch.SessionID}, user.Concurrency, user.Email)
		c.Set("auth_method", "mcp_token")
		c.Set("mcp_token_prefix", token.Prefix)
		c.Set("mcp_grant_version", token.UpdatedAt.UnixNano())
		runAdminRequest(c, func(ctx context.Context, op *adminapi.Operation) bool {
			live, _, err := tokens.AuthorizeReference(ctx, dispatch.Source, dispatch.TokenID, dispatch.Credential)
			return err == nil && live.Allows(dispatch.OperationID) && live.UpdatedAt.Equal(token.UpdatedAt)
		})
	}
}
