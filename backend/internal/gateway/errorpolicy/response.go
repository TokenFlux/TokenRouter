package errorpolicy

import (
	"regexp"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

var (
	// response.go selects the public error after the owner of an operation has
	// decided whether it can recover. The observed status and evidence used by
	// health policy are never replaced with the administrator's display values.

	// Restrict public size hints to a bounded decimal followed by a unit and
	// directly preceded by limit wording. Never copy the surrounding message.
	sizeHint = regexp.MustCompile(`(?i)\b(?:exceed(?:s|ed)?(?: the)?|larger than|limit(?: of| is)?|maximum(?: size)?(?: of| is)?)[ \t:]+([1-9][0-9]{0,8}(?:\.[0-9]{1,3})?)[ \t]*(bytes?|[kmgt]i?b)\b`)

	// diagnosticURL strips the whole URL, including paths and credentials.
	diagnosticURL = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s]+`)
	// Diagnostic credentials and echoed input may span multiple words.
	// Redacting a single assignment token would still disclose the suffix.
	privateDiagnostic = regexp.MustCompile(`(?i)\b(?:bearer\s+|sk-[a-z0-9]|(?:authorization|cookie|prompt|x-api-key|api_key|token)["']?\s*[:=])`)
)

// Response contains no provider identifiers, credentials or raw response body.
type Response struct {
	Status  int
	Type    string
	Message string
}

// Failure retains source and policy status independently of terminal display.
// EventStatus is zero for inferred errors and ordinary HTTP rejections.
type Failure struct {
	HTTPStatus  int
	EventStatus int
	Status      int
}

// PayloadLimitMessage never exposes upstream URLs, project IDs or prompt
// fragments, including when a rule changes the public status.
func PayloadLimitMessage(raw string) string {
	if match := sizeHint.FindStringSubmatch(raw[:min(len(raw), 1024)]); match != nil {
		return "Request payload exceeds the " + match[1] + " " + match[2] + " limit."
	}
	return Rejection(413).Message
}

// SafeMessage rejects diagnostic material whose private extent is unknown.
// A caller can fall back to its protocol's generic public message.
func SafeMessage(raw string) string {
	if strings.Contains(raw, "://") {
		raw = diagnosticURL.ReplaceAllString(raw, "[URL]")
	}
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "://") || strings.Contains(lower, "projects/") || strings.Contains(lower, "private_key") || privateDiagnostic.MatchString(raw) {
		return ""
	}
	return strings.TrimSpace(logredact.RedactText(logredact.SanitizeUpstreamQueries(raw)))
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
		if upstreamStatus == 413 {
			message = PayloadLimitMessage(extracted)
		} else if safe := SafeMessage(extracted); safe != "" {
			message = safe
		} else if strings.TrimSpace(extracted) != "" {
			message = Rejection(status).Message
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

// CodeCompatible checks a machine-readable reason independently of whether
// the provider also supplied a type. Unknown details are retained only when
// the category is compatible with the same logical status.
func CodeCompatible(status int, code, kind string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "context_length_exceeded", "context_too_large":
		return status == 400 || status == 413
	case "request_too_large", "request_too_large_error", "payload_too_large", "request_body_too_large":
		return status == 413
	case "rate_limit_error", "rate_limit_exceeded", "insufficient_quota", "usage_limit_reached", "usage_limit_exceeded":
		return status == 429
	case "authentication_error", "invalid_api_key", "unauthorized":
		return status == 401
	case "permission_error", "forbidden":
		return status == 403 || status == 451
	case "not_found_error", "resource_not_found":
		return status == 404
	case "invalid_request_error", "invalid_request":
		return ClientType(status) == "invalid_request_error"
	case "server_error", "upstream_error", "internal_error", "server_is_overloaded", "overloaded_error":
		return status >= 500
	}
	return kind == "" || kind == ClientType(status)
}

// GatewayStatus masks upstream server failures after recovery is exhausted.
func GatewayStatus(status int) int {
	if status >= 500 {
		return 502
	}
	return status
}

// GoogleRejection uses the numeric refusal even when RESOURCE_EXHAUSTED
// describes both quota and size. Only pool diagnostics may use input details.
func GoogleRejection(status int, upstreamMsg string, messages, pool bool) Response {
	out := Rejection(status)
	if messages {
		switch status {
		case 400:
			if safe := SafeMessage(upstreamMsg); safe != "" {
				out.Message = safe
			}
		case 401:
			out.Type = "authentication_error"
			out.Message = "Upstream authentication failed, please contact administrator"
		case 403:
			out.Type = "permission_error"
			out.Message = "Upstream access forbidden, please contact administrator"
		case 500, 502, 503, 504:
			switch status {
			case 503:
				out.Type = "overloaded_error"
			case 504:
				out.Type = "timeout_error"
			default:
				out.Type = "api_error"
			}
			out.Message = "Upstream service temporarily unavailable"
		}
	}
	if status == 529 {
		out = Response{Status: 503, Type: "overloaded_error", Message: "Upstream service overloaded, please retry later"}
	}
	if status == 413 {
		out.Message = PayloadLimitMessage(upstreamMsg)
	} else if !messages && pool && RequestRejection(status) {
		if safe := SafeMessage(upstreamMsg); safe != "" {
			out.Message = safe
		}
	}

	return out
}

// UpstreamResponse selects safe defaults shared by text protocols. The caller
// chooses whether an ambiguous 400 is a request rejection or a provider fault.
func UpstreamResponse(status int, messages bool) Response {
	switch status {
	case 401:
		return Response{502, "upstream_error", "Upstream authentication failed, please contact administrator"}
	case 403:
		return Response{502, "upstream_error", "Upstream access forbidden, please contact administrator"}
	case 529:
		kind := "upstream_error"
		if messages {
			kind = "overloaded_error"
		}
		return Response{503, kind, "Upstream service overloaded, please retry later"}
	case 500, 502, 503, 504:
		return Response{502, "upstream_error", "Upstream service temporarily unavailable"}
	}
	return Rejection(status)
}

// Classify preserves actual HTTP failures before consulting in-band evidence.
// A missing HTTP response (WS, dial failure) is distinct from a successful exchange.
// @project-doc docs/interfaces/gateway_error_policy.md#terminal_error_mapping
func Classify(wire, explicit, inferred int) Failure {
	f := Failure{HTTPStatus: wire, Status: inferred}
	if ValidStatus(wire) {
		f.Status = wire
		return f
	}
	if ValidStatus(explicit) {
		f.Status = explicit
		f.EventStatus = explicit
	}
	if !ValidStatus(f.Status) {
		f.Status = 502
	}
	return f
}

// MessagesFailure resolves an explicit status before the broader type.
func MessagesFailure(payload []byte, kind string) Failure {
	return Classify(0, protocol.ExplicitFailureStatus(payload), MessagesEventStatus(kind))
}

// ConvertedMessagesFields projects a Messages error type into a client
// category and code. Keep specific reasons only when they agree with the
// explicit status. An inferred status cannot contradict its source type.
func (f Failure) ConvertedMessagesFields(rawType, defaultType string) (kind, code string) {
	if f.EventStatus != 0 && !CodeCompatible(f.Status, rawType, rawType) {
		kind = ClientType(f.Status)
		return kind, kind
	}
	if RequestRejection(f.Status) {
		return ClientType(f.Status), rawType
	}
	if rawType == "" {
		if f.Status < 500 {
			return ClientType(f.Status), ""
		}
		return defaultType, ""
	}
	return rawType, rawType
}
