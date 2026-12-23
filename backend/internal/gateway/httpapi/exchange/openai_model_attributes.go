package exchange

import (
	"context"

	"github.com/tidwall/gjson"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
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
