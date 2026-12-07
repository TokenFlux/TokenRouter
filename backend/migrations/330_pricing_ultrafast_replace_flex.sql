-- Replace flex_multiplier with ultrafast_multiplier on pricing_config_model_pricing.
ALTER TABLE pricing_config_model_pricing
    DROP CONSTRAINT IF EXISTS channel_model_pricing_flex_multiplier_positive,
    DROP CONSTRAINT IF EXISTS pricing_config_model_pricing_flex_multiplier_positive,
    DROP COLUMN IF EXISTS flex_multiplier,
    ADD COLUMN IF NOT EXISTS ultrafast_multiplier NUMERIC(20,8);

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'pricing_config_model_pricing_ultrafast_multiplier_positive'
          AND conrelid = 'pricing_config_model_pricing'::regclass
    ) THEN
        ALTER TABLE pricing_config_model_pricing
            ADD CONSTRAINT pricing_config_model_pricing_ultrafast_multiplier_positive
            CHECK (ultrafast_multiplier IS NULL OR ultrafast_multiplier > 0);
    END IF;
END $$;

COMMENT ON COLUMN pricing_config_model_pricing.ultrafast_multiplier IS
    'Ultrafast service-tier price multiplier relative to standard pricing; NULL inherits default pricing';
