package httpapi

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	identityhttp "github.com/TokenFlux/TokenRouter/internal/identity/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	control "github.com/TokenFlux/TokenRouter/internal/mcp"
	"github.com/TokenFlux/TokenRouter/internal/server/adminapi"
)

// grants.go intersects delegated roles and credential scopes before discovery,
// issuance and delivery. Data flags are selectable but never executable.

func (h *Handler) canGrant(c *gin.Context, id string) bool {
	op, exists := h.catalog.Get(id)
	access, limited := authctx.DelegatedAccess(c.Request.Context())
	if !limited {
		return exists
	}
	if exists {
		return op.Access != adminapi.OwnMCP && identityhttp.DelegableOperation(access, op)
	}
	for _, data := range identityhttp.AdminDataPermissions() {
		if id == data.ID {
			return access.Allows(id)
		}
	}
	return false
}

func tokenAllowsOperation(token *identity.MCPToken, op *adminapi.Operation) bool {
	if !token.Allows(op.ID) {
		return false
	}
	if token.Delegated == nil {
		return true
	}
	return identityhttp.DelegableOperation(token.Delegated.Intersect(token.Permissions), op)
}

func artifactCurrent(token *identity.MCPToken, file *control.Artifact) bool {
	if file.TokenVersion == "" {
		return token.Delegated == nil
	}
	return file.TokenVersion == token.UpdatedAt.UTC().Format(time.RFC3339Nano)
}
