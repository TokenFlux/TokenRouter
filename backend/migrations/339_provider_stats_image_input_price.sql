-- 339_provider_stats_image_input_price.sql stores a separate rate for
-- uncached image input on provider cost cards. Existing rows keep NULL
-- and use the selected text input rate. Zero explicitly prices images
-- as free without changing the charge for text or cache reads.
ALTER TABLE pricing_config_provider_stats_model_pricing
    ADD COLUMN IF NOT EXISTS image_input_price NUMERIC(20, 12);

COMMENT ON COLUMN pricing_config_provider_stats_model_pricing.image_input_price IS
    'USD per uncached image input token. NULL inherits the text input rate. Zero is free.';
