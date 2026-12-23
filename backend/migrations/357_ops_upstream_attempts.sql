-- Request outcomes and upstream attempts have independent retention and
-- admission. The shared ID sequence preserves existing detail/resolve URLs.
SET LOCAL lock_timeout = '5s';

ALTER TABLE ops_error_logs
    ADD COLUMN IF NOT EXISTS upstream_event_status_code INTEGER CHECK (upstream_event_status_code BETWEEN 400 AND 599),
    ADD COLUMN IF NOT EXISTS attempt_number INTEGER,
    ADD COLUMN IF NOT EXISTS stream_turn INTEGER,
    ADD COLUMN IF NOT EXISTS recovery_action VARCHAR(16),
    ADD COLUMN IF NOT EXISTS has_attempts BOOLEAN NOT NULL DEFAULT FALSE;

-- Use the same nullable projection for both readers. Attempt rows never store
-- request bodies or duplicate the response body. No parent is required.
CREATE TABLE IF NOT EXISTS ops_upstream_attempts (
    LIKE ops_error_logs INCLUDING DEFAULTS INCLUDING CONSTRAINTS,
    PRIMARY KEY (id),
    CHECK (attempt_number IS NOT NULL AND attempt_number > 0)
);

CREATE INDEX IF NOT EXISTS idx_ops_attempt_time ON ops_upstream_attempts (created_at, id);
CREATE INDEX IF NOT EXISTS idx_ops_attempt_request ON ops_upstream_attempts (request_id, attempt_number);
CREATE INDEX IF NOT EXISTS idx_ops_attempt_event ON ops_upstream_attempts (upstream_event_status_code, created_at, id)
    WHERE upstream_event_status_code IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_ops_attempt_provider ON ops_upstream_attempts (provider_id, created_at, id);

-- Ordinary request and SLA readers continue to use ops_error_logs alone.
CREATE OR REPLACE VIEW ops_error_observations AS
    SELECT * FROM ops_error_logs
    UNION ALL SELECT * FROM ops_upstream_attempts;

-- Each new switch is an actual recovery action, never an unsuccessful
-- proposal. Historical observations only have the bounded diagnostic array.
CREATE OR REPLACE VIEW ops_provider_switches AS
    SELECT created_at, platform, group_id, is_count_tokens
    FROM ops_upstream_attempts WHERE recovery_action = 'switch'
    UNION ALL
    SELECT created_at, platform, group_id, is_count_tokens
    FROM ops_error_logs
    CROSS JOIN LATERAL jsonb_array_elements(COALESCE(NULLIF(upstream_errors, 'null'::jsonb), '[]'::jsonb)) AS ev
    WHERE NOT has_attempts AND split_part(ev->>'kind', ':', 1) IN ('failover', 'retry_exhausted_failover', 'failover_on_400');
