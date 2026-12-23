package requeststate

import (
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// model_body.go resolves group model names and applies the supplied wire
// rewriter only to requests with an active mapping.

// ModelBodyReplacer encodes a supplied model into a caller-owned request body.
type ModelBodyReplacer func([]byte, string) []byte

// GroupMappedModel returns the trimmed group-mapped model when present,
// otherwise the trimmed requested model. The mapping result supplies the
// choice; this helper performs no additional mapping or model validation.
func GroupMappedModel(requestedModel string, mapping routing.GroupMappingResult) string {
	routingModel := strings.TrimSpace(mapping.MappedModel)
	if routingModel == "" {
		return strings.TrimSpace(requestedModel)
	}
	return routingModel
}

// ModelMappedBody invokes replace when mapping is enabled and a replacer
// exists. Otherwise it returns the supplied body slice, and the callback
// defines the ownership and encoding of replacement bytes.
func ModelMappedBody(body []byte, mapped bool, mappedModel string, replace ModelBodyReplacer) []byte {
	if !mapped || replace == nil {
		return body
	}
	return replace(body, mappedModel)
}
