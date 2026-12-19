package billing

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// provider_stats_test.go checks calculator-level provider-stats cost helpers
// for free versus unpriced catalog entries.

type providerStatsCatalogStub struct {
	entry *pricing.CatalogModelPricing
}

func (s providerStatsCatalogStub) GetModelPricing(_ string) *pricing.CatalogModelPricing {
	return s.entry
}

func (s providerStatsCatalogStub) ForceUpdate() error {
	return nil
}

// TestModelFileStatsCost_DistinguishesFreeCatalogFromUnpriced verifies that an
// explicitly priced free catalog model returns &0 for positive token usage so
// callers do not fall back to the user charge, while empty usage and unpriced
// entries still return nil.
func TestModelFileStatsCost_DistinguishesFreeCatalogFromUnpriced(t *testing.T) {
	freeCalc := NewCalculator(providerStatsCatalogStub{
		entry: &pricing.CatalogModelPricing{
			Source: "models.dev",
		},
	}, CalculatorOptions{})

	require.Nil(t, freeCalc.ModelFileStatsCost("free-model", UsageTokens{}, "", ""))

	gotFree := freeCalc.ModelFileStatsCost("free-model", UsageTokens{InputTokens: 100}, "", "")
	require.NotNil(t, gotFree)
	require.Zero(t, *gotFree)

	unpricedCalc := NewCalculator(providerStatsCatalogStub{
		entry: &pricing.CatalogModelPricing{
			Source: string(pricing.PricingSourceUnpriced),
		},
	}, CalculatorOptions{})
	require.Nil(t, unpricedCalc.ModelFileStatsCost("unpriced-model", UsageTokens{InputTokens: 100}, "", ""))
}
