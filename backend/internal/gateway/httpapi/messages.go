package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// messages.go supplies client-group and request metadata used by text and counting.

type MessagesHTTPOptions struct {
	ForceCodexCLI bool // configured Codex client preparation
	// MaxBodyBytes limits lenient JSON normalization output, after the shared
	// body reader runs. Nonpositive selects the protocol normalizer's 64 MiB default.
	MaxBodyBytes int64
	// MaxSwitches and MaxGeminiSwitches retain configured switch counts from
	// assembly. Messages HTTP preparation stores them while execution owns attempt loops.
	// MaxSwitches: general provider switch allowance.
	// MaxGeminiSwitches: Gemini provider switch allowance.
	MaxSwitches, MaxGeminiSwitches int
}

// MessagesPrompt supplies request-body prompt replacement before admission
// reads its contents.
type MessagesPrompt interface {
	// ApplyUserPromptReplacementToBody returns request bytes with the configured
	// user-prompt policy applied for its protocol. Admission uses those bytes for
	// parsing, moderation and hashing, so callers pass the returned body onward.
	ApplyUserPromptReplacementToBody(context.Context, []byte, string) []byte
}

// MessagesBindings provides routing, funding, isolation, and moderation dependencies.
type MessagesBindings struct {
	PlanRoute           func(context.Context, *apikey.APIKey, string) routing.RoutePlan // request route planning callback
	ClientVersions      func(context.Context) (string, string)                          // runtime client version bounds
	ClientGroupFallback ClientGroupFallbackResolver                                     // authorized client group resolver
	Funding             interface {
		// CheckKey validates the supplied Key and optional subscription for funding
		// admission. Its final bool selects skipped RPM counting; Messages admission
		// passes false with an empty model and returns the admission error.
		CheckKey(context.Context, *apikey.APIKey, *billing.UserSubscription, string, bool) error
	} // request funding admission service
	Moderation ModerationPort // content moderation service
	// Errors is optional; nil retains existing request state so ordinary
	// protocol defaults apply when no service has been bound by another caller.
	Errors *errorpolicy.ErrorPassthroughService
	// IsolateSession is optional; an absent callback permits session admission.
	// A configured callback receives a copied key and the gateway isolation source.
	IsolateSession func(context.Context, *apikey.APIKey, int64, string, string) error
	CachedSession  func(context.Context, *int64, string) (int64, error) // sticky provider lookup callback
	// ObserveCompatibility runs when Messages returns after authenticated request
	// logging is created, including later admission errors; that path requires a callback.
	ObserveCompatibility func(*zap.Logger)
}

// SubscriptionFromContext returns the stored subscription pointer and whether
// its type matches. Missing or differently typed values return false; a stored
// typed-nil pointer returns nil with true, allowing callers to retain optional
// funding.
func SubscriptionFromContext(c *gin.Context) (*billing.UserSubscription, bool) {
	value, exists := c.Get("subscription")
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
