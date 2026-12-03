//go:build integration

package postgres

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
	"github.com/TokenFlux/TokenRouter/migrations"
)

// pricing_config_provider_stats_integration_test.go verifies provider-cost
// time-pricing migration and PostgreSQL round-trip persistence against a real
// database instance.

// TestProviderStatsTimePricingMigrationAndRoundTrip drops time_pricing on a
// migrated PostgreSQL database and runs migration 326 twice for idempotency.
// It then creates, reloads, lists, and updates provider-cost rules to verify
// explicit and time-pricing-only schedules survive every persistence path.
func TestProviderStatsTimePricingMigrationAndRoundTrip(t *testing.T) {
	db := postgrescontainer.New(t)
	ctx := t.Context()

	_, err := db.ExecContext(ctx, `ALTER TABLE pricing_config_provider_stats_model_pricing DROP COLUMN time_pricing`)
	require.NoError(t, err)

	migration, err := migrations.FS.ReadFile("326_provider_stats_model_time_pricing.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(migration))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(migration))
	require.NoError(t, err)

	store := NewPricingConfigStore(db)
	inputPrice := 0.000003
	config := &routing.PricingConfig{
		Name:   "provider-stats-time-pricing",
		Status: "active",
		ProviderStatsPricingRules: []routing.ProviderStatsPricingRule{
			{
				Name:        "Night Discount",
				GroupIDs:    []int64{},
				ProviderIDs: []int64{42},
				SortOrder:   0,
				Pricing: []routing.ModelPricingEntry{
					{
						Models:      []string{"claude-sonnet-4"},
						BillingMode: routing.BillingModeToken,
						InputPrice:  &inputPrice,
						TimePricing: &routing.TimePricingConfig{
							Timezone:     "Asia/Shanghai",
							WeekdaysOnly: true,
							Periods: []routing.TimePricingPeriod{
								{StartTime: "00:00", EndTime: "08:00", Multiplier: 0.5},
							},
						},
					},
					{
						Models:      []string{"claude-*"},
						BillingMode: routing.BillingModeToken,
						TimePricing: &routing.TimePricingConfig{
							Timezone: "UTC",
							Periods: []routing.TimePricingPeriod{
								{StartTime: "22:00", EndTime: "00:00", Multiplier: 0.8},
							},
						},
					},
				},
			},
		},
	}

	require.NoError(t, store.Create(ctx, config))
	loaded, err := store.GetByID(ctx, config.ID)
	require.NoError(t, err)
	require.Len(t, loaded.ProviderStatsPricingRules, 1)
	require.Len(t, loaded.ProviderStatsPricingRules[0].Pricing, 2)

	first := loaded.ProviderStatsPricingRules[0].Pricing[0]
	require.NotNil(t, first.TimePricing)
	require.Equal(t, "Asia/Shanghai", first.TimePricing.Timezone)
	require.True(t, first.TimePricing.WeekdaysOnly)
	require.Equal(t, 0.5, first.TimePricing.Periods[0].Multiplier)

	second := loaded.ProviderStatsPricingRules[0].Pricing[1]
	require.Nil(t, second.InputPrice)
	require.NotNil(t, second.TimePricing)
	require.Equal(t, "UTC", second.TimePricing.Timezone)
	require.Equal(t, 0.8, second.TimePricing.Periods[0].Multiplier)

	all, err := store.ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.NotNil(t, all[0].ProviderStatsPricingRules[0].Pricing[0].TimePricing)

	loaded.ProviderStatsPricingRules[0].Pricing[0].TimePricing = nil
	require.NoError(t, store.Update(ctx, loaded))
	updated, err := store.GetByID(ctx, config.ID)
	require.NoError(t, err)
	require.Nil(t, updated.ProviderStatsPricingRules[0].Pricing[0].TimePricing)
	require.NotNil(t, updated.ProviderStatsPricingRules[0].Pricing[1].TimePricing)
}
