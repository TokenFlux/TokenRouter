-- Validate the source-attribution CHECK constraint added NOT VALID in migration
-- 304 so PostgreSQL confirms (request_source = 'user') <=> (user_id IS NOT NULL)
-- across all historical rows. VALIDATE CONSTRAINT acquires only SHARE UPDATE
-- EXCLUSIVE, allowing concurrent reads and writes while letting global
-- peak-rate scans filter solely on user_id IS NOT NULL for index-only scans on
-- idx_usage_logs_ranking_cover.
ALTER TABLE usage_logs VALIDATE CONSTRAINT usage_logs_source_attribution_check;
