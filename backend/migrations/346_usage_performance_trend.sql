-- Existing usage and cost totals remain readable throughout background backfill.
-- Only hours inside the separate performance coverage have known timing counts.
ALTER TABLE usage_analytics_hourly
    ADD COLUMN IF NOT EXISTS ttft_sum_ms BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS ttft_sample_count BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS tps_sum NUMERIC(30, 1) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS tps_sample_count BIGINT NOT NULL DEFAULT 0;

ALTER TABLE usage_analytics_aggregation_state
    ADD COLUMN IF NOT EXISTS performance_coverage_start TIMESTAMPTZ;
