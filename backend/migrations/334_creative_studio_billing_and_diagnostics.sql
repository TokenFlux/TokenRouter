-- Add dual-mode creative billing snapshot columns and observed multimodal token counters.
-- Plaintext prompts and media bytes remain zero-retention in Redis and are never stored in creative_runs.
ALTER TABLE creative_runs
    ADD COLUMN IF NOT EXISTS pricing_mode VARCHAR(16) NOT NULL DEFAULT 'image',
    ADD COLUMN IF NOT EXISTS billing_model VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS upstream_model VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS service_tier VARCHAR(32) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS input_tokens INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS output_tokens INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS cache_read_tokens INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS image_input_tokens INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS image_output_tokens INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS image_cache_read_tokens INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS actual_base_amount_usd NUMERIC(20,10);

COMMENT ON COLUMN creative_runs.pricing_mode IS
    'Creative run billing mode selected at submission: image (default), per_request, or token';
COMMENT ON COLUMN creative_runs.billing_model IS
    'Resolved pricing card or catalog billing model identity captured at submission';
COMMENT ON COLUMN creative_runs.upstream_model IS
    'Actual upstream model identity recorded when provider execution succeeds';
COMMENT ON COLUMN creative_runs.service_tier IS
    'Observed or forwarded upstream service tier recorded with provider outcome';
COMMENT ON COLUMN creative_runs.actual_base_amount_usd IS
    'Persisted unmultiplied base USD amount computed before funds capture for idempotent crash recovery';
