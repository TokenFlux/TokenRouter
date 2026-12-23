package httpapi

import (
	"net/http"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/health"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// UnknownWriteMessage warns clients about an unconfirmed resource mutation.
const UnknownWriteMessage = "The upstream write outcome is unknown. Check the resource before submitting again."

// failover_projection.go converts upstream failover evidence into the fields
// used by final OpenAI HTTP error output.
// A failed attempt carries upstream evidence and classified reasons used by
// final HTTP error output. Presentation derives safe credential responses and
// protocol-specific flags from that evidence, while response headers and bytes
// remain shared with the source failure.

// CredentialFailoverClientResponse maps stable reasons to public messages.
func CredentialFailoverClientResponse(failoverErr *failover.UpstreamFailoverError) (int, string) {
	if failoverErr != nil && failoverErr.Reason == failover.ProviderPreparationFailed {
		return http.StatusBadGateway, "Upstream provider is unavailable"
	}
	if failoverErr != nil && failoverErr.Reason == failover.OpenAIUpstreamAccessStateReason {
		return http.StatusBadGateway, "Upstream access is temporarily unavailable, please retry later"
	}
	if failoverErr != nil && failoverErr.Reason == failover.AntigravityCredentialRejectedReason {
		return http.StatusBadGateway, failover.AntigravityCredentialRejectedClientMessage
	}
	// Unrecognized credential reasons use the shared unavailable response, keeping
	// provider-specific authentication diagnostics out of the default client
	// message.
	return http.StatusServiceUnavailable, failover.GrokCredentialUnavailableClientMessage
}

// FailurePresentation derives safe terminal defaults without changing a retry
// instruction. Ordinary upstream statuses are handled by the protocol default.
func FailurePresentation(err *failover.UpstreamFailoverError) errorpolicy.Response {
	switch {
	case err.IsCredentialFailure():
		status, msg := CredentialFailoverClientResponse(err)
		return errorpolicy.Response{Status: status, Type: "upstream_error", Message: msg}
	case err.Reason == failover.WriteOutcomeUnknown:
		return errorpolicy.Response{Status: 502, Type: "write_outcome_unknown", Message: UnknownWriteMessage}
	case health.IsOpenAIRequestBodyTooLarge(err):
		return errorpolicy.Rejection(413)
	case err.RequestScopedTransient:
		return errorpolicy.Response{Status: 503, Type: "server_error", Message: health.OpenAICapacityShedClientMessage("", err.ResponseBody)}
	case err.PlatformStatus != 0:
		return errorpolicy.Response{Status: err.PlatformStatus, Type: errorpolicy.ClientType(err.PlatformStatus), Message: errorpolicy.SafeMessage(upstream.ExtractErrorMessage(err.ResponseBody))}
	default:
		return errorpolicy.Response{}
	}
}

// ProjectOpenAIFailoverError prepares one terminal response. Sensitive
// causes never carry the original bytes into rule matching or presentation.
func ProjectOpenAIFailoverError(err *failover.UpstreamFailoverError) *OpenAIFailoverError {
	if err == nil {
		return nil
	}
	f := &OpenAIFailoverError{Platform: err.ProviderPlatform("openai"), Status: err.StatusCode, Default: FailurePresentation(err), Protected: true}
	switch {
	case err.IsCredentialFailure(), err.Reason == failover.WriteOutcomeUnknown:
	case err.Reason == failover.OpenAIHTTPContinuationUnsupportedReason:
		f.Default = errorpolicy.Response{Status: 400, Type: "invalid_request_error", Message: "previous_response_id requires a native Responses API-key provider with HTTP continuation enabled"}
	case failover.IsOpenAISilentRefusalErrorBody(err.ResponseBody):
		f.UpstreamMessage = failover.OpenAISilentRefusalClientMessage()
		f.Default = errorpolicy.Response{Status: 502, Type: "upstream_error", Message: f.UpstreamMessage}
	case health.IsOpenAICyberWarningPayload(err.ResponseBody, ""):
		f.UpstreamMessage = health.ExtractOpenAICyberWarningMessage(err.ResponseBody, "")
		f.Default = errorpolicy.Response{Status: errorpolicy.Classify(f.Status, 0, 502).Status, Type: "invalid_request_error", Message: f.UpstreamMessage}
	default:
		f.Protected = false
		f.Headers = err.ResponseHeaders
		f.Body = err.ResponseBody
		f.UpstreamMessage = logredact.RedactText(logredact.SanitizeUpstreamQueries(upstream.ExtractErrorMessage(f.Body)))
		// Qoder transport failures follow the gateway server-error policy.
		if err.PlatformStatus >= 500 {
			f.Default = errorpolicy.UpstreamResponse(err.StatusCode, false)
		}
		if f.Default.Status == 0 {
			if f.Status == 400 || f.Status == 404 {
				f.Default = OpenAIResponseRejection(f.Status, !openai.StreamRequestRejection(f.Status, f.Body, f.UpstreamMessage), f.UpstreamMessage, f.Body)
			} else {
				f.Default = errorpolicy.UpstreamResponse(f.Status, false)
			}
		}
		if f.Default.Message == "" {
			f.Default.Message = errorpolicy.Rejection(f.Default.Status).Message
		}
	}
	return f
}

// OpenAIResponseRejection separates missing resources from routing failures
// and keeps transient 400s out of deterministic input errors.
func OpenAIResponseRejection(status int, transient bool, message string, body []byte) errorpolicy.Response {
	missingResource := status == http.StatusNotFound && !strings.Contains(strings.ToLower(message), "unknown request url")
	out := errorpolicy.Response{Status: http.StatusBadGateway, Type: "upstream_error", Message: "Upstream request failed"}
	switch {
	case status == http.StatusTooManyRequests || (!transient && (errorpolicy.RequestRejection(status) || missingResource)):
		out = errorpolicy.Rejection(status)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		out.Status, out.Type, out.Message = MapOpenAIUpstreamError(status)
	case status == http.StatusPaymentRequired:
		out.Message = "Upstream payment required: insufficient balance or billing issue"
	}
	if message != "" && openai.IsOpenAIContextWindowError(message, body) {
		out.Message = message
	}
	return out
}

// ResponseFailureMessage keeps diagnostics out of public HTTP and WebSocket
// errors. A size rejection can disclose only a recognized capacity hint.
func ResponseFailureMessage(status int, message string) string {
	if status == http.StatusRequestEntityTooLarge {
		return errorpolicy.PayloadLimitMessage(message)
	}
	if safe := errorpolicy.SafeMessage(message); safe != "" {
		return safe
	}
	return errorpolicy.Rejection(status).Message
}
