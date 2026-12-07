-- Dedicated low-cardinality hourly rollup for marketplace group-model runtime metrics.
-- Migration creates an empty table; background aggregation backfills historical hours.
CREATE TABLE IF NOT EXISTS usage_group_model_metrics_hourly (
    bucket_start TIMESTAMPTZ NOT NULL,
    group_id BIGINT NOT NULL,
    model VARCHAR(100) NOT NULL,
    sample_count BIGINT NOT NULL DEFAULT 0,
    input_tokens BIGINT NOT NULL DEFAULT 0,
    output_tokens BIGINT NOT NULL DEFAULT 0,
    cache_creation_tokens BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens BIGINT NOT NULL DEFAULT 0,
    ttft_sum_ms BIGINT NOT NULL DEFAULT 0,
    ttft_sample_count BIGINT NOT NULL DEFAULT 0,
    tps_sum DOUBLE PRECISION NOT NULL DEFAULT 0,
    tps_sample_count BIGINT NOT NULL DEFAULT 0,
    duration_sum_ms BIGINT NOT NULL DEFAULT 0,
    duration_sample_count BIGINT NOT NULL DEFAULT 0,
    computed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (bucket_start, group_id, model)
);

CREATE INDEX IF NOT EXISTS idx_usage_group_model_metrics_hourly_lookup
    ON usage_group_model_metrics_hourly (group_id, model, bucket_start);

COMMENT ON TABLE usage_group_model_metrics_hourly IS '分组模型运行指标小时预聚合，桶边界使用 UTC 时间';

ALTER TABLE usage_analytics_aggregation_state
    ADD COLUMN IF NOT EXISTS model_metrics_coverage_start TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS model_metrics_backfill_cursor TIMESTAMPTZ;
