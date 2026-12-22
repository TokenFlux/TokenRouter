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

// OpenAIFailoverError carries final failure evidence and branch-specific
// client presentation. Its original Status and Body feed administrator rules;
// display fields serve classified errors before ordinary status mapping.
type OpenAIFailoverError struct {
	Platform       string // upstream identity from the failed exchange
	OutcomeUnknown bool   // unconfirmed resource write, unsafe to replay
	// Status, ClientStatus and CredentialStatus keep source status separate from
	// classified presentation. Status supplies rule and Ops evidence; the other
	// values are read only in their selected capacity or credential branch.
	// Status: original upstream failure status.
	// ClientStatus supplies the capacity branch's display status. A nonpositive
	// value selects 503 when CapacityShed has a nonblank ClientMessage.
	// ClientStatus: capacity rejection client status.
	// CredentialStatus: credential rejection client status.
	Status, ClientStatus, CredentialStatus int
	// ClientMessage, CredentialMessage, TooLargeMessage, SilentMessage,
	// CyberMessage and UpstreamMessage belong to the ordered presentation
	// branches. Protected messages precede rules; UpstreamMessage supplies
	// ordinary matching-rule output and the final upstream observation.
	// ClientMessage: capacity or continuation message; blank continuation uses
	// its fixed requirement message, and blank capacity skips that branch.
	// CredentialMessage: classified credential rejection message.
	// TooLargeMessage: classified request-size rejection message.
	// SilentMessage: classified silent-refusal rejection message.
	// CyberMessage: classified cyber-warning rejection message.
	// UpstreamMessage: ordinary upstream diagnostic message.
	ClientMessage, CredentialMessage, TooLargeMessage, SilentMessage, CyberMessage, UpstreamMessage string
	// upstream response retry headers
	Headers http.Header
	Body    []byte // original rule-matching response bytes
	// These flags identify protected failures and the fallback presentation.
	// TooLarge: request exceeds upstream limit.
	// ContinuationUnsupported: HTTP continuation capability missing.
	// Credential: provider credential failure classified.
	// CapacityShed: request-scoped capacity failure classified.
	// SilentRefusal: empty usable output classified.
	// CyberWarning: upstream cyber warning classified.
	TooLarge, ContinuationUnsupported, Credential, CapacityShed, SilentRefusal, CyberWarning bool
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
	if failure.OutcomeUnknown {
		write(c, http.StatusBadGateway, "write_outcome_unknown", failure.ClientMessage, started)
		return
	}
	if failure.ContinuationUnsupported {
		message := strings.TrimSpace(failure.ClientMessage)
		if message == "" {
			message = "previous_response_id requires a native Responses API-key provider with HTTP continuation enabled"
		}
		write(c, http.StatusBadRequest, "invalid_request_error", message, started)
		return
	}
	if !failure.TooLarge {
		CopyFailoverRetryAfter(c, failure.Headers)
	}
	if failure.Credential {
		write(c, failure.CredentialStatus, "upstream_error", failure.CredentialMessage, started)
		return
	}
	if failure.SilentRefusal {
		hooks.Upstream(c, failure.Status, failure.SilentMessage)
		write(c, http.StatusBadGateway, "upstream_error", failure.SilentMessage, started)
		return
	}
	if failure.CyberWarning {
		hooks.Upstream(c, failure.Status, failure.CyberMessage)
		status := failure.Status
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		write(c, status, "invalid_request_error", failure.CyberMessage, started)
		return
	}
	status, kind, message := MapOpenAIUpstreamError(failure.Status)
	if failure.TooLarge {
		status, kind, message = http.StatusRequestEntityTooLarge, "invalid_request_error", failure.TooLargeMessage
	} else if failure.CapacityShed && strings.TrimSpace(failure.ClientMessage) != "" {
		status, kind, message = failure.ClientStatus, "server_error", failure.ClientMessage
		if !errorpolicy.ValidStatus(status) {
			status = http.StatusServiceUnavailable
		}
	}
	observed := failure.UpstreamMessage
	if observed == "" && failure.TooLarge {
		observed = message
	}
	hooks.Upstream(c, failure.Status, observed)
	out := errorpolicy.Response{Status: status, Type: kind, Message: message}
	if rules != nil {
		if rule := rules.MatchRule(failure.Platform, failure.Status, failure.Body); rule != nil {
			out = rule.Resolve(failure.Status, failure.UpstreamMessage, out)
			if hooks.ApplyRuleObservation != nil {
				hooks.ApplyRuleObservation(c, rule)
			}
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
	if errorpolicy.RequestRejection(statusCode) && statusCode != http.StatusBadRequest {
		out := errorpolicy.Rejection(statusCode)
		return out.Status, out.Type, out.Message
	}
	switch statusCode {
	case 401:
		return http.StatusBadGateway, "upstream_error", "Upstream authentication failed, please contact administrator"
	case 403:
		return http.StatusBadGateway, "upstream_error", "Upstream access forbidden, please contact administrator"
	case 429:
		return http.StatusTooManyRequests, "rate_limit_error", "Upstream rate limit exceeded, please retry later"
	case 529:
		return http.StatusServiceUnavailable, "upstream_error", "Upstream service overloaded, please retry later"
	case 500, 502, 503, 504:
		return http.StatusBadGateway, "upstream_error", "Upstream service temporarily unavailable"
	default:
		return http.StatusBadGateway, "upstream_error", "Upstream request failed"
	}
}
