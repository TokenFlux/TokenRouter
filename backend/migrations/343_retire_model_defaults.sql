-- Preserve plans and history for administrators to select a model before resuming.
UPDATE scheduled_test_plans AS plan
SET enabled = FALSE, next_run_at = NULL, updated_at = NOW()
FROM providers AS p
WHERE p.id = plan.provider_id AND plan.enabled
  AND COALESCE(plan.model_id, '') ~ '^[[:space:]]*$'
  AND NOT COALESCE((
    p.platform = 'deepseek'
    AND jsonb_typeof(p.credentials->'upstream_protocols') = 'array'
    AND (p.credentials->'upstream_protocols') ?| ARRAY['deepseek_search','deepseek_fetch','deepseek_ocr','deepseek_tts','deepseek_asr']
    AND NOT (p.credentials->'upstream_protocols') ?| ARRAY['openai_chat_completions','openai_responses','anthropic_messages']
  ), FALSE);

DELETE FROM settings WHERE key IN (
    'enable_model_fallback', 'fallback_model_anthropic', 'fallback_model_openai',
    'fallback_model_gemini', 'fallback_model_antigravity'
);
