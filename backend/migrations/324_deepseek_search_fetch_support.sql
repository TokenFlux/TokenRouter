-- Add DeepSeek Search/Fetch operation pricing and model server-side tool
-- billing toggle to shared pricing configurations, and backfill DeepSeek
-- API-key providers with native Search, Fetch, and Alpha Search protocols.
-- Existing groups retain their current allowed_protocols without widening
-- client access automatically.
ALTER TABLE pricing_configs
 ADD COLUMN IF NOT EXISTS deepseek_search_price_per_1k numeric(20,8),
 ADD COLUMN IF NOT EXISTS deepseek_fetch_price_per_1k numeric(20,8),
 ADD COLUMN IF NOT EXISTS deepseek_model_tool_billing_enabled boolean NOT NULL DEFAULT false;

UPDATE providers
SET credentials = jsonb_set(
  credentials,
  '{upstream_protocols}',
  (
    SELECT jsonb_agg(p)
    FROM (
      SELECT p
      FROM jsonb_array_elements_text(
        (credentials->'upstream_protocols') || '["openai_alpha_search","deepseek_search","deepseek_fetch"]'::jsonb
      ) WITH ORDINALITY AS t(p, ord)
      GROUP BY p
      ORDER BY MIN(ord)
    ) s
  )
)
WHERE platform = 'deepseek'
  AND type = 'apikey'
  AND deleted_at IS NULL
  AND jsonb_typeof(credentials->'upstream_protocols') = 'array'
  AND jsonb_array_length(credentials->'upstream_protocols') > 0;
