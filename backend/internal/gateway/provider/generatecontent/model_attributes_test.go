package generatecontent

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/generatecontent"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
)

// model_attributes_test.go verifies native image admission and size evidence.
func TestNativeImageCapabilities(t *testing.T) {
	target := &gatewayprovider.ExecutionProvider{}
	var res modelrules.Resolution
	res.Attributes.InputModalities = new([]string{"text"})
	res.Attributes.OutputModalities = new([]string{"image"})
	body := []byte(`{"contents":[{"parts":[{"inlineData":{"mimeType":"image/png","data":"YQ=="}}]}],"generation_config":{"image_config":{}}}`)
	intent, err := generatecontent.InspectImageIntent(body)
	require.NoError(t, err)
	_, err = applyGeminiModelParameters(requeststate.WithImageIntent(t.Context(), intent), target, body, res)
	require.ErrorContains(t, err, "MODEL_CAPABILITY_UNSUPPORTED")
	// Token counting skips the ingress intent projection.
	_, err = applyGeminiModelParameters(t.Context(), target, body, res)
	require.NoError(t, err)
}

func TestGeminiBillingSizes(t *testing.T) {
	for _, tc := range []struct{ size, tier string }{{"1K", "1K"}, {"2K", "2K"}, {"4K", "4K"}, {"8K", "8K"}, {"1k", "1K"}, {"4k", "4K"}, {"3K", "2K"}, {"16K", "2K"}, {"invalid", "2K"}, {"", "2K"}, {"   ", "2K"}} {
		body := []byte(`{"generation_config":{"image_config":{"image_size":"` + tc.size + `"}}}`)
		require.Equal(t, tc.tier, pricing.NormalizeImageBillingTierOrDefault(generatecontent.ImageInputSize(body)))
	}
}
