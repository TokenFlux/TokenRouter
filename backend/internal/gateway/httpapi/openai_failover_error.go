package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
)

// openai_failover_error.go selects final OpenAI failover error presentation
// and relays bounded retry guidance.
// Provider retry exhaustion presents classification before administrator error
// rules. Oversized requests and unsupported continuation end first, followed
// by credential, capacity, silent-refusal and cyber-warning errors; a normal
// failure can then match the original status and body against OpenAI
// presentation rules.
//
// The original upstream evidence stays distinct from client display fields, so
// a credential or capacity classification can select its own status and
// message. Retry-After relay uses a bounded header policy accepting at most
// one week into the future, while the default status mapping hides provider
// authentication details behind gateway errors. Observation hooks run only on
// the corresponding final branch, and the stream-aware writer controls whether
// that presentation becomes JSON or a terminal event.

// OpenAIFailoverError carries one safe default and the original matching
// evidence. Protected responses never enter the administrator rule service.
type OpenAIFailoverError struct {
	Platform        string
	Status          int
	Body            []byte
	Headers         http.Header
	UpstreamMessage string
	Default         errorpolicy.Response
	Protected       bool
}

// ErrorRuleMatcher supplies final presentation rules for upstream failure
// evidence.
type ErrorRuleMatcher interface {
	// MatchRule returns the first applicable presentation rule for platform,
	// upstream status and body, or nil when none applies. Implementations keep
	// matching priority consistent with the configured rule order.
	MatchRule(string, int, []byte) *errorpolicy.ErrorPassthroughRule
}

// FailoverErrorHooks supplies synchronous upstream observation and
// matched-rule observation callbacks.
type FailoverErrorHooks struct {
	// final upstream error observation
	Upstream func(*gin.Context, int, string)
	// matched-rule monitoring and SLA observation hook
	ApplyRuleObservation func(*gin.Context, *errorpolicy.ErrorPassthroughRule)
}

// WriteOpenAIFailoverExhausted selects a final client presentation after
// provider retry ends. Callers supply observation hooks and a stream-aware
// writer. A nil failure uses the generic 502 mapping.
//
// Protect credentials and internal refusal evidence first. Rule matching
// uses the original failure even when recovery preserved a size-specific
// client status. No display override changes the provider's health result.
func WriteOpenAIFailoverExhausted(c *gin.Context, failure *OpenAIFailoverError, started bool, rules ErrorRuleMatcher, hooks FailoverErrorHooks, write func(*gin.Context, int, string, string, bool)) {
	if failure == nil {
		status, kind, message := MapOpenAIUpstreamError(http.StatusBadGateway)
		write(c, status, kind, message, started)
		return
	}
	out := failure.Default
	if out.Status == 0 {
		out.Status, out.Type, out.Message = MapOpenAIUpstreamError(failure.Status)
	}
	if hooks.Upstream != nil && failure.UpstreamMessage != "" {
		hooks.Upstream(c, failure.Status, failure.UpstreamMessage)
	}
	if !failure.Protected {
		if out.Status != http.StatusRequestEntityTooLarge {
			CopyFailoverRetryAfter(c, failure.Headers)
		}
		var rule *errorpolicy.ErrorPassthroughRule
		out, rule = selectFailure(c, rules, failure.Platform, failure.Status, failure.Body, out)
		if rule != nil && hooks.ApplyRuleObservation != nil {
			hooks.ApplyRuleObservation(c, rule)
		}
	}
	if out.Status != failure.Status && errorpolicy.RequestRejection(out.Status) && c != nil && c.Writer != nil && !c.Writer.Written() {
		c.Writer.Header().Del("Retry-After")
	}
	write(c, out.Status, out.Type, out.Message, started)
}

// CopyFailoverRetryAfter relays a trimmed, bounded upstream Retry-After value
// into the live HTTP response. Missing context or headers skip relay; overlong
// values, CR/LF and values rejected by IsSafeRetryAfter are ignored, leaving
// any current destination value unchanged.
func CopyFailoverRetryAfter(c *gin.Context, headers http.Header) {
	if c == nil || headers == nil {
		return
	}
	retryAfter := strings.TrimSpace(headers.Get("Retry-After"))
	// Bound header bytes and reject line breaks before parsing; only admitted
	// values are installed so retry metadata cannot inject another HTTP header line.
	if retryAfter == "" || len(retryAfter) > 128 || strings.ContainsAny(retryAfter, "\r\n") || !IsSafeRetryAfter(retryAfter) {
		return
	}
	c.Header("Retry-After", retryAfter)
}

// IsSafeRetryAfter accepts decimal delays up to seven days or HTTP dates no
// later than seven days from now. Zero seconds and past dates are accepted;
// numeric input uses uint32 parsing, and callers trim and reject header line
// breaks separately.
func IsSafeRetryAfter(value string) bool {
	digitsOnly := true
	for _, char := range value {
		if char < '0' || char > '9' {
			digitsOnly = false
			break
		}
	}
	if digitsOnly {
		seconds, err := strconv.ParseUint(value, 10, 32)
		// Bound decimal retry delays to the one-week relay window.
		return err == nil && seconds <= uint64((7*24*time.Hour)/time.Second)
	}
	retryAt, err := http.ParseTime(value)
	if err != nil {
		return false
	}
	// Date values use the same one-week upper relay bound.
	return !retryAt.After(time.Now().Add(7 * 24 * time.Hour))
}

// MapOpenAIUpstreamError maps upstream status to the default final client
// failure. Authentication and access failures become gateway errors, 429
// retains rate-limit status, 529 becomes unavailable, and unspecified statuses
// use generic 502 presentation.
func MapOpenAIUpstreamError(statusCode int) (int, string, string) {
	if statusCode == 400 || statusCode == 404 {
		return 502, "upstream_error", "Upstream request failed"
	}
	out := errorpolicy.UpstreamResponse(statusCode, false)
	return out.Status, out.Type, out.Message
}
