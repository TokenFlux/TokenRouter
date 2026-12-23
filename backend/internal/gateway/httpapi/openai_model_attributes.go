package httpapi

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// openai_model_attributes.go resolves model capabilities for selected
// providers before request conversion.
// Model attributes are resolved against the selected execution provider and the
// request's protocol before platform conversion. Request-sensitive resolution
// can also inspect serialized parameters, while missing attribute readers let
// the provider's resolution helpers use their own catalog behavior.

// modelAttributes returns the configured text-execution model attribute reader,
// if available.
func (s *OpenAITextExecutor) modelAttributes() *routing.ModelAttributeService {
	if s == nil || s.Requests == nil || s.Requests.Readers == nil {
		return nil
	}
	return s.Requests.Readers.Attributes
}

// applyModelAttributes prepares request parameters for the selected model and
// protocol candidates. A body without a model is returned unchanged. Missing
// Readers passes a nil attribute service to the provider helper; its
// preparation errors reach the caller.
func (s *OpenAIRequests) applyModelAttributes(ctx context.Context, value *gatewayprovider.ExecutionProvider, body []byte, protocols ...string) ([]byte, error) {
	var attributes *routing.ModelAttributeService
	if s != nil && s.Readers != nil {
		attributes = s.Readers.Attributes
	}
	model := gjson.GetBytes(body, "model").String()
	if model == "" {
		return body, nil
	}
	return modelinput.PrepareModelAttributeParameters(ctx, value, model, body, attributes, protocols...)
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
