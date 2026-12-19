package app

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	billingpricing "github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// creative_public_test.go verifies that Creative Studio token quote and
// reservation helpers reuse billing.Calculator so configured time pricing,
// context tiers, and reasoning-effort multipliers apply consistently.

type staticCreativePriceCatalog struct {
	models map[string]*billingpricing.CatalogModelPricing
}

type staticCreativePricingRepo struct {
	routing.PricingConfigRepository
	cards []billingpricing.ModelPricingEntry
}

func (c staticCreativePriceCatalog) GetModelPricing(model string) *billingpricing.CatalogModelPricing {
	return c.models[model]
}

func (staticCreativePriceCatalog) ForceUpdate() error { return nil }

func (r staticCreativePricingRepo) ListAll(context.Context) ([]routing.PricingConfig, error) {
	return []routing.PricingConfig{{
		ID: 1, Name: "default", Status: "active", GroupIDs: []int64{1},
		ModelPricing: r.cards,
	}}, nil
}

func (staticCreativePricingRepo) GetGroupPlatforms(context.Context, []int64) (map[int64]string, error) {
	return map[int64]string{1: capability.PlatformOpenAI}, nil
}

// TestResolveCreativeModelPricingReusesCalculatorModifiers checks that
// resolveCreativeModelPricingAt and resolveCreativeTokenBaseCostAt honor
// TimePricing periods and MaxReasoningEffortMultiplier via billing.Calculator.
func TestResolveCreativeModelPricingReusesCalculatorModifiers(t *testing.T) {
	inRate := 10e-6
	outRate := 20e-6
	maxEffort := 2.0
	at := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	offPeak := time.Date(2026, 6, 15, 22, 0, 0, 0, time.UTC)

	catalog := staticCreativePriceCatalog{models: map[string]*billingpricing.CatalogModelPricing{}}
	calc := billing.NewCalculator(catalog, billing.CalculatorOptions{
		Now:          func() time.Time { return at },
		LoadLocation: time.LoadLocation,
	})
	cards := []billingpricing.ModelPricingEntry{{
		Models:                       []string{"token-img"},
		BillingMode:                  billingpricing.BillingModeToken,
		InputPrice:                   &inRate,
		OutputPrice:                  &outRate,
		MaxReasoningEffortMultiplier: &maxEffort,
		TimePricing: &billingpricing.TimePricingConfig{
			Timezone: "UTC",
			Periods: []billingpricing.TimePricingPeriod{{
				StartTime:  "08:00",
				EndTime:    "12:00",
				Multiplier: 1.5,
			}},
		},
	}}
	cfgSvc := routing.NewPricingConfigService(staticCreativePricingRepo{cards: cards}, nil, routing.PricingConfigOptions{
		Now:          func() time.Time { return at },
		LoadLocation: time.LoadLocation,
	})
	resolver := billing.NewPriceResolver(cfgSvc, calc, nil, nil)
	group := &creative.GroupView{ID: 1}

	quotePeak, ok := resolveCreativeModelPricingAt(context.Background(), resolver, calc, group, "token-img", nil, at)
	require.True(t, ok)
	require.Equal(t, string(billingpricing.BillingModeToken), quotePeak.Mode)
	require.InDelta(t, 15e-6, quotePeak.TokenRates.InputPerToken, 1e-12)
	require.InDelta(t, 30e-6, quotePeak.TokenRates.OutputPerToken, 1e-12)

	quoteOff, ok := resolveCreativeModelPricingAt(context.Background(), resolver, calc, group, "token-img", nil, offPeak)
	require.True(t, ok)
	require.InDelta(t, 10e-6, quoteOff.TokenRates.InputPerToken, 1e-12)

	// Reservation estimator also applies MaxReasoningEffortMultiplier on "max".
	usage := image.TokenUsage{InputTokens: 100, OutputTokens: 100}
	baseStd, ok := resolveCreativeTokenBaseCostAt(context.Background(), calc, resolver, 1, "token-img", "", "", usage, 1, offPeak)
	require.True(t, ok)
	baseMax, ok := resolveCreativeTokenBaseCostAt(context.Background(), calc, resolver, 1, "token-img", "", "max", usage, 1, offPeak)
	require.True(t, ok)
	require.InDelta(t, baseStd*2.0, baseMax, 1e-12)
}
