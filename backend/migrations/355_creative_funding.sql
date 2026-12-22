-- Drain all pending tasks before upgrade. Historical charges are immutable.
-- The receipt is committed with the debit, before usage logging and delivery.
ALTER TABLE creative_runs
    ADD COLUMN IF NOT EXISTS estimated_base_amount_usd DECIMAL(20,10) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS peak_multiplier DECIMAL(20,10) NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS dispatch_pending BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS funding_state VARCHAR(16) NOT NULL DEFAULT 'initial',
    ADD COLUMN IF NOT EXISTS funding_receipt JSONB,
    DROP COLUMN IF EXISTS plan_group_rate_multiplier_enabled;

CREATE INDEX IF NOT EXISTS creative_runs_funding_recovery_idx
    ON creative_runs (updated_at, id)
    WHERE status IN ('queued','provider_succeeded','settlement_pending','release_pending')
       OR (status = 'cancelled' AND provider_result_recorded_at IS NOT NULL AND actual_cost IS NULL);
