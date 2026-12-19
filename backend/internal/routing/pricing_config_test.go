package routing

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
)

// Copying separates editable group and model collections while stored activity
// flags distinguish active from disabled configurations. The cases exercise
// nil values, stored activity flags, and specific slice or map mutations.

// TestPricingConfigClone modifies a cloned group-ID element and a cloned
// model-name element. It checks retained scalar identity and verifies that
// those two source collections remain unchanged.
func TestPricingConfigClone(t *testing.T) {
	original := &PricingConfig{
		ID:       1,
		Name:     "test",
		GroupIDs: []int64{10, 20},
		ModelPricing: []pricing.ModelPricingEntry{
			{
				ID:         100,
				Models:     []string{"model-a"},
				InputPrice: new(float64(5e-6)),
			},
		},
	}

	cloned := original.Clone()
	require.NotNil(t, cloned)
	require.Equal(t, original.ID, cloned.ID)
	require.Equal(t, original.Name, cloned.Name)

	cloned.GroupIDs[0] = 999
	require.Equal(t, int64(10), original.GroupIDs[0])

	cloned.ModelPricing[0].Models[0] = "hacked"
	require.Equal(t, "model-a", original.ModelPricing[0].Models[0])
}

// TestPricingConfigClone_Nil invokes configuration copying through a nil
// receiver. It checks that the operation returns nil, allowing callers to
// forward an absent configuration safely.
func TestPricingConfigClone_Nil(t *testing.T) {
	var ch *PricingConfig
	require.Nil(t, ch.Clone())
}

// TestPricingConfigIsActive supplies active, disabled, and empty stored status
// strings. It checks that the predicate accepts the active literal and rejects
// the other supplied values.
func TestPricingConfigIsActive(t *testing.T) {
	tests := []struct {
		name   string // subtest display name
		status string // stored configuration activity status
		want   bool   // expected operation result
	}{
		{"active", "active", true},
		{"disabled", "disabled", false},
		{"empty", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ch := &PricingConfig{Status: tt.status}
			require.Equal(t, tt.want, ch.IsActive())
		})
	}
}

// TestPricingConfigClone_EdgeCases checks nil mappings, nil price collections,
// and one cloned model map. It verifies that nil remains nil and a copied
// mapping mutation leaves its source target unchanged.
func TestPricingConfigClone_EdgeCases(t *testing.T) {
	t.Run("nil model mapping", func(t *testing.T) {
		original := &accessview.GroupRoutingPolicy{ModelMapping: nil}
		cloned := original.Clone()
		require.Nil(t, cloned.ModelMapping)
	})

	t.Run("nil model pricing", func(t *testing.T) {
		original := &PricingConfig{ID: 1, ModelPricing: nil}
		cloned := original.Clone()
		require.Nil(t, cloned.ModelPricing)
	})

	t.Run("deep copy model mapping", func(t *testing.T) {
		original := &accessview.GroupRoutingPolicy{
			ModelMapping: map[string]string{"gpt-4": "gpt-4-turbo"},
		}
		cloned := original.Clone()

		cloned.ModelMapping["gpt-4"] = "hacked"

		require.Equal(t, "gpt-4-turbo", original.ModelMapping["gpt-4"])
	})
}
