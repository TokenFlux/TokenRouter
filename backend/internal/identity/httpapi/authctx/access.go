package authctx

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/identity"
)

// access.go propagates an immutable delegated grant set to request-specific
// field, export and resource checks. Unrestricted actors use the normal guards.

type delegatedAccessKey struct{}

// WithAccess installs the verified role union or its intersection with a credential.
func WithAccess(c *gin.Context, access identity.AdminAccess) {
	ctx := context.WithValue(c.Request.Context(), delegatedAccessKey{}, access)
	c.Request = c.Request.WithContext(ctx)
}

// DelegatedAccess reports whether this request was admitted as a restricted actor.
func DelegatedAccess(ctx context.Context) (identity.AdminAccess, bool) {
	a, ok := ctx.Value(delegatedAccessKey{}).(identity.AdminAccess)
	return a, ok
}

// Allowed checks secondary grants once normal route authentication has succeeded.
func Allowed(c *gin.Context, id string) bool {
	a, limited := DelegatedAccess(c.Request.Context())
	return !limited || a.Allows(id)
}
