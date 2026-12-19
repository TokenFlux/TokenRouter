package completion_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	billingtestkit "github.com/TokenFlux/TokenRouter/internal/billing/testkit"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	routingtestkit "github.com/TokenFlux/TokenRouter/internal/routing/testkit"
)

// TestOpenAIUsageBillingModelPreservesImagePricingModel varies captured image
// billing identity and configured model source. It checks the image-model exception
// for upstream or unmapped group evidence and overrides from requested or changed group models.
func TestOpenAIUsageBillingModelPreservesImagePricingModel(t *testing.T) {
	tests := []struct {
		name   string                       // billing-source scenario label
		result gatewayexecution.Observation // captured execution result
		fields routing.PricingUsageFields   // configured model source
		want   string                       // expected billing identity
	}{
		{
			name: "上游计费保留图片模型",
			result: gatewayexecution.Observation{
				ModelIdentity: gatewayexecution.ModelIdentity{Model: "gpt-5.6-sol", UpstreamModel: "gpt-5.6-sol", BillingModel: "gpt-image-2"},
				ImageResult:   gatewayexecution.ImageResult{ImageCount: 1},
			},
			fields: routing.PricingUsageFields{BillingModelSource: routing.BillingModelSourceUpstream},
			want:   "gpt-image-2",
		},
		{
			name: "普通上游计费使用最终模型",
			result: gatewayexecution.Observation{
				ModelIdentity: gatewayexecution.ModelIdentity{Model: "public-alias", UpstreamModel: "gpt-5.6-sol", BillingModel: "group-model"},
			},
			fields: routing.PricingUsageFields{BillingModelSource: routing.BillingModelSourceUpstream},
			want:   "gpt-5.6-sol",
		},
		{
			name: "分组未映射时的计费保留图片模型",
			result: gatewayexecution.Observation{
				ModelIdentity: gatewayexecution.ModelIdentity{Model: "gpt-5.6-sol", UpstreamModel: "gpt-5.6-sol", BillingModel: "gpt-image-2"},
				ImageResult:   gatewayexecution.ImageResult{ImageCount: 1},
			},
			fields: routing.PricingUsageFields{
				BillingModelSource: routing.BillingModelSourceGroupMapped,
				OriginalModel:      "gpt-5.6-sol",
				GroupMappedModel:   "gpt-5.6-sol",
			},
			want: "gpt-image-2",
		},
		{
			name: "请求模型来源覆盖图片模型",
			result: gatewayexecution.Observation{
				ModelIdentity: gatewayexecution.ModelIdentity{BillingModel: "gpt-image-2"},
				ImageResult:   gatewayexecution.ImageResult{ImageCount: 1},
			},
			fields: routing.PricingUsageFields{
				BillingModelSource: routing.BillingModelSourceRequested,
				OriginalModel:      "public-image-alias",
			},
			want: "public-image-alias",
		},
		{
			name: "分组映射计费来源覆盖图片模型",
			result: gatewayexecution.Observation{
				ModelIdentity: gatewayexecution.ModelIdentity{BillingModel: "gpt-image-2"},
				ImageResult:   gatewayexecution.ImageResult{ImageCount: 1},
			},
			fields: routing.PricingUsageFields{
				BillingModelSource: routing.BillingModelSourceGroupMapped,
				OriginalModel:      "public-image-alias",
				GroupMappedModel:   "priced-group-model",
			},
			want: "priced-group-model",
		},
		{
			name: "无分组映射且提供商改写时按分组模型计费",
			result: gatewayexecution.Observation{
				ModelIdentity: gatewayexecution.ModelIdentity{Model: "muse-ember-1.1-free", BillingModel: "meta/muse-ember-1.1:free", UpstreamModel: "meta/muse-ember-1.1:free"},
			},
			fields: routing.PricingUsageFields{
				BillingModelSource: routing.BillingModelSourceGroupMapped,
				OriginalModel:      "muse-ember-1.1-free",
				GroupMappedModel:   "muse-ember-1.1-free",
			},
			want: "muse-ember-1.1-free",
		},
		{
			name: "直接图片路由提供商改写时按分组模型计费",
			result: gatewayexecution.Observation{
				ModelIdentity: gatewayexecution.ModelIdentity{Model: "public-image-alias", BillingModel: "vendor/image-model:v1", UpstreamModel: "vendor/image-model:v1"},
				ImageResult:   gatewayexecution.ImageResult{ImageCount: 1},
			},
			fields: routing.PricingUsageFields{
				BillingModelSource: routing.BillingModelSourceGroupMapped,
				OriginalModel:      "public-image-alias",
				GroupMappedModel:   "public-image-alias",
			},
			want: "public-image-alias",
		},
		{
			name: "模型自身带厂商前缀且无分组映射时保留完整模型名",
			result: gatewayexecution.Observation{
				ModelIdentity: gatewayexecution.ModelIdentity{Model: "meta/muse-ember-1.1-free", BillingModel: "meta/muse-ember-1.1:free", UpstreamModel: "meta/muse-ember-1.1:free"},
			},
			fields: routing.PricingUsageFields{
				BillingModelSource: routing.BillingModelSourceGroupMapped,
				OriginalModel:      "meta/muse-ember-1.1-free",
				GroupMappedModel:   "meta/muse-ember-1.1-free",
			},
			want: "meta/muse-ember-1.1-free",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, completion.OpenAIUsageBillingModel(gatewaycapture.ProjectOpenAICompletionResult(&tt.result, nil), tt.fields))
		})
	}
}

// TestGatewayServiceCalculateRecordUsageCost_PricingConfigImageBillingUsesImageCount
// supplies two outputs and a shared image card with different text/image factors.
// It checks that image units use the supplied image factor and configured per-image rate.
func TestGatewayServiceCalculateRecordUsageCost_PricingConfigImageBillingUsesImageCount(t *testing.T) {
	groupID := int64(126)
	billingService := NewBillingService(nil)
	svc := completion.NewRecorder(completion.Dependencies{
		Calculator: billingService,
		Prices:     newOpenAIImageConfigPricingResolverForTest(t, groupID, "gemini-image", 0.25),
	}, completion.RecorderOptions{DefaultMultiplier: 1})

	cost := svc.CalculateRecordUsageCost(
		context.Background(), gatewaycapture.ProjectMessagesCompletionResult(&gatewayexecution.NativeResult{Model: "gemini-image", ImageCount: 2, ImageSize: "1K"},

			nil), gatewaycapture.ProjectCompletionKey(&apikey.APIKey{GroupID: i64p(groupID), Group: &routing.Group{ID: groupID}}), gatewaycapture.ProjectCompletionProvider(nil), "gemini-image",
		"gemini-image",
		"",
		"",
		0.15,
		1.0,
		nil,
	)

	require.NotNil(t, cost)
	require.Equal(t, string(pricing.BillingModeImage), cost.BillingMode)
	// Allow arithmetic rounding in the configured image-charge comparison.
	require.InDelta(t, 0.5, cost.TotalCost, 1e-12)
	require.InDelta(t, 0.5, cost.ActualCost, 1e-12)
}

// TestGatewayServiceCalculateRecordUsageCost_PricingConfigImageBillingUsesSizeTier
// supplies a 4K result alongside default and 4K card prices. It checks the labeled
// size price multiplied by two images in both base and actual costs.
func TestGatewayServiceCalculateRecordUsageCost_PricingConfigImageBillingUsesSizeTier(t *testing.T) {
	groupID := int64(127)
	defaultPrice := 0.10
	price4K := 0.40
	cache := routingtestkit.NewModelConfigData()
	cache.Prices[routingtestkit.ModelKey{GroupID: groupID, Model: "gemini-image"}] = &pricing.ModelPricingEntry{
		BillingMode:     pricing.BillingModeImage,
		PerRequestPrice: &defaultPrice,
		Intervals: []pricing.PricingInterval{{
			TierLabel:       "4K",
			PerRequestPrice: &price4K,
		}},
	}
	cache.ByGroup[groupID] = &routingtestkit.Configuration{ID: groupID, Status: billing.StatusActive}
	cache.LoadedAt = time.Now()

	pricingConfigService := routingtestkit.ModelConfigFromData(cache)

	svc := completion.NewRecorder(completion.Dependencies{
		Calculator: NewBillingService(nil),
		Prices:     billingtestkit.PriceResolver(pricingConfigService, NewBillingService(nil)),
	}, completion.RecorderOptions{DefaultMultiplier: 1})

	cost := svc.CalculateRecordUsageCost(
		context.Background(), gatewaycapture.ProjectMessagesCompletionResult(&gatewayexecution.NativeResult{Model: "gemini-image", ImageCount: 2, ImageSize: "4K"},

			nil), gatewaycapture.ProjectCompletionKey(&apikey.APIKey{GroupID: i64p(groupID), Group: &routing.Group{ID: groupID}}), gatewaycapture.ProjectCompletionProvider(nil), "gemini-image",
		"gemini-image",
		"",
		"",
		1.0,
		1.0,
		nil,
	)

	require.NotNil(t, cost)
	require.Equal(t, string(pricing.BillingModeImage), cost.BillingMode)
	// Allow arithmetic rounding in the configured image-charge comparison.
	require.InDelta(t, 0.80, cost.TotalCost, 1e-12)
	require.InDelta(t, 0.80, cost.ActualCost, 1e-12)
}

// TestGatewayServiceCalculateRecordUsageCost_UsesSharedImagePrice supplies two
// image outputs and one shared configured image rate. It checks that the selected
// card produces the same expected base and actual dollar amount at factor one.
func TestGatewayServiceCalculateRecordUsageCost_UsesSharedImagePrice(t *testing.T) {
	groupID := int64(129)
	pricingConfigPrice := 0.25

	svc := completion.NewRecorder(completion.Dependencies{
		Calculator: NewBillingService(nil),
		Prices:     newOpenAIImageConfigPricingResolverForTest(t, groupID, "gemini-image", pricingConfigPrice),
	}, completion.RecorderOptions{DefaultMultiplier: 1})

	cost := svc.CalculateRecordUsageCost(
		context.Background(), gatewaycapture.ProjectMessagesCompletionResult(&gatewayexecution.NativeResult{Model: "gemini-image", ImageCount: 2, ImageSize: pricing.ImageBillingSize2K},

			nil), gatewaycapture.ProjectCompletionKey(&apikey.APIKey{
			GroupID: i64p(groupID),
			Group:   &routing.Group{ID: groupID},
		}), gatewaycapture.ProjectCompletionProvider(nil), "gemini-image",
		"gemini-image",
		"",
		"",
		1.0,
		1.0,
		nil,
	)

	require.NotNil(t, cost)
	require.Equal(t, string(pricing.BillingModeImage), cost.BillingMode)
	// Allow arithmetic rounding in the configured image-charge comparison.
	require.InDelta(t, 0.50, cost.TotalCost, 1e-12)
	require.InDelta(t, 0.50, cost.ActualCost, 1e-12)
}

// TestGatewayServiceCalculateRecordUsageCost_PricingConfigImageBillingNormalizesMissingSizeTier
// supplies blank dimensions and a labeled 2K price above the default card rate.
// It checks the normalized billing category prices both image outputs at that label.
func TestGatewayServiceCalculateRecordUsageCost_PricingConfigImageBillingNormalizesMissingSizeTier(t *testing.T) {
	groupID := int64(128)
	defaultPrice := 0.10
	price2K := 0.22
	cache := routingtestkit.NewModelConfigData()
	cache.Prices[routingtestkit.ModelKey{GroupID: groupID, Model: "gemini-image"}] = &pricing.ModelPricingEntry{
		BillingMode:     pricing.BillingModeImage,
		PerRequestPrice: &defaultPrice,
		Intervals: []pricing.PricingInterval{{
			TierLabel:       "2K",
			PerRequestPrice: &price2K,
		}},
	}
	cache.ByGroup[groupID] = &routingtestkit.Configuration{ID: groupID, Status: billing.StatusActive}
	cache.LoadedAt = time.Now()

	pricingConfigService := routingtestkit.ModelConfigFromData(cache)

	svc := completion.NewRecorder(completion.Dependencies{
		Calculator: NewBillingService(nil),
		Prices:     billingtestkit.PriceResolver(pricingConfigService, NewBillingService(nil)),
	}, completion.RecorderOptions{DefaultMultiplier: 1})

	cost := svc.CalculateRecordUsageCost(
		context.Background(), gatewaycapture.ProjectMessagesCompletionResult(&gatewayexecution.NativeResult{Model: "gemini-image", ImageCount: 2, ImageSize: ""},

			nil), gatewaycapture.ProjectCompletionKey(&apikey.APIKey{GroupID: i64p(groupID), Group: &routing.Group{ID: groupID}}), gatewaycapture.ProjectCompletionProvider(nil), "gemini-image",
		"gemini-image",
		"",
		"",
		1.0,
		1.0,
		nil,
	)

	require.NotNil(t, cost)
	require.Equal(t, string(pricing.BillingModeImage), cost.BillingMode)
	// Allow arithmetic rounding in the configured image-charge comparison.
	require.InDelta(t, 0.44, cost.TotalCost, 1e-12)
	require.InDelta(t, 0.44, cost.ActualCost, 1e-12)
}
