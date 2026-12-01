-- Widen payment order and subscription plan monetary columns from DECIMAL(20,2)
-- to DECIMAL(20,4) so three-decimal ISO currencies (such as KWD, BHD, JOD, OMR,
-- TND, IQD, and LYD) persist exact charges without two-decimal rounding drift.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM information_schema.columns
        WHERE table_schema = current_schema()
          AND table_name = 'payment_orders'
          AND column_name = 'pay_amount'
          AND numeric_scale < 4
    ) THEN
        ALTER TABLE payment_orders
            ALTER COLUMN amount TYPE DECIMAL(20,4),
            ALTER COLUMN pay_amount TYPE DECIMAL(20,4),
            ALTER COLUMN fee_fixed TYPE DECIMAL(20,4),
            ALTER COLUMN fee_rate_amount TYPE DECIMAL(20,4),
            ALTER COLUMN fee_amount TYPE DECIMAL(20,4),
            ALTER COLUMN refund_amount TYPE DECIMAL(20,4);
    END IF;

    IF EXISTS (
        SELECT 1
        FROM information_schema.columns
        WHERE table_schema = current_schema()
          AND table_name = 'subscription_plans'
          AND column_name = 'price'
          AND numeric_scale < 4
    ) THEN
        ALTER TABLE subscription_plans
            ALTER COLUMN price TYPE DECIMAL(20,4),
            ALTER COLUMN original_price TYPE DECIMAL(20,4);
    END IF;
END $$;

-- Initialize the payment pricing base currency and migrate positive legacy
-- SUBSCRIPTION_USD_TO_CNY_RATE values into the unified PAYMENT_EXCHANGE_RATES
-- table when CNY is the active base currency. Existing SUBSCRIPTION_USD_TO_CNY_RATE
-- rows remain untouched for the binary rollback window.
INSERT INTO settings (key, value, updated_at)
VALUES ('PAYMENT_BASE_CURRENCY', 'CNY', NOW())
ON CONFLICT (key) DO NOTHING;

WITH legacy_rate AS (
    SELECT BTRIM(value) AS raw_rate
    FROM settings
    WHERE key = 'SUBSCRIPTION_USD_TO_CNY_RATE'
      AND BTRIM(value) ~ '^\+?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]{1,4})?$'
      AND BTRIM(value)::numeric > 0
      AND COALESCE(
          (SELECT UPPER(BTRIM(value)) FROM settings WHERE key = 'PAYMENT_BASE_CURRENCY'),
          'CNY'
      ) = 'CNY'
),
backfill_plans AS (
    UPDATE subscription_plans
    SET currency = 'USD', updated_at = NOW()
    WHERE BTRIM(COALESCE(currency, '')) = ''
      AND EXISTS (SELECT 1 FROM legacy_rate)
      AND NOT EXISTS (SELECT 1 FROM settings WHERE key = 'PAYMENT_EXCHANGE_RATES')
)
INSERT INTO settings (key, value, updated_at)
SELECT
    'PAYMENT_EXCHANGE_RATES',
    jsonb_build_object('USD', raw_rate::numeric)::text,
    NOW()
FROM legacy_rate
ON CONFLICT (key) DO NOTHING;
