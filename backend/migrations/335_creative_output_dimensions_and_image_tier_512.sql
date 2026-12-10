-- Persist observed pixel dimensions on creative outputs so settlement recovery
-- and usage logs retain actual output sizes after temporary Redis bytes expire.
-- Widen creative_runs.image_size to match usage_logs.image_input_size and allow
-- the 512 image billing tier in usage_logs_image_billing_size_check.
ALTER TABLE creative_runs
    ALTER COLUMN image_size TYPE VARCHAR(32);

ALTER TABLE creative_run_outputs
    ADD COLUMN IF NOT EXISTS width INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS height INTEGER NOT NULL DEFAULT 0;

COMMENT ON COLUMN creative_run_outputs.width IS
    'Decoded output image width in pixels; 0 when unknown or pre-upgrade';
COMMENT ON COLUMN creative_run_outputs.height IS
    'Decoded output image height in pixels; 0 when unknown or pre-upgrade';

ALTER TABLE usage_logs
    DROP CONSTRAINT IF EXISTS usage_logs_image_billing_size_check;

ALTER TABLE usage_logs
    ADD CONSTRAINT usage_logs_image_billing_size_check
    CHECK (
        image_count <= 0
        OR billing_mode = 'video'
        OR COALESCE(video_count, 0) > 0
        OR (
            image_size IS NOT NULL
            AND image_size IN ('512', '1K', '2K', '4K', 'mixed')
        )
    ) NOT VALID;
