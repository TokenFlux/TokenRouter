ALTER TABLE pricing_config_provider_stats_model_pricing
    ADD COLUMN IF NOT EXISTS time_pricing JSONB NULL;

COMMENT ON COLUMN pricing_config_provider_stats_model_pricing.time_pricing IS
    'Optional IANA timezone and recurring daily multiplier periods for provider stats token pricing';
