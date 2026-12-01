package completion

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// deepseek_tools_pricing_scenario_test.go verifies standalone DeepSeek Search/Fetch
// billing, DeepSeek model server-side tool surcharge toggles, non-peak
// multiplier isolation, empty-result zero pricing, and provider stats base cost.

// deepSeekPricingCatalog provides deterministic model token rates and DeepSeek
// per-1K tool defaults for completion pricing tests.
type deepSeekPricingCatalog struct{}

// GetModelPricing supplies fixed token rates for deepseek-chat.
func (deepSeekPricingCatalog) GetModelPricing(model string) *pricing.CatalogModelPricing {
	if model != "deepseek-chat" {
		return nil
	}
	return &pricing.CatalogModelPricing{
		InputCostPerToken:  1e-6,
		OutputCostPerToken: 2e-6,
	}
}

// ForceUpdate satisfies billing.PricingCatalog as a no-op.
func (deepSeekPricingCatalog) ForceUpdate() error { return nil }

// BillingDefaults supplies the $0.75/1K DeepSeek Search and Fetch defaults.
func (deepSeekPricingCatalog) BillingDefaults() pricing.OperationPrices {
	p := 0.75
	return pricing.OperationPrices{
		DeepSeekSearchPricePer1k: &p,
		DeepSeekFetchPricePer1k:  &p,
	}
}

// TestDeepSeekStandaloneToolPricing verifies catalog default pricing, custom
// per-1K overrides, explicit zero free mode, and empty-result zero per-request
// handling without triggering ErrModelPricingUnavailable.
func TestDeepSeekStandaloneToolPricing(t *testing.T) {
	calculator := billing.NewCalculator(deepSeekPricingCatalog{}, billing.CalculatorOptions{})
	recorder := NewRecorder(Dependencies{Calculator: calculator}, RecorderOptions{})

	// Default catalog rate ($0.75/1K) with non-peak base multiplier 1.5 while peak multiplier is 3.0.
	res := &Result{
		Model:                  "deepseek-search",
		DeepSeekSearchCalls:    2,
		DeepSeekFetchCalls:     1,
		DeepSeekToolStandalone: true,
	}
	cost, err := recorder.CalculateOpenAIRecordUsageCostAt(
		context.Background(), res, &KeySnapshot{Group: &GroupSnapshot{ID: 1}},
		[]string{"deepseek-search"}, 3.0, 1.5, 1.5, 1.5, UsageTokens{}, "", time.Now(),
	)
	require.NoError(t, err)
	require.Equal(t, string(BillingModePerRequest), cost.BillingMode)
	require.InDelta(t, 3*(0.75/1000.0), cost.TotalCost, 1e-12)
	require.InDelta(t, 3*(0.75/1000.0)*1.5, cost.ActualCost, 1e-12)

	// Custom group overrides for Search ($2/1K) and Fetch ($0 free).
	customSearch := 2.0
	freeFetch := 0.0
	keyOverride := &KeySnapshot{
		Group: &GroupSnapshot{
			ID:                       1,
			DeepSeekSearchPricePer1k: &customSearch,
			DeepSeekFetchPricePer1k:  &freeFetch,
		},
	}
	cost, err = recorder.CalculateOpenAIRecordUsageCostAt(
		context.Background(), res, keyOverride,
		[]string{"deepseek-search"}, 1.0, 1.0, 1.0, 1.0, UsageTokens{}, "", time.Now(),
	)
	require.NoError(t, err)
	require.InDelta(t, 2*(2.0/1000.0), cost.TotalCost, 1e-12)
	require.InDelta(t, 2*(2.0/1000.0), cost.ActualCost, 1e-12)

	// Empty-result HTTP 200 (0 calls) still returns per_request with $0 cost.
	emptyRes := &Result{Model: "deepseek-search", DeepSeekToolStandalone: true}
	cost, err = recorder.CalculateOpenAIRecordUsageCostAt(
		context.Background(), emptyRes, &KeySnapshot{Group: &GroupSnapshot{ID: 1}},
		[]string{"deepseek-search"}, 1.0, 1.0, 1.0, 1.0, UsageTokens{}, "", time.Now(),
	)
	require.NoError(t, err)
	require.Equal(t, string(BillingModePerRequest), cost.BillingMode)
	require.Zero(t, cost.TotalCost)
	require.Zero(t, cost.ActualCost)
}

// TestDeepSeekModelToolBillingToggle verifies that model API server-side tool
// usage is free by default and incurs non-peak per-1K surcharges on both OpenAI
// and Messages paths when deepseek_model_tool_billing_enabled is true.
func TestDeepSeekModelToolBillingToggle(t *testing.T) {
	calculator := billing.NewCalculator(deepSeekPricingCatalog{}, billing.CalculatorOptions{})
	recorder := NewRecorder(Dependencies{Calculator: calculator}, RecorderOptions{})

	res := &Result{
		Model:               "deepseek-chat",
		Usage:               TokenUsage{InputTokens: 1000, OutputTokens: 500},
		DeepSeekSearchCalls: 2,
		DeepSeekFetchCalls:  1,
	}
	tokens := UsageTokens{InputTokens: 1000, OutputTokens: 500}
	baseTokenTotal := 1000*1e-6 + 500*2e-6 // $0.002
	toolTotal := 3 * (0.75 / 1000.0)       // $0.00225

	// Toggle off: only token cost is charged (with peak multiplier 2.0).
	keyOff := &KeySnapshot{Group: &GroupSnapshot{ID: 1, DeepSeekModelToolBillingEnabled: false}}
	openAIOff, err := recorder.CalculateOpenAIRecordUsageCostAt(
		context.Background(), res, keyOff, []string{"deepseek-chat"}, 2.0, 1.0, 1.0, 1.0, tokens, "", time.Now(),
	)
	require.NoError(t, err)
	require.InDelta(t, baseTokenTotal, openAIOff.TotalCost, 1e-12)
	require.InDelta(t, baseTokenTotal*2.0, openAIOff.ActualCost, 1e-12)

	msgOff := recorder.CalculateRecordUsageCost(
		context.Background(), res, keyOff, &ProviderSnapshot{Platform: "deepseek"},
		"deepseek-chat", "deepseek-chat", "", "", 2.0, 1.0, nil,
	)
	require.InDelta(t, baseTokenTotal, msgOff.TotalCost, 1e-12)
	require.InDelta(t, baseTokenTotal*2.0, msgOff.ActualCost, 1e-12)

	// Toggle on: token cost uses peak multiplier 2.0 while tool surcharge uses base multiplier 1.0.
	keyOn := &KeySnapshot{Group: &GroupSnapshot{ID: 1, DeepSeekModelToolBillingEnabled: true}}
	openAIOn, err := recorder.CalculateOpenAIRecordUsageCostAt(
		context.Background(), res, keyOn, []string{"deepseek-chat"}, 2.0, 1.0, 1.0, 1.0, tokens, "", time.Now(),
	)
	require.NoError(t, err)
	require.InDelta(t, baseTokenTotal+toolTotal, openAIOn.TotalCost, 1e-12)
	require.InDelta(t, baseTokenTotal*2.0+toolTotal*1.0, openAIOn.ActualCost, 1e-12)

	msgOn := recorder.CalculateRecordUsageCost(
		context.Background(), res, keyOn, &ProviderSnapshot{Platform: "deepseek"},
		"deepseek-chat", "deepseek-chat", "", "", 2.0, 1.0, nil,
	)
	require.InDelta(t, baseTokenTotal+toolTotal, msgOn.TotalCost, 1e-12)
	require.InDelta(t, baseTokenTotal*2.0+toolTotal*1.0, msgOn.ActualCost, 1e-12)
}

// TestDeepSeekStandaloneProviderStatsBaseCost checks that DefaultDeepSeekToolBaseCost
// uses catalog default rates regardless of custom group overrides.
func TestDeepSeekStandaloneProviderStatsBaseCost(t *testing.T) {
	calculator := billing.NewCalculator(deepSeekPricingCatalog{}, billing.CalculatorOptions{})
	baseCost := calculator.DefaultDeepSeekToolBaseCost(2, 3)
	require.NotNil(t, baseCost)
	require.InDelta(t, 5*(0.75/1000.0), *baseCost, 1e-12)

	zeroCost := calculator.DefaultDeepSeekToolBaseCost(0, 0)
	require.NotNil(t, zeroCost)
	require.Zero(t, *zeroCost)
}
