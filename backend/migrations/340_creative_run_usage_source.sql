-- Store provenance with the outcome. Existing token counts alone cannot
-- establish whether a relay reported them or the worker estimated them.
ALTER TABLE creative_runs
    ADD COLUMN IF NOT EXISTS usage_source VARCHAR(16)
    CHECK (usage_source IN ('upstream', 'estimated'));
