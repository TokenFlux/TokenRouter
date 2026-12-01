-- Ensure installations that already applied the v0.8.2 DECIMAL(20,4) version
-- of migration 323 converge to at least DECIMAL(22,4) on payment_orders and
-- subscription_plans without narrowing columns that operators already widened.
DO $$
DECLARE
    alter_clauses TEXT;
BEGIN
    SELECT string_agg(
        format(
            'ALTER COLUMN %I TYPE DECIMAL(%s,%s)',
            column_name,
            GREATEST(numeric_precision + GREATEST(4 - numeric_scale, 0), 22),
            GREATEST(numeric_scale, 4)
        ),
        ', '
        ORDER BY ordinal_position
    )
    INTO alter_clauses
    FROM information_schema.columns
    WHERE table_schema = current_schema()
      AND table_name = 'payment_orders'
      AND column_name IN ('amount', 'pay_amount', 'fee_fixed', 'fee_rate_amount', 'fee_amount', 'refund_amount')
      AND (numeric_precision < 22 OR numeric_scale < 4);

    IF alter_clauses IS NOT NULL THEN
        EXECUTE 'ALTER TABLE payment_orders ' || alter_clauses;
    END IF;

    SELECT string_agg(
        format(
            'ALTER COLUMN %I TYPE DECIMAL(%s,%s)',
            column_name,
            GREATEST(numeric_precision + GREATEST(4 - numeric_scale, 0), 22),
            GREATEST(numeric_scale, 4)
        ),
        ', '
        ORDER BY ordinal_position
    )
    INTO alter_clauses
    FROM information_schema.columns
    WHERE table_schema = current_schema()
      AND table_name = 'subscription_plans'
      AND column_name IN ('price', 'original_price')
      AND (numeric_precision < 22 OR numeric_scale < 4);

    IF alter_clauses IS NOT NULL THEN
        EXECUTE 'ALTER TABLE subscription_plans ' || alter_clauses;
    END IF;
END $$;
