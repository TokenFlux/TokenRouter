-- Repair only runs that have no unresolved provider call. Keep the older
-- funding recovery index for queued, settlement and release obligations.
CREATE INDEX IF NOT EXISTS creative_runs_safe_retry_idx
    ON creative_runs (updated_at, id)
    WHERE status = 'running' AND NOT dispatch_pending AND provider_result_recorded_at IS NULL;

CREATE INDEX IF NOT EXISTS creative_runs_reserved_user_idx
    ON creative_runs (user_id)
    WHERE funding_state = 'reserved';

-- The billing reader needs only the payer and original subscription shares.
-- This projection has no separate lifecycle or duplicated ledger writes.
CREATE OR REPLACE VIEW billing_reserved_subscription_holds AS
    SELECT user_id, subscription_hold_allocations AS allocations
      FROM creative_runs
     WHERE funding_state = 'reserved'
       AND subscription_hold_allocations <> '[]'::jsonb;
