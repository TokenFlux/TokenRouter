package provider

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// creative_catalog_test.go checks the execution-policy adapter used by
// creative model discovery. Provider fixtures retain model mappings, allowed
// routes, and GIF switches so wrapping a configured provider cannot silently
// remove a capability restriction.

// creativeCatalogRows supplies configured provider adapters to creative model
// catalogue tests.
type creativeCatalogRows struct {
	values []creative.CatalogProvider /* returned catalogue provider rows */
}

// ListSchedulableByGroupIDAndPlatform returns the fixture's configured
// catalogue providers for creative queries. The slice remains shared with
// values, so fixture callers keep its entries stable during catalogue reads.
func (s creativeCatalogRows) ListSchedulableByGroupIDAndPlatform(context.Context, int64, string) ([]creative.CatalogProvider, error) {
	return s.values, nil
}

// TestCreativeCatalogUsesExecutionModelPolicy lists an image alias mapped to a
// whitelisted upstream model with passthrough both disabled and enabled. Both
// catalogue queries retain the alias and report the same mapped image model.
func TestCreativeCatalogUsesExecutionModelPolicy(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		value := &provider.Record{
			Platform: creative.PlatformOpenAI, Type: "apikey", Status: "active", Schedulable: true,
			Credentials: map[string]any{"model_mapping": map[string]any{"gpt-image-1": "gpt-image-2"}},
			Extra:       map[string]any{"openai_passthrough": passthrough},
		}
		public := creative.Public{Attributes: &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}}, ProviderRepo: creativeCatalogRows{[]creative.CatalogProvider{CreativeCatalogProvider(value)}}}
		group := &creative.GroupView{ID: 12, Operations: creative.OperationsForGroup(false, nil), RoutingPolicy: routing.GroupRoutingPolicy{
			Enabled: true, RestrictModels: true, RestrictionModelSource: routing.BillingModelSourceUpstream,
			AllowedModels: []string{"gpt-image-2"},
		}}
		models, err := public.CreativeModelsForGroup(context.Background(), group)
		require.NoError(t, err)
		require.Equal(t, "gpt-image-2", models["gpt-image-1"])
	}
}

// TestCreativeCatalogGIFSwitch keeps provider animation policy through the
// execution-policy wrapper. A disabled API-key endpoint cannot regain GIF support
// merely because catalogue adaptation erased its concrete provider type.
func TestCreativeCatalogGIFSwitch(t *testing.T) {
	value := &provider.Record{Platform: "openai", Type: "apikey", Extra: map[string]any{"images_gif_enabled": false}}
	adapter := CreativeCatalogProvider(value)
	require.False(t, adapter.SupportsImageGIF("openai_images_generations"))
	value.Extra["images_gif_enabled"] = true
	require.True(t, adapter.SupportsImageGIF("openai_images_generations"))
}

// TestCreativeCatalogImageRoute follows the authorized entry and its own
// fallback policy rather than requiring the provider's client endpoint.
func TestCreativeCatalogImageRoute(t *testing.T) {
	for _, tc := range []struct {
		source   protocol.ProtocolID // only enabled group entry
		platform string              // actual provider platform
		model    string              // known provider model
	}{
		{protocol.ProtocolGeminiGenerateContent, creative.PlatformOpenAI, "gpt-image-2"},
		{protocol.ProtocolImagesGenerations, creative.PlatformGemini, "gemini-3-pro-image-preview"},
		{protocol.ProtocolImagesEdits, creative.PlatformGemini, "gemini-3-pro-image-preview"},
	} {
		t.Run(string(tc.source), func(t *testing.T) {
			value := &provider.Record{Platform: tc.platform, Type: "apikey", Status: "active", Schedulable: true, Credentials: map[string]any{"model_whitelist": []string{tc.model}}}
			public := creative.Public{Attributes: &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}}, ProviderRepo: creativeCatalogRows{[]creative.CatalogProvider{CreativeCatalogProvider(value)}}}
			allows := func(source protocol.ProtocolID) bool { return source == tc.source }
			group := &creative.GroupView{ID: 12, Operations: creative.OperationsForGroup(true, allows), AllowsProtocol: allows}
			models, err := public.CreativeModelsForGroup(t.Context(), group)
			require.NoError(t, err)
			require.Contains(t, models, tc.model)
			group.ProtocolFallbacks = map[protocol.ProtocolID][]protocol.ProtocolID{tc.source: {}}
			models, err = public.CreativeModelsForGroup(t.Context(), group)
			require.NoError(t, err)
			require.Empty(t, models)
		})
	}
}

// TestCreativeCatalogTriesEveryAllowedEntry protects protocol-scoped aliases.
// Enabling the native entry must not hide a valid route through Gemini.
func TestCreativeCatalogTriesEveryAllowedEntry(t *testing.T) {
	gemini, images := protocol.ProtocolGeminiGenerateContent, protocol.ProtocolImagesGenerations
	record := &provider.Record{
		Platform: "openai", Type: "apikey", Status: "active", Schedulable: true,
		Credentials: map[string]any{"model_whitelist": []string{"canvas"}},
	}
	repo := &mediaAttributeRepo{config: &routing.ModelAttributeConfig{Status: "active", Rules: []routing.ModelAttributeRule{{
		Models: []string{"canvas"}, ReferenceModel: "gpt-image-2",
		Match: &routing.ModelAttributeMatch{ClientProtocol: string(gemini), UpstreamProtocol: string(images)},
	}}}}
	public := creative.Public{
		Attributes:   &routing.ModelAttributeService{Repo: repo, Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}},
		ProviderRepo: creativeCatalogRows{[]creative.CatalogProvider{CreativeCatalogProvider(record)}},
	}
	allows := func(p protocol.ProtocolID) bool { return p == gemini || p == images }
	group := &creative.GroupView{ID: 12, Operations: creative.OperationsForGroup(true, allows), AllowsProtocol: allows}
	models, err := public.CreativeModelsForGroup(t.Context(), group)
	require.NoError(t, err)
	require.Contains(t, models, "canvas")
	group.ProtocolFallbacks = map[protocol.ProtocolID][]protocol.ProtocolID{gemini: {}}
	models, err = public.CreativeModelsForGroup(t.Context(), group)
	require.NoError(t, err)
	require.Empty(t, models)
}
