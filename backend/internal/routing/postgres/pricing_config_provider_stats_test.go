package postgres

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// pricing_config_provider_stats_test.go checks PostgreSQL serialization and
// decoding of provider-cost model cards. The mock column order follows the
// reader so a zero image input amount and a missing schedule can be checked
// independently of one another.

// providerStatsModelColumns fixes the mocked PostgreSQL SELECT column order
// scanned by batchLoadProviderStatsModelPricing in unit tests.
var providerStatsModelColumns = []string{
	"id", "rule_id", "models", "billing_mode", "price_multiplier",
	"input_price", "output_price", "cache_write_price", "cache_write_5m_price", "cache_write_1h_price",
	"cache_write_30m_price", "cache_write_12h_price", "cache_read_price", "image_input_price", "image_output_price",
	"per_request_price", "time_pricing", "created_at", "updated_at",
}

// TestProviderStatsModelPricingTimeRoundTrip reads a mocked provider-cost model
// row containing a daily schedule JSON payload. It verifies the selected column
// shape, zero image price, decoded schedule and follow-up interval lookup.
func TestProviderStatsModelPricingTimeRoundTrip(t *testing.T) {
	repo, mock := newConfigPricingTimeRepo(t)
	created := time.Date(2026, 8, 17, 0, 0, 0, 0, time.UTC)

	mock.ExpectQuery(`(?s)SELECT .*per_request_price, time_pricing, created_at, updated_at.*FROM pricing_config_provider_stats_model_pricing WHERE rule_id = ANY\(\$1\)`).
		WithArgs(sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows(providerStatsModelColumns).AddRow(
			int64(21), int64(5), `["claude-*"]`, pricing.BillingModeToken, nil,
			nil, nil, nil, nil, nil, nil, nil, nil, 0.0, nil, nil,
			`{"timezone":"Asia/Shanghai","weekdays_only":true,"periods":[{"start_time":"00:00","end_time":"08:00","multiplier":0.5}]}`,
			created, created,
		))
	mock.ExpectQuery(`SELECT id, pricing_id, min_tokens, max_tokens, tier_label`).
		WithArgs(sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	got, err := repo.batchLoadProviderStatsModelPricing(context.Background(), repo.db, []int64{5})
	require.NoError(t, err)
	require.Len(t, got[5], 1)
	require.Equal(t, new(0.0), got[5][0].ImageInputPrice)
	require.NotNil(t, got[5][0].TimePricing)
	require.Equal(t, "Asia/Shanghai", got[5][0].TimePricing.Timezone)
	require.True(t, got[5][0].TimePricing.WeekdaysOnly)
	require.Len(t, got[5][0].TimePricing.Periods, 1)
	require.Equal(t, 0.5, got[5][0].TimePricing.Periods[0].Multiplier)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestProviderStatsModelPricingInvalidTimeJSON returns a mocked provider-cost
// model row whose time_pricing column holds corrupt JSON. It checks that the
// batch reader fails cleanly without running the follow-up interval query.
func TestProviderStatsModelPricingInvalidTimeJSON(t *testing.T) {
	repo, mock := newConfigPricingTimeRepo(t)
	created := time.Date(2026, 8, 17, 0, 0, 0, 0, time.UTC)

	mock.ExpectQuery(`(?s)SELECT .*per_request_price, time_pricing, created_at, updated_at.*FROM pricing_config_provider_stats_model_pricing WHERE rule_id = ANY\(\$1\)`).
		WithArgs(sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows(providerStatsModelColumns).AddRow(
			int64(22), int64(5), `["claude-*"]`, pricing.BillingModeToken, nil,
			nil, nil, nil, nil, nil, nil, nil, nil, 0.0, nil, nil,
			`{"timezone":`,
			created, created,
		))

	got, err := repo.batchLoadProviderStatsModelPricing(context.Background(), repo.db, []int64{5})
	require.Error(t, err)
	require.Nil(t, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestProviderStatsModelPricingCreateWritesTimeJSON inserts a provider-cost
// model card with a populated daily schedule and a second card with no periods.
// It checks that schedules encode as JSON text and that explicit zero and
// absent image prices bind distinct values in their own column.
func TestProviderStatsModelPricingCreateWritesTimeJSON(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	mock.ExpectBegin()
	insertQuery := regexp.QuoteMeta(
		"INSERT INTO pricing_config_provider_stats_model_pricing ( " +
			"rule_id, models, billing_mode, price_multiplier, input_price, output_price, " +
			"cache_write_price, cache_write_5m_price, cache_write_1h_price, " +
			"cache_write_30m_price, cache_write_12h_price, cache_read_price, " +
			"image_input_price, image_output_price, per_request_price, time_pricing)",
	)
	mock.ExpectQuery(insertQuery).
		WithArgs(
			int64(9), []byte(`["claude-*"]`), pricing.BillingModeToken, nil,
			nil, nil, nil, nil, nil, nil, nil, nil, 0.0, nil, nil,
			`{"timezone":"Asia/Shanghai","weekdays_only":true,"periods":[{"start_time":"00:00","end_time":"08:00","multiplier":0.5}]}`,
		).
		WillReturnRows(sqlmock.NewRows([]string{"id", "created_at", "updated_at"}).AddRow(int64(31), time.Time{}, time.Time{}))
	mock.ExpectQuery(insertQuery).
		WithArgs(
			int64(9), []byte(`["gpt-5"]`), pricing.BillingModeToken, nil,
			nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		).
		WillReturnRows(sqlmock.NewRows([]string{"id", "created_at", "updated_at"}).AddRow(int64(32), time.Time{}, time.Time{}))
	mock.ExpectCommit()

	tx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	entryWithTime := &pricing.ModelPricingEntry{
		Models:          []string{"claude-*"},
		ImageInputPrice: new(0.0),
		TimePricing: &pricing.TimePricingConfig{
			Timezone:     "Asia/Shanghai",
			WeekdaysOnly: true,
			Periods:      []pricing.TimePricingPeriod{{StartTime: "00:00", EndTime: "08:00", Multiplier: 0.5}},
		},
	}
	require.NoError(t, createProviderStatsModelPricingTx(context.Background(), tx, 9, entryWithTime))
	require.Equal(t, int64(31), entryWithTime.ID)

	entryWithoutTime := &pricing.ModelPricingEntry{
		Models:      []string{"gpt-5"},
		TimePricing: &pricing.TimePricingConfig{Timezone: "UTC"},
	}
	require.NoError(t, createProviderStatsModelPricingTx(context.Background(), tx, 9, entryWithoutTime))
	require.Equal(t, int64(32), entryWithoutTime.ID)

	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}
