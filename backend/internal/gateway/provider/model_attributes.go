package provider

import (
	"context"
	"slices"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// model_attributes.go resolves the final model against a request-owned
// catalogue session. An attached resolution can only serve its selected model.

// ResolveModelAttributes resolves attributes for the final model, admitted
// group, and current client/upstream protocols. The first optional protocol
// overrides the attempt route; request sessions are reused, otherwise
// service.NewSession supplies one for the lookup.
func ResolveModelAttributes(ctx context.Context, value *ExecutionProvider, model string, service *routing.ModelAttributeService, protocols ...string) (modelrules.Resolution, error) {
	upstreamProtocol := ""
	if value != nil {
		upstreamProtocol = string(value.Route.Protocol())
	}
	if len(protocols) > 0 {
		upstreamProtocol = protocols[0]
	}
	target := ExecutionProtocolRecord(value).ModelAttributeTarget(model, upstreamProtocol)
	if source, ok := requeststate.ClientProtocolFromContext(ctx); ok {
		target.ClientProtocol = string(source)
	}

	var groupID int64
	if group, ok := requeststate.GroupFromContext(ctx); ok && group != nil {
		groupID = group.ID
	}
	session := routing.ModelAttributesFromContext(ctx)
	// An entry can reach this adapter without an existing request session. Create
	// one from the bound service before resolving this route and its group attributes.
	if session == nil {
		session = service.NewSession()
	}
	return session.Resolve(ctx, groupID, target)
}

// ExecutionModelAttributes returns the attached attribute resolution when its
// target model exactly matches model. Nil targets, missing capabilities, and
// mismatched names return unknown attributes, so callers resolve the intended
// route before conversion.
func ExecutionModelAttributes(value *ExecutionProvider, model string) modelcatalog.Attributes {
	if value != nil && value.Capabilities != nil && value.Capabilities.Target.Model == model {
		return value.Capabilities.Attributes
	}
	return modelcatalog.Attributes{}
}

// ExecutionModelResolution returns value's cached attribute resolution when it
// matches model (or when model is empty), resolving and caching a fresh
// resolution when a context attribute session or service is available.
func ExecutionModelResolution(ctx context.Context, value *ExecutionProvider, model string, service *routing.ModelAttributeService, protocols ...string) *modelrules.Resolution {
	if value != nil && value.Capabilities != nil && (model == "" || value.Capabilities.Target.Model == model) {
		return value.Capabilities
	}
	if ctx == nil || (service == nil && routing.ModelAttributesFromContext(ctx) == nil) {
		return nil
	}
	resolved, err := ResolveModelAttributes(ctx, value, model, service, protocols...)
	if err != nil {
		return nil
	}
	if value != nil && value.Capabilities == nil {
		cached := resolved
		value.Capabilities = &cached
	}
	return &resolved
}

// RequireImageGIF checks provider transport policy and final model capabilities.
// Administrators can declare formats for aliases through model attributes, but
// those declarations cannot override a provider's disabled GIF switch or native
// streaming-only endpoint. Unknown output formats do not establish GIF support.
func RequireImageGIF(value *ExecutionProvider, operation protocol.ProtocolID, attrs modelcatalog.Attributes) error {
	if value == nil || !ExecutionProtocolRecord(value).SupportsImageGIF(operation) || attrs.Media == nil || !slices.Contains(attrs.Media.OutputFormats, "gif") {
		return apperror.BadRequest("IMAGE_GIF_UNSUPPORTED", "the selected provider or model does not support GIF output")
	}
	return nil
}
