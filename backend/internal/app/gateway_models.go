package app

import (
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/config"
	modelhttp "github.com/TokenFlux/TokenRouter/internal/gateway/modeldisplay/httpapi"
	gatewaycatalogue "github.com/TokenFlux/TokenRouter/internal/gateway/provider/catalogue"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	catalogprovider "github.com/TokenFlux/TokenRouter/internal/modelcatalog/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// gateway_models.go binds the local models catalogue to gateway routes.
// Model visibility is resolved by routing before display metadata is applied.

// provideModelsHTTP constructs model display using optional catalog metadata
// and requestable routing. A nil catalog is passed as a nil interface, allowing
// modelsHTTP to leave the display source unset rather than retaining a typed
// nil pointer.
func provideModelsHTTP(catalog *catalogprovider.Service, catalogue *routing.RequestableCatalogue, activity *gatewayRequestActivity, attributes *routing.ModelAttributeService) *modelhttp.Handler {
	if catalog == nil {
		return modelsHTTP(nil, catalogue, activity, attributes)
	}
	return modelsHTTP(catalog, catalogue, activity, attributes)
}

// modelsHTTP uses a nil interface for absent catalogue dependencies.
func modelsHTTP(catalog modelcatalog.Reader, catalogue *routing.RequestableCatalogue, activity *gatewayRequestActivity, attributes ...*routing.ModelAttributeService) *modelhttp.Handler {
	ports := modelhttp.Sources{
		ReadAccess: keyhttp.GetAPIKeyFromContext, ReadPlatform: keyhttp.GetForcePlatformFromContext,
	}
	if catalogue != nil {
		ports.Catalogue = catalogue
	}
	display := gatewaycatalogue.ModelDisplayCatalogue{}
	if catalog != nil {
		display.Source = catalog
	}
	result := modelhttp.NewHandler(ports, display, attributes...)
	if activity != nil {
		result.BindRequestActivity(activity.Enter)
	}
	return result
}

// resolveModelsListReadLimit returns configured positive model-response bytes
// or the default. Nil cfg and nonpositive values both select the configuration
// constant used for model-list response reads.
func resolveModelsListReadLimit(cfg *config.Config) int64 {
	if cfg != nil && cfg.Gateway.ModelsListResponseMaxBytes > 0 {
		return cfg.Gateway.ModelsListResponseMaxBytes
	}
	return config.DefaultModelsListReadMaxBytes
}
