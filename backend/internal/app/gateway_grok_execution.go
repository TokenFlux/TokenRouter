package app

import (
	"time"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	egressprovider "github.com/TokenFlux/TokenRouter/internal/egress/provider"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewaycredentials "github.com/TokenFlux/TokenRouter/internal/gateway/provider/credentials"
	gatewaygrok "github.com/TokenFlux/TokenRouter/internal/gateway/provider/grok"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	providerpostgres "github.com/TokenFlux/TokenRouter/internal/provider/postgres"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
	openaiws "github.com/TokenFlux/TokenRouter/internal/upstream/openai/ws"
)

// gateway_grok_execution.go constructs Grok execution, destination policy, and
// provider health reporting.
// Grok execution reuses request credentials, transport, output handling, and
// WebSocket dialing from the application. Health reporting shares runtime
// blocks and transient model state with provider selection, and ordinary quota
// snapshots use a per-provider write throttle.

// provideGrokExecutor combines Grok request execution with shared platform
// resources and price policy. activity and connections provide required method
// callbacks; attributes are taken from readers when supplied, and route
// validation is built from startup configuration.
func provideGrokExecutor(cfg *config.Config, credentials *gatewaycredentials.Resolver, transport httpclient.UpstreamTransport, output *gatewayexchange.OpenAIResponseOutput, health *provideradapter.GrokHealth, tls *egressprovider.TLSProfiles, readers *gatewayadapter.RuntimeReaders, blocks *provider.RuntimeBlockState, deferred *provider.DeferredService, store provider.TemporaryFailureStore, activity *gatewayRequestActivity, prices *billing.PriceResolver, connections *openaiws.OpenAIWSConnections) *gatewayexchange.GrokExecutor {
	routes := provideGrokRoutes(cfg, readers)
	var attributes *routing.ModelAttributeService
	if readers != nil {
		attributes = readers.Attributes
	}
	return &gatewayexchange.GrokExecutor{Attributes: attributes, FastPolicy: &modelinput.ExecutionFastPolicy{Attributes: attributes, Prices: prices}, Credentials: credentials, Transport: transport, Output: output, Health: health, Routes: routes, TLS: tls, Dialer: connections.Dialer(), Enter: activity.Enter, Failure: &gatewayexchange.UpstreamTransportFailure{Health: &provideradapter.TransportHealth{Runtime: blocks, Deferred: deferred, Store: store}}}
}

// provideGrokRoutes supplies Grok destination validation and optional request-
// time base-URL mode lookup. Nil cfg uses Grok's built-in validator; supplied
// configuration binds operator URL policy, and readers enables the dynamic mode
// callback.
func provideGrokRoutes(cfg *config.Config, readers *gatewayadapter.RuntimeReaders) gatewaygrok.GrokRoutes {
	routes := gatewaygrok.GrokRoutes{Validate: grok.ValidateBaseURL}
	if cfg != nil {
		routes.Validate = (egress.OperatorURLPolicy{Enabled: cfg.Security.URLAllowlist.Enabled, AllowInsecureHTTP: cfg.Security.URLAllowlist.AllowInsecureHTTP, AllowPrivateHosts: cfg.Security.URLAllowlist.AllowPrivateHosts, UpstreamHosts: cfg.Security.URLAllowlist.UpstreamHosts}).Validate
	}
	if readers != nil {
		routes.DefaultMode = readers.Gateway.GetGrokDefaultBaseURLMode
	}
	return routes
}

// provideGrokHealth binds shared containment and model state with a thirty-
// second ordinary-write throttle. GrokHealth applies that throttle per provider
// and allows critical exhaustion or recovery observations to proceed during the
// reserved interval.
func provideGrokHealth(store *providerpostgres.ProviderStore, health *provideradapter.UpstreamHealth, blocks *provider.RuntimeBlockState, models *provider.ModelTransientState) *provideradapter.GrokHealth {
	return &provideradapter.GrokHealth{
		Store: store, Health: health, Runtime: blocks, ModelTransient: models,
		Throttle: provider.NewWriteThrottle(30 * time.Second),
		NormalizeModel: func(value *provider.Record, model string) string {
			return (gatewayadapter.ModelPolicy{Record: value}).NormalizeOpenAI(model)
		},
	}
}
