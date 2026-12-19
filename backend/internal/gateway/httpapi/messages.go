package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
)

// messages.go supplies client-group and request metadata used by text and counting.

// MessagesPrompt supplies request-body prompt replacement before admission
// reads its contents.
type MessagesPrompt interface {
	// ApplyUserPromptReplacementToBody returns request bytes with the configured
	// user-prompt policy applied for its protocol. Admission uses those bytes for
	// parsing, moderation and hashing, so callers pass the returned body onward.
	ApplyUserPromptReplacementToBody(context.Context, []byte, string) []byte
}

// SubscriptionFromContext returns the stored subscription pointer and whether
// its type matches. Missing or differently typed values return false; a stored
// typed-nil pointer returns nil with true, allowing callers to retain optional
// funding.
func SubscriptionFromContext(c *gin.Context) (*billing.UserSubscription, bool) {
	value, exists := c.Get(ContextKeySubscription)
	if !exists {
		return nil, false
	}
	sub, ok := value.(*billing.UserSubscription)
	return sub, ok
}

// MetadataSessionID returns the trimmed session identity from recognized
// Anthropic metadata text. Empty, malformed or unrecognized metadata returns
// empty, so the handler can skip explicit-session ownership checks for that
// input.
func MetadataSessionID(raw string) string {
	parsed := anthropic.ParseMetadataUserID(raw)
	// Unrecognized metadata supplies no explicit session identity, leaving this
	// handler to rely on ordinary sticky hashing without an ownership check.
	if parsed == nil {
		return ""
	}
	return strings.TrimSpace(parsed.SessionID)
}

// ModerationHTTPStatus returns the decision's HTTP error status when it is
// between 400 and 599. Nil or out-of-range status uses 403; callers separately
// decide whether the decision blocks the request.
func ModerationHTTPStatus(decision *moderation.Decision) int {
	// Accept only HTTP error statuses from moderation decisions.
	if decision == nil || decision.StatusCode < 400 || decision.StatusCode > 599 {
		return http.StatusForbidden
	}
	return decision.StatusCode
}
