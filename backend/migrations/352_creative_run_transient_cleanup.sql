-- Persist submitted source image count and transient cleanup completion time on
-- creative_runs so terminal cleanup deletes exact Redis keys without blocking
-- KEYS scans and advances past already-cleaned rows beyond the batch limit.
--
-- Compatibility window: pre-upgrade rows default input_count to 0 and rely on
-- Redis TTL expiration for any remaining input keys; existing terminal rows
-- start with transient_cleaned_at NULL and are marked once cleaned.
ALTER TABLE creative_runs
    ADD COLUMN IF NOT EXISTS input_count INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS transient_cleaned_at TIMESTAMPTZ NULL;

CREATE INDEX IF NOT EXISTS creative_runs_transient_cleanup_idx
    ON creative_runs (completed_at, id)
    WHERE transient_cleaned_at IS NULL
      AND status IN ('succeeded', 'failed', 'cancelled', 'result_lost')
      AND completed_at IS NOT NULL;
