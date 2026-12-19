//go:build integration

package migrations_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
	"github.com/TokenFlux/TokenRouter/migrations"
)

// payment_currency_exchange_rates_integration_test.go verifies migrations 323
// and 325 across clean databases, legacy SUBSCRIPTION_USD_TO_CNY_RATE
// installations, direct CNY sites without legacy conversion, legacy 17-digit
// DECIMAL(20,2) order rows, and v0.8.2 DECIMAL(20,4) checksum compatibility.
//
// Replaying 323_payment_currency_exchange_rates.sql must seed
// PAYMENT_BASE_CURRENCY as CNY, migrate positive legacy USD rates into
// PAYMENT_EXCHANGE_RATES while backfilling unlabeled subscription plans to USD,
// leave explicitly labeled plans and rollback settings untouched, preserve
// legacy 18-integer-digit monetary values when widening to DECIMAL(22,4), and
// allow databases already carrying the v0.8.2 checksum to converge via
// 325_widen_payment_monetary_precision.sql.

// TestPaymentCurrencyExchangeRatesMigration applies the full migration chain
// and replays 323_payment_currency_exchange_rates.sql against disabled,
// non-CNY, enabled legacy subscription rate, 17-digit DECIMAL(20,2) order, and
// v0.8.2 DECIMAL(20,4) checksum-compatibility states in PostgreSQL. It verifies
// that legacy order rows widen without overflow and that v0.8.2 databases
// converge to DECIMAL(22,4) through migration 325.
func TestPaymentCurrencyExchangeRatesMigration(t *testing.T) {
	ctx := context.Background()
	pg, err := tcpostgres.Run(
		ctx,
		postgrescontainer.DefaultImage,
		tcpostgres.WithDatabase("payment_fx"),
		tcpostgres.WithUsername("postgres"),
		tcpostgres.WithPassword("postgres"),
		tcpostgres.BasicWaitStrategies(),
	)
	// Run may return a container alongside a startup error. Register cleanup
	// before checking the error, and give termination its own deadline so test
	// cancellation still allows Docker to remove the partially started instance.
	if pg != nil {
		t.Cleanup(func() {
			cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancelCleanup()
			if err := pg.Terminate(cleanupCtx); err != nil {
				t.Errorf("terminate PostgreSQL container: %v", err)
			}
		})
	}
	require.NoError(t, err)

	dsn, err := pg.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	// Cleanup runs in reverse registration order, so close the SQL pool before
	// terminating the PostgreSQL container that supplies this fixture's connections.
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	require.NoError(t, postgres.ApplyMigrations(ctx, db, migrations.FS))
	require.NoError(t, postgres.ApplyMigrations(ctx, db, migrations.FS))

	script, err := migrations.FS.ReadFile("323_payment_currency_exchange_rates.sql")
	require.NoError(t, err)

	var baseCurrency string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'PAYMENT_BASE_CURRENCY'`).Scan(&baseCurrency))
	require.Equal(t, "CNY", baseCurrency)

	// Case 1: Disabled legacy rate leaves unlabeled CNY plans blank and creates no exchange-rate row.
	var unlabeledID, labeledID int64
	require.NoError(t, db.QueryRowContext(ctx, `
		INSERT INTO subscription_plans (name, description, price, currency, validity_days, validity_unit, features, for_sale, sort_order, created_at, updated_at)
		VALUES ('Starter CNY', 'desc', 99, '', 30, 'day', '[]', true, 1, NOW(), NOW())
		RETURNING id
	`).Scan(&unlabeledID))
	require.NoError(t, db.QueryRowContext(ctx, `
		INSERT INTO subscription_plans (name, description, price, currency, validity_days, validity_unit, features, for_sale, sort_order, created_at, updated_at)
		VALUES ('Explicit CNY', 'desc', 199, 'CNY', 30, 'day', '[]', true, 2, NOW(), NOW())
		RETURNING id
	`).Scan(&labeledID))
	_, err = db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('SUBSCRIPTION_USD_TO_CNY_RATE', '0') ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(script))
	require.NoError(t, err)

	var gotCurrency string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT currency FROM subscription_plans WHERE id = $1`, unlabeledID).Scan(&gotCurrency))
	require.Equal(t, "", gotCurrency)
	var fxCount int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key = 'PAYMENT_EXCHANGE_RATES'`).Scan(&fxCount))
	require.Zero(t, fxCount)

	// Case 2: Non-CNY base currency ignores legacy CNY-specific subscription rate.
	_, err = db.ExecContext(ctx, `UPDATE settings SET value = 'USD' WHERE key = 'PAYMENT_BASE_CURRENCY'`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE settings SET value = '+7.25e0' WHERE key = 'SUBSCRIPTION_USD_TO_CNY_RATE'`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(script))
	require.NoError(t, err)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT currency FROM subscription_plans WHERE id = $1`, unlabeledID).Scan(&gotCurrency))
	require.Equal(t, "", gotCurrency)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key = 'PAYMENT_EXCHANGE_RATES'`).Scan(&fxCount))
	require.Zero(t, fxCount)

	// Case 3: Positive legacy rate (including leading + and exponent) on CNY base backfills unlabeled plans to USD, writes PAYMENT_EXCHANGE_RATES, and retains rollback setting.
	_, err = db.ExecContext(ctx, `UPDATE settings SET value = 'CNY' WHERE key = 'PAYMENT_BASE_CURRENCY'`)
	require.NoError(t, err)
	for range 2 {
		_, err = db.ExecContext(ctx, string(script))
		require.NoError(t, err)
	}

	require.NoError(t, db.QueryRowContext(ctx, `SELECT currency FROM subscription_plans WHERE id = $1`, unlabeledID).Scan(&gotCurrency))
	require.Equal(t, "USD", gotCurrency)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT currency FROM subscription_plans WHERE id = $1`, labeledID).Scan(&gotCurrency))
	require.Equal(t, "CNY", gotCurrency)

	var rawRates string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'PAYMENT_EXCHANGE_RATES'`).Scan(&rawRates))
	var parsedRates map[string]float64
	require.NoError(t, json.Unmarshal([]byte(rawRates), &parsedRates))
	require.Equal(t, map[string]float64{"USD": 7.25}, parsedRates)

	var legacyRetained string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'SUBSCRIPTION_USD_TO_CNY_RATE'`).Scan(&legacyRetained))
	require.Equal(t, "+7.25e0", legacyRetained)

	// Case 4: Widened DECIMAL(22,4) columns preserve exact three-decimal KWD amounts on plans and orders.
	var kwdPlanPrice float64
	require.NoError(t, db.QueryRowContext(ctx, `
		INSERT INTO subscription_plans (name, description, price, original_price, currency, validity_days, validity_unit, features, for_sale, sort_order, created_at, updated_at)
		VALUES ('KWD Plan', 'desc', 12.345, 15.675, 'KWD', 30, 'day', '[]', true, 3, NOW(), NOW())
		RETURNING price
	`).Scan(&kwdPlanPrice))
	require.InDelta(t, 12.345, kwdPlanPrice, 1e-9)

	var userID int64
	require.NoError(t, db.QueryRowContext(ctx, `
		INSERT INTO users (email, username, password_hash, role, status, balance, concurrency, created_at, updated_at)
		VALUES ('kwd@example.com', 'kwd', 'hash', 'user', 'active', 0, 5, NOW(), NOW())
		RETURNING id
	`).Scan(&userID))
	var kwdPayAmount float64
	require.NoError(t, db.QueryRowContext(ctx, `
		INSERT INTO payment_orders (user_id, user_email, user_name, amount, pay_amount, fee_rate, fee_fixed, fee_rate_amount, fee_amount, recharge_code, out_trade_no, payment_type, payment_trade_no, order_type, status, expires_at, created_at, updated_at)
		VALUES ($1, 'kwd@example.com', 'kwd', 100, 4.228, 0, 0.125, 0, 0.125, 'PAY-KWD-1', 'tr_20261202KWD00001', 'stripe', 'pi_kwd_1', 'balance', 'PENDING', NOW() + INTERVAL '30 minutes', NOW(), NOW())
		RETURNING pay_amount
	`, userID).Scan(&kwdPayAmount))
	require.InDelta(t, 4.228, kwdPayAmount, 1e-9)

	// Case 5: Legacy DECIMAL(20,2) rows holding 17-digit amounts (such as 8e16)
	// widen cleanly through 323 to DECIMAL(22,4) without numeric field overflow.
	_, err = db.ExecContext(ctx, `
		DELETE FROM payment_orders;
		DELETE FROM subscription_plans;
		ALTER TABLE payment_orders
			ALTER COLUMN amount TYPE DECIMAL(20,2),
			ALTER COLUMN pay_amount TYPE DECIMAL(20,2),
			ALTER COLUMN fee_fixed TYPE DECIMAL(20,2),
			ALTER COLUMN fee_rate_amount TYPE DECIMAL(20,2),
			ALTER COLUMN fee_amount TYPE DECIMAL(20,2),
			ALTER COLUMN refund_amount TYPE DECIMAL(20,2);
		ALTER TABLE subscription_plans
			ALTER COLUMN price TYPE DECIMAL(20,2),
			ALTER COLUMN original_price TYPE DECIMAL(20,2);
	`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
		INSERT INTO payment_orders (user_id, user_email, user_name, amount, pay_amount, fee_rate, fee_fixed, fee_rate_amount, fee_amount, recharge_code, out_trade_no, payment_type, payment_trade_no, order_type, status, expires_at, created_at, updated_at)
		VALUES ($1, 'kwd@example.com', 'kwd', 80000000000000000.00, 80000000000000000.00, 0, 0, 0, 0, 'PAY-LEGACY-BIG', 'tr_20261202LEGACY01', 'stripe', '', 'balance', 'FAILED', NOW() + INTERVAL '30 minutes', NOW(), NOW())
	`, userID)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(script))
	require.NoError(t, err)

	var legacyAmount string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT amount::text FROM payment_orders WHERE out_trade_no = 'tr_20261202LEGACY01'`).Scan(&legacyAmount))
	require.Equal(t, "80000000000000000.0000", legacyAmount)

	var precision, scale int
	require.NoError(t, db.QueryRowContext(ctx, `
		SELECT numeric_precision, numeric_scale
		FROM information_schema.columns
		WHERE table_schema = current_schema()
		  AND table_name = 'payment_orders'
		  AND column_name = 'pay_amount'
	`).Scan(&precision, &scale))
	require.Equal(t, 22, precision)
	require.Equal(t, 4, scale)

	// Case 6: An installation that already applied v0.8.2 migration 323 with its
	// historical checksum and DECIMAL(20,4) columns passes ApplyMigrations and
	// converges to DECIMAL(22,4) through migration 325.
	_, err = db.ExecContext(ctx, `
		DELETE FROM payment_orders;
		ALTER TABLE payment_orders
			ALTER COLUMN amount TYPE DECIMAL(20,4),
			ALTER COLUMN pay_amount TYPE DECIMAL(20,4),
			ALTER COLUMN fee_fixed TYPE DECIMAL(20,4),
			ALTER COLUMN fee_rate_amount TYPE DECIMAL(20,4),
			ALTER COLUMN fee_amount TYPE DECIMAL(20,4),
			ALTER COLUMN refund_amount TYPE DECIMAL(20,4);
		ALTER TABLE subscription_plans
			ALTER COLUMN price TYPE DECIMAL(20,4),
			ALTER COLUMN original_price TYPE DECIMAL(20,4);
		UPDATE schema_migrations
		SET checksum = 'e5b41525550131b704ce34b292fc946fb60f4ec238a777775051ab8b52af96ce'
		WHERE filename = '323_payment_currency_exchange_rates.sql';
		DELETE FROM schema_migrations
		WHERE filename = '325_widen_payment_monetary_precision.sql';
	`)
	require.NoError(t, err)
	require.NoError(t, postgres.ApplyMigrations(ctx, db, migrations.FS))

	for _, col := range []struct {
		table  string // PostgreSQL table owning the monetary column
		column string // Monetary column expected at DECIMAL(22,4)
	}{
		{"payment_orders", "amount"},
		{"payment_orders", "pay_amount"},
		{"payment_orders", "refund_amount"},
		{"subscription_plans", "price"},
		{"subscription_plans", "original_price"},
	} {
		require.NoError(t, db.QueryRowContext(ctx, `
			SELECT numeric_precision, numeric_scale
			FROM information_schema.columns
			WHERE table_schema = current_schema()
			  AND table_name = $1
			  AND column_name = $2
		`, col.table, col.column).Scan(&precision, &scale))
		require.Equal(t, 22, precision, "%s.%s precision", col.table, col.column)
		require.Equal(t, 4, scale, "%s.%s scale", col.table, col.column)
	}

	// Case 7: Monotonic widening preserves columns that operators already widened
	// beyond DECIMAL(22,4) and expands custom DECIMAL(22,2) columns to DECIMAL(24,4)
	// rather than shrinking integer digits.
	script325, err := migrations.FS.ReadFile("325_widen_payment_monetary_precision.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
		ALTER TABLE payment_orders
			ALTER COLUMN amount TYPE DECIMAL(24,4),
			ALTER COLUMN pay_amount TYPE DECIMAL(22,2),
			ALTER COLUMN fee_fixed TYPE DECIMAL(20,4);
	`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(script325))
	require.NoError(t, err)

	for _, want := range []struct {
		column    string // Monetary column on payment_orders
		precision int    // Expected monotonic numeric precision
		scale     int    // Expected monotonic numeric scale
	}{
		{"amount", 24, 4},
		{"pay_amount", 24, 4},
		{"fee_fixed", 22, 4},
	} {
		require.NoError(t, db.QueryRowContext(ctx, `
			SELECT numeric_precision, numeric_scale
			FROM information_schema.columns
			WHERE table_schema = current_schema()
			  AND table_name = 'payment_orders'
			  AND column_name = $1
		`, want.column).Scan(&precision, &scale))
		require.Equal(t, want.precision, precision, "payment_orders.%s precision", want.column)
		require.Equal(t, want.scale, scale, "payment_orders.%s scale", want.column)
	}
}
