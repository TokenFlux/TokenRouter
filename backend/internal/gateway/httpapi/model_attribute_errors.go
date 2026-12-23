package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// model_attribute_errors.go replaces server error details when request-local
// model attribute configuration is unavailable.
// Model attribute lookup failure can surface through several protocol error
// writers. A request-local unavailable marker replaces server-error details
// with a shared configuration-unavailable response, while client errors and
// requests with available attributes keep their existing presentation.

// ModelAttributeError replaces server failures after request-local model
// attribute loading becomes unavailable. It returns a safe 503 message for that
// state; lower statuses, missing requests and available configuration retain
// the supplied status and message.
func ModelAttributeError(c *gin.Context, status int, message string) (int, string) {
	if status >= 500 && c != nil && c.Request != nil && routing.ModelAttributesFromContext(c.Request.Context()).Unavailable() {
		return http.StatusServiceUnavailable, "Model attribute configuration is temporarily unavailable"
	}
	return status, message
}

// WriteOpenAIModelAttributeError presents known capability failures with their
// structured reason and HTTP status. It records a local policy denial and
// returns false for unrelated errors, leaving upstream failure classification
// and presentation to their existing callers. An already committed response
// counts as handled, so outer failure processing cannot append a duplicate error.
func WriteOpenAIModelAttributeError(c *gin.Context, err error, stream bool) bool {
	if c == nil {
		return false
	}
	reason := apperror.Reason(err)
	switch reason {
	case "MODEL_CAPABILITY_UNKNOWN", "MODEL_CAPABILITY_UNSUPPORTED", "MODEL_ATTRIBUTES_UNAVAILABLE", "IMAGE_GIF_UNSUPPORTED", "IMAGE_GIF_PARAMS_INVALID", "CONTINUATION_UNSUPPORTED":
		if IsResponseCommitted(c) {
			return true
		}
		failure := apperror.FromError(err)
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
		DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, int(failure.Code), "invalid_request_error", reason, failure.Message, stream, false)
		MarkResponseCommitted(c)
		return true
	default:
		return false
	}
}
