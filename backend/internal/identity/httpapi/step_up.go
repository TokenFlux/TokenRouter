package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// step_up.go checks session-specific TOTP grants before sensitive
// administrator requests proceed.
// Sensitive administrator operations require a recent TOTP grant for the
// requesting session when step-up is enabled. A recorded refresh-family ID
// identifies that session; requests with older context use a digest of their
// Authorization credential, and requests lacking both fail closed with an empty
// session key so grants are never shared across unrelated user sessions.
//
// Internal MCP calls require a confirmed session when step-up is enabled.
// Missing settings leave enforcement active, and grant lookup failures
// produce a service-unavailable response.

// StepUpSessionKey selects the session identifier used to store and check TOTP
// grants. A private principal overrides the compatibility session ID, even
// when the principal ID is empty.
//
// Requests with no usable session ID receive a digest of the Authorization
// credential, using its second field when there are exactly two fields. This
// separates legacy credentials belonging to one user without retaining
// credential text in the grant key. With neither a session ID nor an
// Authorization header, an empty string is returned so callers fail closed.
func StepUpSessionKey(c *gin.Context, _ int64) string {
	sid := c.GetString(authctx.ContextKeySessionID)
	if principal, ok := authctx.GetPrincipal(c); ok {
		sid = principal.SessionID
	}
	if sid != "" {
		return sid
	}
	authHeader := strings.TrimSpace(c.GetHeader("Authorization"))
	if authHeader != "" {
		parts := strings.Fields(authHeader)
		credential := authHeader
		if len(parts) == 2 {
			credential = parts[1]
		}
		sum := sha256.Sum256([]byte(credential))
		// Keep sixteen digest bytes, producing a 32-character legacy session suffix.
		return "legacy:" + hex.EncodeToString(sum[:16])
	}
	// Fail closed when neither a session ID nor a credential header is present.
	return ""
}

// StepUpAuth builds middleware that enforces recent TOTP verification before
// downstream handlers run. Register it after authentication, and supply user
// and grant readers whenever the runtime settings enable step-up.
func StepUpAuth(grantChecker StepUpGrantChecker, userReader UserReader, settings StepUpSettingReader) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !EnforceStepUp(c, grantChecker, userReader, settings) {
			return
		}
		c.Next()
	}
}

// EnforceStepUp checks the current credential, user TOTP state, and session
// grant before a sensitive operation. False means an error response was
// written and the Gin request aborted; nil settings keep checking enabled.
// User and grant readers are required on the enabled JWT path.
func EnforceStepUp(c *gin.Context, grantChecker StepUpGrantChecker, userReader UserReader, settings StepUpSettingReader) bool {
	// A disabled switch bypasses step-up for every credential kind. Missing
	// settings leave enforcement enabled.
	if settings != nil && !settings.IsStepUpEnabled(c.Request.Context()) {
		return true
	}

	if principal, ok := authctx.GetPrincipal(c); ok && principal.CredentialKind == "mcp_token" && principal.SessionID == "" {
		httpx.AbortWithError(c, 403, "STEP_UP_REQUIRED", "This operation requires browser confirmation with recent two-factor verification")
		return false
	}

	subject, ok := authctx.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		httpx.AbortWithError(c, 401, "UNAUTHORIZED", "Authorization required")
		return false
	}

	user, err := userReader.GetByID(c.Request.Context(), subject.UserID)
	if err != nil || user == nil {
		httpx.AbortWithError(c, 500, "INTERNAL_ERROR", "Failed to load user")
		return false
	}
	if !user.TotpEnabled {
		httpx.AbortWithError(c, 403, "STEP_UP_TOTP_NOT_ENABLED",
			"This operation requires two-factor authentication; please enable TOTP first")
		return false
	}

	sessionKey := StepUpSessionKey(c, subject.UserID)
	if sessionKey == "" {
		httpx.AbortWithError(c, 403, "STEP_UP_REQUIRED",
			"This operation requires recent two-factor verification")
		return false
	}
	granted, err := grantChecker.HasStepUpGrant(c.Request.Context(), subject.UserID, sessionKey)
	if err != nil {
		// An unavailable grant reader cannot establish recent verification, so
		// callers retry after a 503 rather than continuing the sensitive operation.
		httpx.AbortWithError(c, 503, "STEP_UP_UNAVAILABLE", "Step-up verification service unavailable")
		return false
	}
	if !granted {
		httpx.AbortWithError(c, 403, "STEP_UP_REQUIRED",
			"This operation requires recent two-factor verification")
		return false
	}

	return true
}
