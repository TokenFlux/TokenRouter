-- Add skip_sla field to error_passthrough_rules table.
-- When true (and skip_monitoring is false), matched errors remain recorded in
-- ops_error_logs with is_business_limited=true so they are excluded from SLA.
ALTER TABLE error_passthrough_rules
ADD COLUMN IF NOT EXISTS skip_sla BOOLEAN NOT NULL DEFAULT false;
