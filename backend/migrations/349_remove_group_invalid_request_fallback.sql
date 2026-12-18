-- Runtime text requests retain their admitted group throughout execution.
-- Dropping the column also removes its foreign key.
DROP INDEX IF EXISTS idx_groups_fallback_group_id_on_invalid_request;
ALTER TABLE groups DROP COLUMN IF EXISTS fallback_group_id_on_invalid_request;
