package catalogue

import (
	"context"

	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// creative_catalog.go applies execution model rules to creative image
// catalogue entries.
// Creative image catalogues apply the same provider mapping and final-model
// support rules as execution. Preparing the policy once gives the catalogue
// reusable model rules, while attribute lookup still describes the supplied
// provider and selected upstream model.

// creativeCatalogProvider binds a provider record, prepared model policy, and
// captured native protocols to the gateway image catalogue interface.
type creativeCatalogProvider struct {
	*provider.Record // retained provider scheduling record
	// policy retains the supplied record and prepared rules for this catalogue
	// query; callers keep the source record stable while methods use it.
	policy    gatewayprovider.ModelPolicy
	protocols capability.ProviderProtocols // captured provider native protocols
}

// AttributeTarget describes the supplied model for the provider's attribute
// lookup service.
func (a creativeCatalogProvider) AttributeTarget(model string) modelrules.Target {
	return a.policy.Record.ModelAttributeTarget(model, "")
}

// CreativeCatalogProvider prepares execution model rules and binds them to the
// image catalogue adapter. Nil input returns nil; the prepared policy retains
// the supplied record, so callers keep configuration stable while querying.
func CreativeCatalogProvider(value *provider.Record) gatewayimage.CatalogProvider {
	if value == nil {
		return nil
	}
	policy := (gatewayprovider.ModelPolicy{Record: value}).Prepared()
	return creativeCatalogProvider{
		Record:    value,
		policy:    policy,
		protocols: value.RoutingSnapshot().Protocols(),
	}
}

// PlatformID returns the retained provider platform used by image route selection.
func (a creativeCatalogProvider) PlatformID() string { return a.Platform }

// ResolveProtocol resolves the captured native protocols for source under the
// supplied group fallbacks and image intent.
func (a creativeCatalogProvider) ResolveProtocol(source protocol.ProtocolID, fallbacks map[protocol.ProtocolID][]protocol.ProtocolID, intent protocol.ImageIntent) (protocol.ProtocolID, bool) {
	return capability.ResolveRouteForIntent(a.protocols, source, fallbacks, intent)
}

// GetModelMapping returns a copy of this provider's prepared model mappings.
func (a creativeCatalogProvider) GetModelMapping() map[string]string {
	return a.policy.Mapping()
}

// GetConfiguredRequestModels returns a copy of finite configured provider names.
func (a creativeCatalogProvider) GetConfiguredRequestModels() []string {
	return a.policy.ConfiguredModels()
}

// ResolveMappedModel resolves the upstream name through execution policy and
// reports whether it differs from model. Resolution uses Background for
// catalogue lookup and can return an empty name when platform rules reject the
// route.
func (a creativeCatalogProvider) ResolveMappedModel(model string) (string, bool) {
	mapped := a.policy.UpstreamModel(context.Background(), model)
	return mapped, mapped != model
}

// IsModelSupported applies execution model support rules to the creative
// catalogue candidate. It evaluates with Background and the policy prepared at
// adapter construction, so callers keep the bound provider configuration
// stable.
func (a creativeCatalogProvider) IsModelSupported(model string) bool {
	return a.policy.Supports(context.Background(), model)
}
