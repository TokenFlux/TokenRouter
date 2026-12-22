package httpapi

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/billing/testkit"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	catalog "github.com/TokenFlux/TokenRouter/internal/modelcatalog/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// TestGenerationCostImageReceipts compares Images and explicitly selected
// Responses tools to the same studio sample. Optional tools and input photos
// alone must not trigger an image generation hold.
func TestGenerationCostImageReceipts(t *testing.T) {
	const model = "gpt-image-2.6-flare"
	group := &routing.Group{ID: *testkit.GroupID(), Hydrated: true, Status: routing.StatusActive, RateMultiplier: 80, DefaultImageModel: model}
	ctx := routing.WithModelAttributes(requeststate.WithGroup(t.Context(), group), &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: catalog.OfflineView}})
	key := &apikey.APIKey{Group: group, GroupID: &group.ID}
	target := gatewayprovider.NewExecutionProvider(&provider.Record{ID: 1, Platform: "openai", Type: "apikey"})
	prices := textPricingFixture(t, pricing.ModelPricingEntry{Models: []string{model}, BillingMode: pricing.BillingModeToken, InputPrice: new(5e-6), ImageOutputPrice: new(30e-6)})
	settings := billing.NewCostGuardSettingsRuntime(nil, nil)
	cfg := billing.APICostGuardSettings{Enabled: true, MaxRequestCost: 3, EstimateMultiplier: 1}
	settings.Publish(cfg)
	guard := admission.NewAPICostGuard(nil, settings)
	input := admission.APICostGuardInput{Key: key, RequestID: "image"}
	req := &ir.Request{Model: model, Image: &ir.ImageOptions{Size: "1024x1024", Quality: "medium", Operation: "generate", N: 1}}
	quote := EstimateImageRequest(ctx, target, req, routing.GroupMappingResult{}, model)
	quote.GroupID = key.GroupID
	quote.Usage.Prompt = "A red mug"
	base, peak, err := prices.Resolver.EstimateImage(ctx, quote, time.Now())
	require.NoError(t, err)
	require.InDelta(t, 3.4904, base*peak*80, 1e-9)
	first, handle := requeststate.WithCostHoldHandle(ctx)
	defer handle.Release(ctx)
	err = guard.CheckImage(first, input, prices.Resolver, quote)
	require.ErrorIs(t, err, billing.ErrRequestCostLimitExceeded)
	require.ErrorContains(t, err, "reduce the number")
	require.ErrorContains(t, err, "No charges were incurred")
	err = guard.CheckImage(first, input, prices.Resolver, quote)
	require.NotContains(t, err.Error(), "No charges were incurred")
	for _, choice := range []string{`"auto"`, `"none"`, `"required"`, `{"type":"image_generation"}`} {
		input.Body = []byte(`{"model":"gpt-5.4","input":"A red mug","tools":[{"type":"image_generation","model":"gpt-image-2.6-flare","size":"1024x1024","quality":"medium"}],"tool_choice":` + choice + `}`)
		for _, source := range []protocol.ProtocolID{protocol.ProtocolOpenAIResponses, protocol.ProtocolResponsesWebSocket} {
			err := CheckGenerationCost(ctx, guard, prices, target, source, input)
			if choice == `"auto"` || choice == `"none"` {
				require.NoError(t, err)
				continue
			}
			require.ErrorIs(t, err, billing.ErrRequestCostLimitExceeded)
		}
	}
	input.Body = []byte(`{"input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.org/1"}]}]}`)
	require.NoError(t, CheckGenerationCost(ctx, guard, prices, target, protocol.ProtocolOpenAIResponses, input))
	quote.Usage.OutputCount = -1
	status, code, _, _ := BillingErrorDetails(guard.CheckImage(ctx, input, prices.Resolver, quote))
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "invalid_image_estimate", code)
	cfg.Enabled = false
	settings.Publish(cfg)
	require.NoError(t, guard.CheckImage(ctx, input, nil, quote))
}

// TestGenerationCostGeminiImage checks URL model identity and native image
// intent without pricing ordinary multimodal input as generated media.
func TestGenerationCostGeminiImage(t *testing.T) {
	const model = "gemini-2.5-flash-image"
	ctx := requeststate.WithClientModel(t.Context(), model)
	target := gatewayprovider.NewExecutionProvider(&provider.Record{ID: 1, Platform: "gemini", Type: "apikey"})
	prices := textPricingFixture(t, pricing.ModelPricingEntry{Models: []string{model}, BillingMode: pricing.BillingModeImage, PerRequestPrice: new(1.0)})
	settings := billing.NewCostGuardSettingsRuntime(nil, nil)
	settings.Publish(billing.APICostGuardSettings{Enabled: true, MaxRequestCost: 0.5, EstimateMultiplier: 1})
	guard := admission.NewAPICostGuard(nil, settings)
	input := admission.APICostGuardInput{Key: &apikey.APIKey{GroupID: testkit.GroupID()}, Body: []byte(`{"contents":[{"role":"user","parts":[{"text":"A red mug"}]}],"generationConfig":{"responseModalities":["IMAGE"],"imageConfig":{"imageSize":"1K"}}}`)}
	require.NoError(t, CheckGenerationCost(ctx, guard, prices, target, protocol.ProtocolGeminiGenerateContent, input))
	ctx = requeststate.WithImageIntent(ctx, protocol.ImageIntent{Explicit: true})
	require.ErrorIs(t, CheckGenerationCost(ctx, guard, prices, target, protocol.ProtocolGeminiGenerateContent, input), billing.ErrRequestCostLimitExceeded)
}
