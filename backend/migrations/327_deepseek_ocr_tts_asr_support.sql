-- Add DeepSeek OCR, TTS, and ASR operation pricing to shared pricing
-- configurations, and backfill DeepSeek API-key providers that already enable
-- DeepSeek Search or Fetch with native OCR, TTS, and ASR protocols. Chat-only
-- third-party DeepSeek relays retain their existing protocol set, and existing
-- groups retain their current allowed_protocols without widening client access.
ALTER TABLE pricing_configs
 ADD COLUMN IF NOT EXISTS deepseek_ocr_price_per_1k_pages numeric(20,8),
 ADD COLUMN IF NOT EXISTS deepseek_tts_price_per_10k_chars numeric(20,8),
 ADD COLUMN IF NOT EXISTS deepseek_asr_price_per_hour numeric(20,8);

UPDATE providers
SET credentials = jsonb_set(
      credentials,
      '{upstream_protocols}',
      (
        SELECT jsonb_agg(p)
        FROM (
          SELECT p
          FROM jsonb_array_elements_text(
            (credentials->'upstream_protocols') || '["deepseek_ocr","deepseek_tts","deepseek_asr"]'::jsonb
          ) WITH ORDINALITY AS t(p, ord)
          GROUP BY p
          ORDER BY MIN(ord)
        ) s
      )
    ),
    updated_at = NOW()
WHERE platform = 'deepseek'
  AND type = 'apikey'
  AND deleted_at IS NULL
  AND jsonb_typeof(credentials->'upstream_protocols') = 'array'
  AND (
    (credentials->'upstream_protocols') ? 'deepseek_search'
    OR (credentials->'upstream_protocols') ? 'deepseek_fetch'
  )
  AND NOT (
    (credentials->'upstream_protocols') ?& ARRAY['deepseek_ocr', 'deepseek_tts', 'deepseek_asr']
  );
