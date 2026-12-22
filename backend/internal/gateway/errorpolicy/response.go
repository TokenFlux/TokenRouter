package errorpolicy

import (
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
)

// response.go selects the public error after the owner of an operation has
// decided whether it can recover. The observed status and evidence used by
// health policy are never replaced with the administrator's display values.

// Response contains no provider identifiers, credentials or raw response body.
type Response struct {
	Status  int
	Type    string
	Message string
}

// ValidStatus excludes redirects and successful responses from error rules.
func ValidStatus(status int) bool { return status >= 400 && status <= 599 }

// RequestRejection reports statuses that describe the submitted payload. The
// caller must handle platform-specific transient and model failures first.
func RequestRejection(status int) bool {
	switch status {
	case 400, 413, 415, 422, 451:
		return true
	default:
		return false
	}
}

// ClientType maps a final logical status. Only use this for public errors,
// never to infer the origin of a failure or to make a recovery decision.
func ClientType(status int) string {
	switch {
	case status == 401:
		return "authentication_error"
	case status == 403 || status == 451:
		return "permission_error"
	case status == 404:
		return "not_found_error"
	case RequestRejection(status):
		return "invalid_request_error"
	case status == 429:
		return "rate_limit_error"
	case status == 529:
		return "overloaded_error"
	default:
		return "upstream_error"
	}
}

// MessagesType preserves Anthropic's specific size category in JSON and SSE.
func MessagesType(status int, kind string) string {
	if status == 413 {
		return "request_too_large"
	}
	return kind
}

// Rejection supplies a safe default for a terminal upstream rejection.
// Credentials, overload and access-state decisions are handled by the caller.
// @project-doc docs/interfaces/gateway_error_policy.md#terminal_error_mapping
func Rejection(status int) Response {
	var message string
	switch status {
	case 400:
		message = "Invalid request"
	case 404:
		message = "Resource not found"
	case 413:
		message = "Request payload is too large"
	case 415:
		message = "Unsupported media type"
	case 422:
		message = "Invalid request parameters"
	case 451:
		message = "Request rejected by upstream policy"
	case 429:
		message = "Upstream rate limit exceeded, please retry later"
	default:
		return Response{Status: 502, Type: "upstream_error", Message: "Upstream request failed"}
	}
	return Response{Status: status, Type: ClientType(status), Message: message}
}

// Resolve applies a matched rule once, keeping invalid legacy overrides out
// of HTTP writers. Only the selected message is exposed, never the raw body.
func (r *ErrorPassthroughRule) Resolve(upstreamStatus int, extracted string, fallback Response) Response {
	if r == nil {
		return fallback
	}
	status := fallback.Status
	switch {
	case r.PassthroughCode && ValidStatus(upstreamStatus):
		status = upstreamStatus
	case !r.PassthroughCode && r.ResponseCode != nil && ValidStatus(*r.ResponseCode):
		status = *r.ResponseCode
	}
	if !ValidStatus(status) {
		status = Rejection(upstreamStatus).Status
	}
	message := fallback.Message
	if r.PassthroughBody {
		if safe := strings.TrimSpace(logredact.RedactText(logredact.SanitizeUpstreamQueries(extracted))); safe != "" {
			message = safe
		}
	} else if r.CustomMessage != nil {
		message = *r.CustomMessage
	}
	if message == "" {
		message = Rejection(status).Message
	}
	return Response{Status: status, Type: ClientType(status), Message: message}
}

// MessagesEventStatus classifies the error type carried by an HTTP 200
// Messages stream before any health feedback or output projection.
func MessagesEventStatus(kind string) int {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "overloaded_error":
		return 529
	case "rate_limit_error":
		return 429
	case "authentication_error":
		return 401
	case "permission_error":
		return 403
	case "invalid_request_error":
		return 400
	case "request_too_large", "request_too_large_error":
		return 413
	case "not_found_error":
		return 404
	case "timeout_error", "gateway_timeout":
		return 504
	case "api_error", "internal_server_error", "server_error":
		return 500
	default:
		return 502
	}
}
