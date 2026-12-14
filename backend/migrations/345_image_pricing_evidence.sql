-- Historical operations lack reliable per-image observations.
ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS image_pricing JSONB;
ALTER TABLE creative_runs ADD COLUMN IF NOT EXISTS image_pricing JSONB;
