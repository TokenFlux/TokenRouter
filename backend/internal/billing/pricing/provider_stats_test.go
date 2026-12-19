package pricing

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// provider_stats_test.go exercises independent provider costs using model
// cards and measured token buckets. The cases cover rule priority, explicit
// zero prices, context intervals, and time-based adjustments to custom and
// inherited catalog amounts.

// TestMatchProviderStatsRule_BothEmpty_NoMatch supplies a rule with no group or
// provider selectors. The rule must return false for the supplied identifiers,
// leaving later rules eligible.
func TestMatchProviderStatsRule_BothEmpty_NoMatch(t *testing.T) {
	rule := &ProviderStatsPricingRule{}
	require.False(t, MatchProviderStatsRule(rule, 1, 10))
}

// TestMatchProviderStatsRule_ProviderIDMatch supplies a rule selecting several
// providers and a matching provider ID. Matching that provider must succeed
// despite the unrelated group identifier.
func TestMatchProviderStatsRule_ProviderIDMatch(t *testing.T) {
	rule := &ProviderStatsPricingRule{ProviderIDs: []int64{1, 2, 3}}
	require.True(t, MatchProviderStatsRule(rule, 2, 999))
}

// TestMatchProviderStatsRule_GroupIDMatch supplies a group selector containing
// the requested group ID. The rule must match even though its provider selector
// has no entries.
func TestMatchProviderStatsRule_GroupIDMatch(t *testing.T) {
	rule := &ProviderStatsPricingRule{GroupIDs: []int64{10, 20}}
	require.True(t, MatchProviderStatsRule(rule, 999, 20))
}

// TestMatchProviderStatsRule_BothConfigured_ProviderMatch configures both
// selector lists with only the provider matching. The result must be true,
// protecting provider-or-group selection for this rule.
func TestMatchProviderStatsRule_BothConfigured_ProviderMatch(t *testing.T) {
	rule := &ProviderStatsPricingRule{
		ProviderIDs: []int64{1, 2},
		GroupIDs:    []int64{10, 20},
	}
	require.True(t, MatchProviderStatsRule(rule, 2, 999))
}

// TestMatchProviderStatsRule_BothConfigured_GroupMatch configures both selector
// lists with only the group matching. The result must be true, allowing that
// group to select the rule.
func TestMatchProviderStatsRule_BothConfigured_GroupMatch(t *testing.T) {
	rule := &ProviderStatsPricingRule{
		ProviderIDs: []int64{1, 2},
		GroupIDs:    []int64{10, 20},
	}
	require.True(t, MatchProviderStatsRule(rule, 999, 10))
}

// TestMatchProviderStatsRule_BothConfigured_NeitherMatch supplies identifiers
// absent from both configured selector lists. The rule must return false so a
// later applicable price rule can be considered.
func TestMatchProviderStatsRule_BothConfigured_NeitherMatch(t *testing.T) {
	rule := &ProviderStatsPricingRule{
		ProviderIDs: []int64{1, 2},
		GroupIDs:    []int64{10, 20},
	}
	require.False(t, MatchProviderStatsRule(rule, 999, 999))
}

// TestFindPricingForModel uses an unrestricted predicate with exact and
// wildcard model cards. It checks case-insensitive exact precedence,
// first-wildcard ordering, vendor-independent card membership, and nil for
// unresolved names or lists.
func TestFindPricingForModel(t *testing.T) {
	exactPricing := ModelPricingEntry{
		ID:     1,
		Models: []string{"claude-opus-4"},
	}
	wildcardPricing := ModelPricingEntry{
		ID:     2,
		Models: []string{"claude-*"},
	}
	additionalPricing := ModelPricingEntry{
		ID: 3,

		Models: []string{"gpt-4o"},
	}
	geminiPricing := ModelPricingEntry{
		ID:     4,
		Models: []string{"gemini-2.5-pro"},
	}

	tests := []struct {
		name  string              // subtest display case label
		list  []ModelPricingEntry // ordered candidate price cards
		model string              // queried complete model name
		// wantNil selects the absence assertion; wantID is checked only for a
		// returned card. The table therefore distinguishes no match from a selected
		// stored identifier.
		wantID  int64 // expected selected card identifier
		wantNil bool  // expected absent matching card
	}{
		{
			name:   "exact match",
			list:   []ModelPricingEntry{exactPricing},
			model:  "claude-opus-4",
			wantID: 1,
		},
		{
			name:   "exact match case insensitive",
			list:   []ModelPricingEntry{{ID: 5, Models: []string{"Claude-Opus-4"}}},
			model:  "claude-opus-4",
			wantID: 5,
		},
		{
			name:   "wildcard match",
			list:   []ModelPricingEntry{wildcardPricing},
			model:  "claude-opus-4",
			wantID: 2,
		},
		{
			name:   "exact match takes priority over wildcard",
			list:   []ModelPricingEntry{wildcardPricing, exactPricing},
			model:  "claude-opus-4",
			wantID: 1,
		},
		{
			name:   "same card includes different model vendors",
			list:   []ModelPricingEntry{exactPricing, additionalPricing, geminiPricing},
			model:  "gpt-4o",
			wantID: 3,
		},
		{
			name:   "Gemini model shares the same card",
			list:   []ModelPricingEntry{exactPricing, additionalPricing, geminiPricing},
			model:  "gemini-2.5-pro",
			wantID: 4,
		},
		{
			name:    "no match at all",
			list:    []ModelPricingEntry{exactPricing, wildcardPricing},
			model:   "gpt-4o",
			wantNil: true,
		},
		{
			name:    "empty list returns nil",
			list:    nil,
			model:   "claude-opus-4",
			wantNil: true,
		},
		{
			name: "wildcard matches by config order (first match wins)",
			list: []ModelPricingEntry{
				{ID: 10, Models: []string{"claude-*"}},
				{ID: 11, Models: []string{"claude-opus-*"}},
			},
			model:  "claude-opus-4",
			wantID: 10, // claude-* is the first matching wildcard.
		},
		{
			name: "shorter wildcard used when longer does not match",
			list: []ModelPricingEntry{
				{ID: 10, Models: []string{"claude-*"}},
				{ID: 11, Models: []string{"claude-opus-*"}},
			},
			model:  "claude-sonnet-4",
			wantID: 10, // Matches claude-*.
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := FindPricingForModelByPredicate(tt.list, tt.model, nil)
			if tt.wantNil {
				require.Nil(t, result)
				return
			}
			require.NotNil(t, result)
			require.Equal(t, tt.wantID, result.ID)
		})
	}
}

// TestCalculateStatsCost_NilPricing attempts a statistics calculation with an
// absent price card. The returned nil cost must leave the caller free to try
// another price source.
func TestCalculateStatsCost_NilPricing(t *testing.T) {
	result := calculateStatsCost("", nil, UsageTokens{}, 1, statsCostOptions{})
	require.Nil(t, result)
}

// TestCalculateStatsCost_TokenBilling supplies separate input and output rates
// with positive usage. The statistics total must equal the sum of both
// independently priced token counts.
func TestCalculateStatsCost_TokenBilling(t *testing.T) {
	pricing := &ModelPricingEntry{
		BillingMode: BillingModeToken,
		InputPrice:  contractFloat(0.001),
		OutputPrice: contractFloat(0.002),
	}
	tokens := UsageTokens{
		InputTokens:  100,
		OutputTokens: 50,
	}
	result := calculateStatsCost("", pricing, tokens, 1, statsCostOptions{})
	require.NotNil(t, result)
	// Input and output USD components combine decimal float64 prices; permit
	// binary rounding in their summed expected cost.
	require.InDelta(t, 0.2, *result, 1e-12)
}

// TestCalculateStatsCost_TokenBilling_WithCache adds cache creation and read
// usage to text input and output. The resulting statistics amount must include
// each programmed token bucket.
func TestCalculateStatsCost_TokenBilling_WithCache(t *testing.T) {
	pricing := &ModelPricingEntry{
		BillingMode:     BillingModeToken,
		InputPrice:      contractFloat(0.001),
		OutputPrice:     contractFloat(0.002),
		CacheWritePrice: contractFloat(0.003),
		CacheReadPrice:  contractFloat(0.0005),
	}
	tokens := UsageTokens{
		InputTokens:         100,
		OutputTokens:        50,
		CacheCreationTokens: 200,
		CacheReadTokens:     300,
	}
	result := calculateStatsCost("", pricing, tokens, 1, statsCostOptions{})
	require.NotNil(t, result)
	// The text and aggregate cache buckets sum four decimal amounts; allow float64
	// rounding residue in that total.
	require.InDelta(t, 0.95, *result, 1e-12)
}

// TestCalculateStatsCost_TokenBilling_WithCacheTTLPricing supplies separate
// short and hourly cache rates with matching usage details. The result must
// equal the independently priced 40-token and 60-token TTL amounts.
func TestCalculateStatsCost_TokenBilling_WithCacheTTLPricing(t *testing.T) {
	pricing := &ModelPricingEntry{
		BillingMode:       BillingModeToken,
		CacheWritePrice:   contractFloat(0.003),
		CacheWrite1hPrice: contractFloat(0.006),
	}
	tokens := UsageTokens{
		CacheCreationTokens:   100,
		CacheCreation5mTokens: 40,
		CacheCreation1hTokens: 60,
	}
	result := calculateStatsCost("", pricing, tokens, 1, statsCostOptions{})
	require.NotNil(t, result)
	// Separately priced forty short-TTL and sixty hourly tokens produce decimal
	// USD components; allow binary rounding when summing them.
	require.InDelta(t, 0.48, *result, 1e-12)
}

// TestProviderStatsImageInputPricing splits ordinary and cached image
// tokens for the selected interval. The card's image input amount must
// apply independently of text pricing and the image output charge.
func TestProviderStatsImageInputPricing(t *testing.T) {
	tokens := UsageTokens{
		InputTokens: 10, ImageInputTokens: 8,
		CacheReadTokens: 2, ImageCacheReadTokens: 2,
		ImageOutputTokens: 1,
	}
	card := ModelPricingEntry{
		InputPrice:       contractFloat(1),
		CacheReadPrice:   contractFloat(1),
		ImageOutputPrice: contractFloat(5),
	}
	require.Equal(t, contractFloat(17), calculateStatsCost("", &card, tokens, 1, statsCostOptions{}))
	card.Intervals = []PricingInterval{{
		MinTokens:      5,
		InputPrice:     contractFloat(2),
		CacheReadPrice: contractFloat(1),
	}}
	require.Equal(t, contractFloat(27), calculateStatsCost("", &card, tokens, 1, statsCostOptions{}))
	card.ImageInputPrice = contractFloat(0)
	require.Equal(t, contractFloat(15), calculateStatsCost("", &card, tokens, 1, statsCostOptions{}))
	card.ImageInputPrice = contractFloat(3)
	require.Equal(t, contractFloat(33), calculateStatsCost("", &card, tokens, 1, statsCostOptions{}))
}

// TestCalculateStatsCost_TokenBilling_WithImageOutput supplies total output
// tokens alongside the image-output subset and separate rates. Statistics must
// subtract ImageOutputTokens from OutputTokens so image output tokens are not
// double-charged, matching CalculateCost.
func TestCalculateStatsCost_TokenBilling_WithImageOutput(t *testing.T) {
	pricing := &ModelPricingEntry{
		BillingMode:      BillingModeToken,
		InputPrice:       contractFloat(0.001),
		OutputPrice:      contractFloat(0.002),
		ImageOutputPrice: contractFloat(0.01),
	}
	tokens := UsageTokens{
		InputTokens:       100,
		OutputTokens:      50,
		ImageOutputTokens: 10,
	}
	result := calculateStatsCost("", pricing, tokens, 1, statsCostOptions{})
	require.NotNil(t, result)
	// 100 input * 0.001 + (50 - 10) text output * 0.002 + 10 image output * 0.01 = 0.28.
	require.InDelta(t, 0.28, *result, 1e-12)
}

// TestCalculateStatsCost_TokenBilling_PartialPricesNil supplies only an input
// rate while reporting output and cache usage. The resulting cost must charge
// input alone and keep omitted bucket prices at zero.
func TestCalculateStatsCost_TokenBilling_PartialPricesNil(t *testing.T) {
	pricing := &ModelPricingEntry{
		BillingMode: BillingModeToken,
		InputPrice:  contractFloat(0.001),
		// Omitted output and cache prices count as zero.
	}
	tokens := UsageTokens{
		InputTokens:         100,
		OutputTokens:        50,
		CacheCreationTokens: 200,
	}
	result := calculateStatsCost("", pricing, tokens, 1, statsCostOptions{})
	require.NotNil(t, result)
	// The input-only amount multiplies a decimal unit rate by usage; permit
	// float64 representation residue in its comparison.
	require.InDelta(t, 0.1, *result, 1e-12)
}

// TestCalculateStatsCost_TokenBilling_AllTokensZero supplies a priced card with
// no reported usage. The result must be nil, allowing subsequent price-source
// selection instead of a handled zero override.
func TestCalculateStatsCost_TokenBilling_AllTokensZero(t *testing.T) {
	pricing := &ModelPricingEntry{
		BillingMode: BillingModeToken,
		InputPrice:  contractFloat(0.001),
		OutputPrice: contractFloat(0.002),
	}
	tokens := UsageTokens{} // All usage is zero.
	result := calculateStatsCost("", pricing, tokens, 1, statsCostOptions{})
	// Zero usage yields nil, allowing the caller to continue price resolution.
	require.Nil(t, result)
}

// TestCalculateStatsCost_TokenBilling_ExplicitZeroPriceOverrides combines
// positive usage with a present zero input price. The calculation must return a
// present zero cost so it remains an applicable override.
func TestCalculateStatsCost_TokenBilling_ExplicitZeroPriceOverrides(t *testing.T) {
	pricing := &ModelPricingEntry{
		BillingMode: BillingModeToken,
		InputPrice:  contractFloat(0),
	}
	tokens := UsageTokens{InputTokens: 100, OutputTokens: 50}
	result := calculateStatsCost("", pricing, tokens, 1, statsCostOptions{})
	require.NotNil(t, result)
	require.Zero(t, *result)
}

// TestCalculateStatsCost_TokenBilling_BlankPricingDoesNotOverride supplies
// positive usage and a card containing no token prices. The returned nil cost
// must leave another rule or catalog price eligible.
func TestCalculateStatsCost_TokenBilling_BlankPricingDoesNotOverride(t *testing.T) {
	pricing := &ModelPricingEntry{
		BillingMode: BillingModeToken,
	}
	tokens := UsageTokens{InputTokens: 100}
	result := calculateStatsCost("", pricing, tokens, 1, statsCostOptions{})
	require.Nil(t, result)
}

// TestCalculateStatsCost_PerRequestBilling supplies token usage beside a flat
// price and three requests. The result must equal the flat amount times request
// count regardless of those token counts.
func TestCalculateStatsCost_PerRequestBilling(t *testing.T) {
	pricing := &ModelPricingEntry{
		BillingMode:     BillingModePerRequest,
		PerRequestPrice: contractFloat(0.05),
	}
	tokens := UsageTokens{InputTokens: 999, OutputTokens: 999}
	result := calculateStatsCost("", pricing, tokens, 3, statsCostOptions{})
	require.NotNil(t, result)
	// Three flat request amounts multiply a decimal USD unit price; allow binary
	// rounding in the expected request total.
	require.InDelta(t, 0.15, *result, 1e-12)
}

// TestCalculateStatsCost_PerRequestBilling_PriceNil selects request mode with
// its flat amount omitted. The returned nil cost must leave the missing-price
// case distinguishable from free billing.
func TestCalculateStatsCost_PerRequestBilling_PriceNil(t *testing.T) {
	pricing := &ModelPricingEntry{
		BillingMode: BillingModePerRequest,
		// Per-request price intentionally omitted.
	}
	result := calculateStatsCost("", pricing, UsageTokens{}, 1, statsCostOptions{})
	require.Nil(t, result)
}

// TestCalculateStatsCost_PerRequestBilling_ExplicitZeroPrice selects request
// mode with a present zero amount. The result must remain present and zero so
// callers recognize a free override.
func TestCalculateStatsCost_PerRequestBilling_ExplicitZeroPrice(t *testing.T) {
	pricing := &ModelPricingEntry{
		BillingMode:     BillingModePerRequest,
		PerRequestPrice: contractFloat(0),
	}
	result := calculateStatsCost("", pricing, UsageTokens{}, 1, statsCostOptions{})
	require.NotNil(t, result)
	require.Zero(t, *result)
}

// TestCalculateStatsCost_ImageBilling supplies a flat image amount and a count
// of two. The returned statistics cost must equal two copies of that unit
// amount.
func TestCalculateStatsCost_ImageBilling(t *testing.T) {
	pricing := &ModelPricingEntry{
		BillingMode:     BillingModeImage,
		PerRequestPrice: contractFloat(0.10),
	}
	result := calculateStatsCost("", pricing, UsageTokens{}, 2, statsCostOptions{})
	require.NotNil(t, result)
	// Two flat image amounts multiply a decimal USD price; permit float64
	// representation residue in the expected image total.
	require.InDelta(t, 0.20, *result, 1e-12)
}

// TestCalculateStatsCost_ImageBilling_PriceNil selects image mode with the flat
// amount omitted. The calculation must return nil, allowing later rules or the
// catalog to resolve the cost.
func TestCalculateStatsCost_ImageBilling_PriceNil(t *testing.T) {
	pricing := &ModelPricingEntry{
		BillingMode: BillingModeImage,
		// Per-request price intentionally omitted.
	}
	result := calculateStatsCost("", pricing, UsageTokens{}, 1, statsCostOptions{})
	require.Nil(t, result)
}

// TestCalculateStatsCost_AppliesPriceMultiplier applies a paid token multiplier
// and a zero request multiplier. The token amount must scale by 1.5, while the
// request override remains present at zero.
func TestCalculateStatsCost_AppliesPriceMultiplier(t *testing.T) {
	t.Run("token 定价", func(t *testing.T) {
		pricing := &ModelPricingEntry{
			BillingMode:     BillingModeToken,
			PriceMultiplier: contractFloat(1.5),
			InputPrice:      contractFloat(0.001),
		}
		result := calculateStatsCost("", pricing, UsageTokens{InputTokens: 100}, 1, statsCostOptions{})
		require.NotNil(t, result)
		// The paid token total combines its decimal rate and 1.5 factor; allow
		// multiplication rounding in that expected USD amount.
		require.InDelta(t, 0.15, *result, 1e-12)
	})

	t.Run("按次定价", func(t *testing.T) {
		pricing := &ModelPricingEntry{
			BillingMode:     BillingModePerRequest,
			PriceMultiplier: contractFloat(0),
			PerRequestPrice: contractFloat(0.25),
		}
		result := calculateStatsCost("", pricing, UsageTokens{}, 2, statsCostOptions{})
		require.NotNil(t, result)
		require.Zero(t, *result)
	})
}

// TestCalculateStatsCost_DefaultBillingMode_FallsToToken leaves the mode empty
// while supplying input and output prices. The resulting cost must use both
// token counts and their configured rates.
func TestCalculateStatsCost_DefaultBillingMode_FallsToToken(t *testing.T) {
	// An empty BillingMode uses token billing.
	pricing := &ModelPricingEntry{
		InputPrice:  contractFloat(0.001),
		OutputPrice: contractFloat(0.002),
	}
	tokens := UsageTokens{
		InputTokens:  100,
		OutputTokens: 50,
	}
	result := calculateStatsCost("", pricing, tokens, 1, statsCostOptions{})
	require.NotNil(t, result)
	// Default-mode input and output charges use decimal USD token rates; tolerate
	// float64 residue in their summed amount.
	require.InDelta(t, 0.2, *result, 1e-12)
}

// TestTryCustomRules_FirstMatchWins supplies two applicable group rules with
// different rates for the same model. The returned amount must use the first
// rule in the supplied list.
func TestTryCustomRules_FirstMatchWins(t *testing.T) {
	configPricing := &struct {
		// ordered test statistics-price rules
		ProviderStatsPricingRules []ProviderStatsPricingRule
	}{
		ProviderStatsPricingRules: []ProviderStatsPricingRule{
			{
				GroupIDs: []int64{1},
				Pricing: []ModelPricingEntry{
					{ID: 100, Models: []string{"claude-opus-4"}, InputPrice: contractFloat(0.01), OutputPrice: contractFloat(0.02)},
				},
			},
			{
				GroupIDs: []int64{1},
				Pricing: []ModelPricingEntry{
					{ID: 200, Models: []string{"claude-opus-4"}, InputPrice: contractFloat(0.99), OutputPrice: contractFloat(0.99)},
				},
			},
		},
	}
	tokens := UsageTokens{InputTokens: 100, OutputTokens: 50}
	result, _ := tryCustomRulesWithMode("claude-opus-4", ProviderStatsInput{
		Rules:        configPricing.ProviderStatsPricingRules,
		ProviderID:   999,
		GroupID:      1,
		Tokens:       tokens,
		RequestCount: 1,
	})
	require.NotNil(t, result)
	// The first card's input and output prices add two decimal USD components;
	// allow binary rounding in that selected cost.
	require.InDelta(t, 2.0, *result, 1e-12)
}

// TestTryCustomRules_SkipsNonMatchingRules places a mismatched provider rule
// before a matching group rule. The returned cost must use the later group's
// input price.
func TestTryCustomRules_SkipsNonMatchingRules(t *testing.T) {
	configPricing := &struct {
		// ordered test statistics-price rules
		ProviderStatsPricingRules []ProviderStatsPricingRule
	}{
		ProviderStatsPricingRules: []ProviderStatsPricingRule{
			{
				ProviderIDs: []int64{888}, // Provider does not match.
				Pricing: []ModelPricingEntry{
					{ID: 100, Models: []string{"claude-opus-4"}, InputPrice: contractFloat(0.99)},
				},
			},
			{
				GroupIDs: []int64{1}, // Group matches.
				Pricing: []ModelPricingEntry{
					{ID: 200, Models: []string{"claude-opus-4"}, InputPrice: contractFloat(0.05)},
				},
			},
		},
	}
	tokens := UsageTokens{InputTokens: 100}
	result, _ := tryCustomRulesWithMode("claude-opus-4", ProviderStatsInput{
		Rules:        configPricing.ProviderStatsPricingRules,
		ProviderID:   999,
		GroupID:      1,
		Tokens:       tokens,
		RequestCount: 1,
	})
	require.NotNil(t, result)
	// The later group's input cost uses its decimal unit amount; allow
	// multiplication rounding in the expected USD total.
	require.InDelta(t, 5.0, *result, 1e-12)
}

// TestTryCustomRules_NoMatch_ReturnsNil supplies a rule whose provider and
// group selectors both miss. The resolver must return nil so its caller can
// attempt catalog pricing.
func TestTryCustomRules_NoMatch_ReturnsNil(t *testing.T) {
	configPricing := &struct {
		// ordered test statistics-price rules
		ProviderStatsPricingRules []ProviderStatsPricingRule
	}{
		ProviderStatsPricingRules: []ProviderStatsPricingRule{
			{
				ProviderIDs: []int64{888},
				Pricing: []ModelPricingEntry{
					{ID: 100, Models: []string{"claude-opus-4"}, InputPrice: contractFloat(0.01)},
				},
			},
		},
	}
	tokens := UsageTokens{InputTokens: 100}
	result, _ := tryCustomRulesWithMode("claude-opus-4", ProviderStatsInput{
		Rules:        configPricing.ProviderStatsPricingRules,
		ProviderID:   999,
		GroupID:      2,
		Tokens:       tokens,
		RequestCount: 1,
	})
	require.Nil(t, result) // Neither provider nor group matches.
}

// TestTryCustomRules_RuleMatchesButModelNot_ContinuesToNext supplies an
// applicable group rule for a different model. Resolution must continue to the
// later matching model card and return its input cost.
func TestTryCustomRules_RuleMatchesButModelNot_ContinuesToNext(t *testing.T) {
	configPricing := &struct {
		// ordered test statistics-price rules
		ProviderStatsPricingRules []ProviderStatsPricingRule
	}{
		ProviderStatsPricingRules: []ProviderStatsPricingRule{
			{
				GroupIDs: []int64{1},
				Pricing: []ModelPricingEntry{
					{ID: 100, Models: []string{"gpt-4o"}, InputPrice: contractFloat(0.01)}, // Model does not match.
				},
			},
			{
				GroupIDs: []int64{1},
				Pricing: []ModelPricingEntry{
					{ID: 200, Models: []string{"claude-opus-4"}, InputPrice: contractFloat(0.05)}, // Model matches.
				},
			},
		},
	}
	tokens := UsageTokens{InputTokens: 100}
	result, _ := tryCustomRulesWithMode("claude-opus-4", ProviderStatsInput{
		Rules:        configPricing.ProviderStatsPricingRules,
		ProviderID:   999,
		GroupID:      1,
		Tokens:       tokens,
		RequestCount: 1,
	})
	require.NotNil(t, result)
	// The model-matched second card supplies a decimal input rate; permit
	// multiplication residue in its expected USD total.
	require.InDelta(t, 5.0, *result, 1e-12) // Uses the second rule.
}

// TestCalculateStatsCostAt_TimePricing exercises token flat prices, context
// intervals, price multiplier composition, explicit free overrides, non-token
// modes, and weekdays-only schedules. It verifies active scaling inside daily
// windows and 1x degradation for zero instants, missing loaders, or invalid
// zones.
func TestCalculateStatsCostAt_TimePricing(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	inWindowWeekday := time.Date(2026, 8, 17, 2, 0, 0, 0, shanghai)   // Monday 02:00
	inWindowWeekend := time.Date(2026, 8, 16, 2, 0, 0, 0, shanghai)   // Sunday 02:00
	outWindowWeekday := time.Date(2026, 8, 17, 12, 0, 0, 0, shanghai) // Monday 12:00

	schedule := &TimePricingConfig{
		Timezone:     "Asia/Shanghai",
		WeekdaysOnly: true,
		Periods: []TimePricingPeriod{
			{StartTime: "00:00", EndTime: "08:00", Multiplier: 0.5},
		},
	}

	t.Run("flat token card scales inside window and preserves 1x outside or on weekend", func(t *testing.T) {
		card := &ModelPricingEntry{
			BillingMode: BillingModeToken,
			InputPrice:  contractFloat(0.01),
			TimePricing: schedule,
		}
		tokens := UsageTokens{InputTokens: 100}

		gotIn := calculateStatsCost("", card, tokens, 1, statsCostOptions{pricingAt: inWindowWeekday, loadLocation: time.LoadLocation})
		require.NotNil(t, gotIn)
		require.InDelta(t, 0.5, *gotIn, 1e-12)

		gotOut := calculateStatsCost("", card, tokens, 1, statsCostOptions{pricingAt: outWindowWeekday, loadLocation: time.LoadLocation})
		require.NotNil(t, gotOut)
		require.InDelta(t, 1.0, *gotOut, 1e-12)

		gotWeekend := calculateStatsCost("", card, tokens, 1, statsCostOptions{pricingAt: inWindowWeekend, loadLocation: time.LoadLocation})
		require.NotNil(t, gotWeekend)
		require.InDelta(t, 1.0, *gotWeekend, 1e-12)
	})

	t.Run("context interval and price multiplier compose with time pricing", func(t *testing.T) {
		maxTokens := 1000
		card := &ModelPricingEntry{
			BillingMode:     BillingModeToken,
			PriceMultiplier: contractFloat(2.0),
			Intervals: []PricingInterval{
				{MinTokens: 0, MaxTokens: &maxTokens, InputPrice: contractFloat(0.02)},
			},
			TimePricing: &TimePricingConfig{
				Timezone: "Asia/Shanghai",
				Periods:  []TimePricingPeriod{{StartTime: "00:00", EndTime: "08:00", Multiplier: 0.5}},
			},
		}
		got := calculateStatsCost("", card, UsageTokens{InputTokens: 100}, 1, statsCostOptions{pricingAt: inWindowWeekday, loadLocation: time.LoadLocation})
		require.NotNil(t, got)
		// 100 * 0.02 = 2.0; * 0.5 (time) * 2.0 (price_multiplier) = 2.0.
		require.InDelta(t, 2.0, *got, 1e-12)
	})

	t.Run("explicit zero token card stays zero under time pricing", func(t *testing.T) {
		card := &ModelPricingEntry{
			BillingMode: BillingModeToken,
			InputPrice:  contractFloat(0),
			TimePricing: schedule,
		}
		got := calculateStatsCost("", card, UsageTokens{InputTokens: 100}, 1, statsCostOptions{pricingAt: inWindowWeekday, loadLocation: time.LoadLocation})
		require.NotNil(t, got)
		require.Zero(t, *got)
	})

	t.Run("zero instant, Local zone, and nil loader degrade to 1x", func(t *testing.T) {
		card := &ModelPricingEntry{
			BillingMode: BillingModeToken,
			InputPrice:  contractFloat(0.01),
			TimePricing: schedule,
		}
		tokens := UsageTokens{InputTokens: 100}

		gotZeroAt := calculateStatsCost("", card, tokens, 1, statsCostOptions{loadLocation: time.LoadLocation})
		require.NotNil(t, gotZeroAt)
		require.InDelta(t, 1.0, *gotZeroAt, 1e-12)

		gotNilLoader := calculateStatsCost("", card, tokens, 1, statsCostOptions{pricingAt: inWindowWeekday})
		require.NotNil(t, gotNilLoader)
		require.InDelta(t, 1.0, *gotNilLoader, 1e-12)

		localCard := card.Clone()
		localCard.TimePricing.Timezone = "Local"
		gotLocal := calculateStatsCost("", &localCard, tokens, 1, statsCostOptions{pricingAt: inWindowWeekday, loadLocation: time.LoadLocation})
		require.NotNil(t, gotLocal)
		require.InDelta(t, 1.0, *gotLocal, 1e-12)
	})

	t.Run("per-request, image, and video cards ignore time pricing", func(t *testing.T) {
		for _, mode := range []BillingMode{BillingModePerRequest, BillingModeImage} {
			card := &ModelPricingEntry{
				BillingMode:     mode,
				PerRequestPrice: contractFloat(0.05),
				TimePricing:     schedule,
			}
			got := calculateStatsCost("", card, UsageTokens{}, 2, statsCostOptions{pricingAt: inWindowWeekday, loadLocation: time.LoadLocation})
			require.NotNil(t, got)
			require.InDelta(t, 0.10, *got, 1e-12)
		}
		videoCard := &ModelPricingEntry{
			BillingMode:     BillingModeVideo,
			PerRequestPrice: contractFloat(0.25),
			TimePricing:     schedule,
		}
		gotVideo := calculateStatsCost("", videoCard, UsageTokens{}, 4, statsCostOptions{pricingAt: inWindowWeekday, loadLocation: time.LoadLocation})
		require.NotNil(t, gotVideo)
		require.InDelta(t, 1.0, *gotVideo, 1e-12)

		videoTokenOnly := &ModelPricingEntry{
			BillingMode: BillingModeVideo,
			InputPrice:  contractFloat(0.01),
		}
		require.Nil(t, calculateStatsCost("", videoTokenOnly, UsageTokens{InputTokens: 100}, 1, statsCostOptions{pricingAt: inWindowWeekday, loadLocation: time.LoadLocation}))
	})
}

// TestResolveProviderStatsOverrideWithMode_TimePricingOnlyCard configures a
// wildcard token card with only TimePricing ahead of an explicit fallback rule.
// It verifies catalog base scaling inside and outside the schedule,
// fallthrough to later explicit rules or nil when catalog pricing is absent,
// and explicit stats-price boundaries for image-input and interval cards.
func TestResolveProviderStatsOverrideWithMode_TimePricingOnlyCard(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	inWindow := time.Date(2026, 8, 17, 2, 0, 0, 0, shanghai)
	outWindow := time.Date(2026, 8, 17, 12, 0, 0, 0, shanghai)

	rules := []ProviderStatsPricingRule{
		{
			GroupIDs: []int64{10},
			Pricing: []ModelPricingEntry{
				{
					Models:      []string{"claude-*"},
					BillingMode: BillingModeToken,
					TimePricing: &TimePricingConfig{
						Timezone: "Asia/Shanghai",
						Periods:  []TimePricingPeriod{{StartTime: "00:00", EndTime: "08:00", Multiplier: 0.5}},
					},
				},
			},
		},
		{
			GroupIDs: []int64{10},
			Pricing: []ModelPricingEntry{
				{
					Models:      []string{"claude-custom"},
					BillingMode: BillingModeToken,
					InputPrice:  contractFloat(0.03),
				},
			},
		},
	}

	gotIn, mode := ResolveProviderStatsOverrideWithMode(ProviderStatsInput{
		Rules:        rules,
		ProviderID:   1,
		GroupID:      10,
		Models:       []string{"claude-sonnet-4"},
		Tokens:       UsageTokens{InputTokens: 100},
		RequestCount: 1,
		PricingAt:    inWindow,
		LoadLocation: time.LoadLocation,
		CatalogBaseCost: func() *float64 {
			return contractFloat(4.0)
		},
	})
	require.NotNil(t, gotIn)
	require.Equal(t, BillingModeToken, mode)
	require.InDelta(t, 2.0, *gotIn, 1e-12)

	gotOut, mode := ResolveProviderStatsOverrideWithMode(ProviderStatsInput{
		Rules:        rules,
		ProviderID:   1,
		GroupID:      10,
		Models:       []string{"claude-sonnet-4"},
		Tokens:       UsageTokens{InputTokens: 100},
		RequestCount: 1,
		PricingAt:    outWindow,
		LoadLocation: time.LoadLocation,
		CatalogBaseCost: func() *float64 {
			return contractFloat(4.0)
		},
	})
	require.NotNil(t, gotOut)
	require.Equal(t, BillingModeToken, mode)
	require.InDelta(t, 4.0, *gotOut, 1e-12)

	// When catalog pricing is unavailable, the time-pricing-only rule cannot
	// resolve and falls through to a later explicit rule.
	gotFallback, mode := ResolveProviderStatsOverrideWithMode(ProviderStatsInput{
		Rules:           rules,
		ProviderID:      1,
		GroupID:         10,
		Models:          []string{"claude-custom"},
		Tokens:          UsageTokens{InputTokens: 100},
		RequestCount:    1,
		PricingAt:       inWindow,
		LoadLocation:    time.LoadLocation,
		CatalogBaseCost: func() *float64 { return nil },
	})
	require.NotNil(t, gotFallback)
	require.Equal(t, BillingModeToken, mode)
	require.InDelta(t, 3.0, *gotFallback, 1e-12)

	// When both catalog and later rules miss, the result remains nil.
	gotNil, mode := ResolveProviderStatsOverrideWithMode(ProviderStatsInput{
		Rules:           rules,
		ProviderID:      1,
		GroupID:         10,
		Models:          []string{"claude-unknown"},
		Tokens:          UsageTokens{InputTokens: 100},
		RequestCount:    1,
		PricingAt:       inWindow,
		LoadLocation:    time.LoadLocation,
		CatalogBaseCost: nil,
	})
	require.Nil(t, gotNil)
	require.Empty(t, mode)

	// An explicit image rate makes the card self-priced. The time period
	// scales the image charge without adding the supplied catalog base.
	imageInputOnlyRules := []ProviderStatsPricingRule{{
		GroupIDs: []int64{10},
		Pricing: []ModelPricingEntry{{
			Models:          []string{"claude-vision"},
			BillingMode:     BillingModeToken,
			ImageInputPrice: contractFloat(0.05),
			TimePricing: &TimePricingConfig{
				Timezone: "Asia/Shanghai",
				Periods:  []TimePricingPeriod{{StartTime: "00:00", EndTime: "08:00", Multiplier: 0.5}},
			},
		}},
	}}
	gotImageInputOnly, mode := ResolveProviderStatsOverrideWithMode(ProviderStatsInput{
		Rules:           imageInputOnlyRules,
		ProviderID:      1,
		GroupID:         10,
		Models:          []string{"claude-vision"},
		Tokens:          UsageTokens{InputTokens: 100, ImageInputTokens: 40},
		RequestCount:    1,
		PricingAt:       inWindow,
		LoadLocation:    time.LoadLocation,
		CatalogBaseCost: func() *float64 { return contractFloat(4.0) },
	})
	require.NotNil(t, gotImageInputOnly)
	require.Equal(t, BillingModeToken, mode)
	require.InDelta(t, 1.0, *gotImageInputOnly, 1e-12)

	// A card with explicit interval token prices does not inherit catalog base
	// when usage falls outside the configured interval range.
	intervalOnlyRules := []ProviderStatsPricingRule{{
		GroupIDs: []int64{10},
		Pricing: []ModelPricingEntry{{
			Models:      []string{"claude-tiered"},
			BillingMode: BillingModeToken,
			Intervals:   []PricingInterval{{MinTokens: 200000, InputPrice: contractFloat(0.02)}},
			TimePricing: &TimePricingConfig{
				Timezone: "Asia/Shanghai",
				Periods:  []TimePricingPeriod{{StartTime: "00:00", EndTime: "08:00", Multiplier: 0.5}},
			},
		}},
	}}
	gotBelowInterval, mode := ResolveProviderStatsOverrideWithMode(ProviderStatsInput{
		Rules:           intervalOnlyRules,
		ProviderID:      1,
		GroupID:         10,
		Models:          []string{"claude-tiered"},
		Tokens:          UsageTokens{InputTokens: 100},
		RequestCount:    1,
		PricingAt:       inWindow,
		LoadLocation:    time.LoadLocation,
		CatalogBaseCost: func() *float64 { return contractFloat(4.0) },
	})
	require.Nil(t, gotBelowInterval)
	require.Empty(t, mode)
}

// TestCalculateStatsCost_AlignsWithCalculateCost verifies that provider-stats
// token intervals exclude OutputTokens, inherit omitted flat buckets, and
// forward DefaultCacheWriteFamily, SizeTier, and UsageUnits through
// ResolvePriceCards and CalculateCost without service-tier or effort scaling.
func TestCalculateStatsCost_AlignsWithCalculateCost(t *testing.T) {
	maxLow := 1000
	card := &ModelPricingEntry{
		BillingMode:    BillingModeToken,
		InputPrice:     contractFloat(0.001),
		CacheReadPrice: contractFloat(0.0005),
		Intervals: []PricingInterval{
			{MinTokens: 0, MaxTokens: &maxLow, InputPrice: contractFloat(0.001)},
			{MinTokens: maxLow, InputPrice: contractFloat(0.005)},
		},
	}
	// OutputTokens must not push context length past 1000; CacheReadPrice inherits 0.0005.
	got := calculateStatsCost("", card, UsageTokens{InputTokens: 500, OutputTokens: 2000, CacheReadTokens: 200}, 1, statsCostOptions{})
	require.NotNil(t, got)
	require.InDelta(t, 500*0.001+200*0.0005, *got, 1e-12)

	// DefaultCacheWriteFamily selects the OpenAI (30m/12h) vs Claude (5m/1h) TTL family.
	cacheRules := []ProviderStatsPricingRule{{
		GroupIDs: []int64{10},
		Pricing: []ModelPricingEntry{{
			Models:             []string{"gpt-cache"},
			BillingMode:        BillingModeToken,
			CacheWrite5mPrice:  contractFloat(0.02),
			CacheWrite30mPrice: contractFloat(0.05),
		}},
	}}
	openaiCost, openaiMode := ResolveProviderStatsOverrideWithMode(ProviderStatsInput{
		Rules:                   cacheRules,
		GroupID:                 10,
		Models:                  []string{"gpt-cache"},
		Tokens:                  UsageTokens{CacheCreationTokens: 100},
		DefaultCacheWriteFamily: CacheWriteFamilyOpenAI,
	})
	require.Equal(t, BillingModeToken, openaiMode)
	require.NotNil(t, openaiCost)
	require.InDelta(t, 5.0, *openaiCost, 1e-12)

	claudeCost, claudeMode := ResolveProviderStatsOverrideWithMode(ProviderStatsInput{
		Rules:                   cacheRules,
		GroupID:                 10,
		Models:                  []string{"gpt-cache"},
		Tokens:                  UsageTokens{CacheCreationTokens: 100},
		DefaultCacheWriteFamily: CacheWriteFamilyClaude,
	})
	require.Equal(t, BillingModeToken, claudeMode)
	require.NotNil(t, claudeCost)
	require.InDelta(t, 2.0, *claudeCost, 1e-12)

	// Image size tier and UsageUnits flow into CalculateCost.
	imageRules := []ProviderStatsPricingRule{{
		GroupIDs: []int64{10},
		Pricing: []ModelPricingEntry{{
			Models:      []string{"img-pro"},
			BillingMode: BillingModeImage,
			Intervals:   []PricingInterval{{TierLabel: "4K", PerRequestPrice: contractFloat(0.2)}},
		}},
	}}
	imgCost, imgMode := ResolveProviderStatsOverrideWithMode(ProviderStatsInput{
		Rules:      imageRules,
		GroupID:    10,
		Models:     []string{"img-pro"},
		SizeTier:   "4K",
		UsageUnits: 3,
	})
	require.Equal(t, BillingModeImage, imgMode)
	require.NotNil(t, imgCost)
	require.InDelta(t, 0.6, *imgCost, 1e-12)
}

// contractFloat returns separately allocated storage for the supplied test-card
// amount.
func contractFloat(v float64) *float64 { return &v }
