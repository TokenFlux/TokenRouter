package catalogue

import (
	"testing"

	"github.com/stretchr/testify/require"

	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// creative_catalog_test.go checks the execution-policy adapter used by
// creative image model discovery. Provider fixtures retain model mappings,
// allowed routes, attribute targets, and GIF switches without importing the
// creative domain package.

// TestCreativeCatalogUsesExecutionModelPolicy maps an image alias to a
// configured upstream model with passthrough both disabled and enabled,
// verifying the adapter returns the same mapping and configured model list.
func TestCreativeCatalogUsesExecutionModelPolicy(t *testing.T) {
	require.Nil(t, CreativeCatalogProvider(nil))
	for _, passthrough := range []bool{false, true} {
		value := &provider.Record{
			Platform: capability.PlatformOpenAI, Type: "apikey", Status: "active", Schedulable: true,
			Credentials: map[string]any{"model_mapping": map[string]any{"gpt-image-1": "gpt-image-2"}},
			Extra:       map[string]any{"openai_passthrough": passthrough},
		}
		adapter := CreativeCatalogProvider(value)
		require.Equal(t, capability.PlatformOpenAI, adapter.PlatformID())
		require.True(t, adapter.IsSchedulable())
		mapped, changed := adapter.ResolveMappedModel("gpt-image-1")
		require.True(t, changed)
		require.Equal(t, "gpt-image-2", mapped)
		require.Equal(t, map[string]string{"gpt-image-1": "gpt-image-2"}, adapter.GetModelMapping())
		require.Contains(t, adapter.GetConfiguredRequestModels(), "gpt-image-1")
	}
}

// TestCreativeCatalogGIFSwitch keeps provider animation policy through the
// execution-policy wrapper. A disabled API-key endpoint cannot regain GIF support
// merely because catalogue adaptation erased its concrete provider type.
func TestCreativeCatalogGIFSwitch(t *testing.T) {
	value := &provider.Record{Platform: capability.PlatformOpenAI, Type: "apikey", Extra: map[string]any{"images_gif_enabled": false}}
	adapter := CreativeCatalogProvider(value)
	require.False(t, adapter.SupportsImageGIF("openai_images_generations"))
	value.Extra["images_gif_enabled"] = true
	require.True(t, adapter.SupportsImageGIF("openai_images_generations"))
}

// TestCreativeCatalogImageRoute follows the authorized entry and its own
// fallback policy rather than requiring the provider's client endpoint.
func TestCreativeCatalogImageRoute(t *testing.T) {
	for _, tc := range []struct {
		source    protocol.ProtocolID // only enabled group entry
		platform  string              // actual provider platform
		model     string              // known provider model
		operation string              // image operation intent
	}{
		{protocol.ProtocolGeminiGenerateContent, capability.PlatformOpenAI, "gpt-image-2", gatewayimage.OperationGenerate},
		{protocol.ProtocolImagesGenerations, capability.PlatformGemini, "gemini-3-pro-image-preview", gatewayimage.OperationGenerate},
		{protocol.ProtocolImagesEdits, capability.PlatformGemini, "gemini-3-pro-image-preview", gatewayimage.OperationEdit},
	} {
		t.Run(string(tc.source), func(t *testing.T) {
			value := &provider.Record{Platform: tc.platform, Type: "apikey", Status: "active", Schedulable: true, Credentials: map[string]any{"model_whitelist": []string{tc.model}}}
			adapter := CreativeCatalogProvider(value)
			require.True(t, adapter.IsModelSupported(tc.model))
			intent := gatewayimage.ImageOperationIntent(tc.operation)
			_, ok := adapter.ResolveProtocol(tc.source, nil, intent)
			require.True(t, ok)
			_, ok = adapter.ResolveProtocol(tc.source, map[protocol.ProtocolID][]protocol.ProtocolID{tc.source: {}}, intent)
			require.False(t, ok)
		})
	}
}

// TestCreativeCatalogAttributeTarget preserves protocol-scoped attribute lookup
// metadata on the adapter so offline catalog resolution matches the selected
// entry route.
func TestCreativeCatalogAttributeTarget(t *testing.T) {
	gemini, images := protocol.ProtocolGeminiGenerateContent, protocol.ProtocolImagesGenerations
	record := &provider.Record{
		Platform: capability.PlatformOpenAI, Type: "apikey", Status: "active", Schedulable: true,
		Credentials: map[string]any{"model_whitelist": []string{"canvas"}},
	}
	adapter := CreativeCatalogProvider(record)
	targeter, ok := adapter.(interface {
		AttributeTarget(string) modelrules.Target
	})
	require.True(t, ok)
	target := targeter.AttributeTarget("canvas")
	target.ClientProtocol = string(gemini)
	target.UpstreamProtocol = string(images)
	repo := &gatewaytestkit.ModelAttributeRepo{Config: &routing.ModelAttributeConfig{Status: "active", Rules: []routing.ModelAttributeRule{{
		Models: []string{"canvas"}, ReferenceModel: "gpt-image-2",
		Match: &routing.ModelAttributeMatch{ClientProtocol: string(gemini), UpstreamProtocol: string(images)},
	}}}}
	svc := &routing.ModelAttributeService{Repo: repo, Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}}
	res, err := svc.NewSession().Resolve(t.Context(), 12, target)
	require.NoError(t, err)
	require.Equal(t, "gpt-image-2", res.ReferenceModel)
	require.NotNil(t, res.Attributes.Media)
	_, ok = adapter.ResolveProtocol(gemini, map[protocol.ProtocolID][]protocol.ProtocolID{gemini: {}}, gatewayimage.ImageOperationIntent(gatewayimage.OperationGenerate))
	require.False(t, ok)
}
