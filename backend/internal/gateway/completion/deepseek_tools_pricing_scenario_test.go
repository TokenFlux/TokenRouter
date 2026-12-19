package completion

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// deepseek_tools_pricing_scenario_test.go verifies standalone DeepSeek Search,
// Fetch, OCR, TTS, and ASR billing alongside in-model server-side tool
// surcharges across pricing.go and record.go. Deterministic catalog fixtures
// check non-peak multiplier isolation, empty-result zero pricing, and catalog
// base-cost fallback for provider statistics.

// deepSeekPricingCatalog provides deterministic model token rates and DeepSeek
// operation defaults for completion pricing tests.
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

// BillingDefaults supplies DeepSeek Search, Fetch, OCR, TTS, and ASR catalog list prices.
func (deepSeekPricingCatalog) BillingDefaults() pricing.OperationPrices {
	searchAndFetch := 0.75
	ocr := 0.225
	tts := 0.45
	asr := 0.116
	return pricing.OperationPrices{
		DeepSeekSearchPricePer1k:    &searchAndFetch,
		DeepSeekFetchPricePer1k:     &searchAndFetch,
		DeepSeekOCRPricePer1kPages:  &ocr,
		DeepSeekTTSPricePer10kChars: &tts,
		DeepSeekASRPricePerHour:     &asr,
	}
}

// TestDeepSeekStandaloneToolPricing exercises standalone Search, Fetch, OCR,
// TTS, and ASR cost calculation under peak and non-peak multipliers. It
// verifies catalog defaults, custom group overrides, explicit zero free rates,
// and empty-result zero per_request handling without pricing errors.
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
		[]string{"deepseek-search"}, 3.0, 1.5, 1.5, 1.5, pricing.UsageTokens{}, "", time.Now(),
	)
	require.NoError(t, err)
	require.Equal(t, string(pricing.BillingModePerRequest), cost.BillingMode)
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
		[]string{"deepseek-search"}, 1.0, 1.0, 1.0, 1.0, pricing.UsageTokens{}, "", time.Now(),
	)
	require.NoError(t, err)
	require.InDelta(t, 2*(2.0/1000.0), cost.TotalCost, 1e-12)
	require.InDelta(t, 2*(2.0/1000.0), cost.ActualCost, 1e-12)

	// Empty-result HTTP 200 (0 calls) still returns per_request with $0 cost.
	emptyRes := &Result{Model: "deepseek-search", DeepSeekToolStandalone: true}
	cost, err = recorder.CalculateOpenAIRecordUsageCostAt(
		context.Background(), emptyRes, &KeySnapshot{Group: &GroupSnapshot{ID: 1}},
		[]string{"deepseek-search"}, 1.0, 1.0, 1.0, 1.0, pricing.UsageTokens{}, "", time.Now(),
	)
	require.NoError(t, err)
	require.Equal(t, string(pricing.BillingModePerRequest), cost.BillingMode)
	require.Zero(t, cost.TotalCost)
	require.Zero(t, cost.ActualCost)

	// OCR (10 pages @ $0.225/1K), TTS (500 chars @ $0.45/10K), and ASR (0.5h @ $0.116/h).
	mediaToolRes := &Result{
		Model:                  "deepseek-ocr",
		DeepSeekOCRPages:       10,
		DeepSeekTTSChars:       500,
		DeepSeekASRHours:       0.5,
		DeepSeekToolStandalone: true,
	}
	expectedMediaTotal := 10*(0.225/1000.0) + 500*(0.45/10000.0) + 0.5*0.116
	cost, err = recorder.CalculateOpenAIRecordUsageCostAt(
		context.Background(), mediaToolRes, &KeySnapshot{Group: &GroupSnapshot{ID: 1}},
		[]string{"deepseek-ocr"}, 2.0, 1.5, 1.5, 1.5, pricing.UsageTokens{}, "", time.Now(),
	)
	require.NoError(t, err)
	require.Equal(t, string(pricing.BillingModePerRequest), cost.BillingMode)
	require.InDelta(t, expectedMediaTotal, cost.TotalCost, 1e-12)
	require.InDelta(t, expectedMediaTotal*1.5, cost.ActualCost, 1e-12)
}

// TestDeepSeekModelToolBillingToggle exercises in-model DeepSeek server-side
// tool usage on both OpenAI and Messages recording paths. It verifies that
// tool usage stays free when deepseek_model_tool_billing_enabled is false and
// adds non-peak per-1K surcharges when enabled.
func TestDeepSeekModelToolBillingToggle(t *testing.T) {
	calculator := billing.NewCalculator(deepSeekPricingCatalog{}, billing.CalculatorOptions{})
	recorder := NewRecorder(Dependencies{Calculator: calculator}, RecorderOptions{})

	res := &Result{
		Model:               "deepseek-chat",
		Usage:               TokenUsage{InputTokens: 1000, OutputTokens: 500},
		DeepSeekSearchCalls: 2,
		DeepSeekFetchCalls:  1,
	}
	tokens := pricing.UsageTokens{InputTokens: 1000, OutputTokens: 500}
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

// TestDeepSeekStandaloneProviderStatsBaseCost supplies standalone Search,
// Fetch, OCR, TTS, and ASR quantities to DefaultDeepSeekToolBaseCost. It
// verifies that provider statistics use catalog list rates and return an
// explicit zero pointer when all quantities are zero.
func TestDeepSeekStandaloneProviderStatsBaseCost(t *testing.T) {
	calculator := billing.NewCalculator(deepSeekPricingCatalog{}, billing.CalculatorOptions{})
	baseCost := calculator.DefaultDeepSeekToolBaseCost(billing.DeepSeekToolUsage{
		SearchCalls: 2,
		FetchCalls:  3,
		OCRPages:    4,
		TTSChars:    200,
		ASRHours:    0.25,
	})
	require.NotNil(t, baseCost)
	expected := 5*(0.75/1000.0) + 4*(0.225/1000.0) + 200*(0.45/10000.0) + 0.25*0.116
	require.InDelta(t, expected, *baseCost, 1e-12)

	zeroCost := calculator.DefaultDeepSeekToolBaseCost(billing.DeepSeekToolUsage{})
	require.NotNil(t, zeroCost)
	require.Zero(t, *zeroCost)

	require.Nil(t, calculator.DefaultDeepSeekToolBaseCost(billing.DeepSeekToolUsage{ASRHours: math.NaN()}))
	require.Nil(t, calculator.DefaultDeepSeekToolBaseCost(billing.DeepSeekToolUsage{ASRHours: math.Inf(1)}))

	// DeepSeek Alpha Search uses requested chat model deepseek-chat; provider stats
	// must record DeepSeek tool base cost instead of 0-token chat catalog pricing.
	resolver := billing.NewPriceResolver(nil, calculator, nil, nil)
	recorder := NewRecorder(Dependencies{Calculator: calculator, Prices: resolver}, RecorderOptions{})
	groupID := int64(7)
	alphaRow := &usage.UsageLog{}
	recorder.applyProviderStatsForRecord(
		context.Background(),
		alphaRow,
		&Result{Model: "deepseek-chat", UpstreamModel: "deepseek-chat", DeepSeekSearchCalls: 2, DeepSeekToolStandalone: true},
		11,
		&groupID,
		"deepseek-chat",
		"deepseek-chat",
		"",
		pricing.UsageTokens{},
		"",
		time.Now(),
	)
	require.NotNil(t, alphaRow.ProviderStatsCost)
	require.InDelta(t, 2*(0.75/1000.0), *alphaRow.ProviderStatsCost, 1e-12)

	emptyToolRow := &usage.UsageLog{}
	recorder.applyProviderStatsForRecord(
		context.Background(),
		emptyToolRow,
		&Result{Model: "deepseek-search", UpstreamModel: "deepseek-search", DeepSeekToolStandalone: true},
		11,
		&groupID,
		"deepseek-search",
		"deepseek-search",
		"",
		pricing.UsageTokens{},
		"",
		time.Now(),
	)
	require.NotNil(t, emptyToolRow.ProviderStatsCost)
	require.Zero(t, *emptyToolRow.ProviderStatsCost)
}
