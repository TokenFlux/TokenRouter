-- Remove retired batch image protocol identifiers from persisted group policies and recompute the derived allow_image_generation mirror.
WITH cleaned_groups AS (
    SELECT
        g.id,
        COALESCE(
            (
                SELECT jsonb_agg(elem ORDER BY ord)
                FROM jsonb_array_elements_text(
                    CASE
                        WHEN jsonb_typeof(g.allowed_protocols) = 'array' THEN g.allowed_protocols
                        ELSE '[]'::jsonb
                    END
                ) WITH ORDINALITY AS t(elem, ord)
                WHERE elem <> 'image_batches'
            ),
            '[]'::jsonb
        ) AS next_allowed,
        CASE
            WHEN jsonb_typeof(g.protocol_fallbacks) = 'object' THEN g.protocol_fallbacks - 'image_batches'
            ELSE '{}'::jsonb
        END AS next_fallbacks
    FROM groups g
    WHERE (jsonb_typeof(g.allowed_protocols) = 'array' AND g.allowed_protocols ? 'image_batches')
       OR (jsonb_typeof(g.protocol_fallbacks) = 'object' AND g.protocol_fallbacks ? 'image_batches')
),
updated_groups AS (
    UPDATE groups g
    SET allowed_protocols = c.next_allowed,
        protocol_fallbacks = c.next_fallbacks,
        allow_image_generation = (c.next_allowed ?| ARRAY['openai_images_generations', 'openai_images_edits', 'gemini_generate_content']),
        updated_at = NOW()
    FROM cleaned_groups c
    WHERE g.id = c.id
    RETURNING g.id
)
INSERT INTO scheduler_outbox (event_type, group_id)
SELECT 'group_changed', id
FROM updated_groups;

-- Remove retired Gemini and Vertex batch upstream protocols from persisted providers and notify scheduler snapshots.
WITH updated_providers AS (
    UPDATE providers p
    SET credentials = jsonb_set(
            p.credentials,
            '{upstream_protocols}',
            COALESCE(
                (
                    SELECT jsonb_agg(elem ORDER BY ord)
                    FROM jsonb_array_elements_text(p.credentials->'upstream_protocols') WITH ORDINALITY AS t(elem, ord)
                    WHERE elem NOT IN ('gemini_batch_generate_content', 'vertex_batch_prediction')
                ),
                '[]'::jsonb
            )
        ),
        updated_at = NOW()
    WHERE jsonb_typeof(p.credentials->'upstream_protocols') = 'array'
      AND (p.credentials->'upstream_protocols') ?| ARRAY['gemini_batch_generate_content', 'vertex_batch_prediction']
    RETURNING p.id
)
INSERT INTO scheduler_outbox (event_type, provider_id)
SELECT 'provider_changed', id
FROM updated_providers;

DROP TABLE IF EXISTS batch_image_events;
DROP TABLE IF EXISTS batch_image_items;
DROP TABLE IF EXISTS batch_image_jobs;

ALTER TABLE groups
    DROP COLUMN IF EXISTS allow_batch_image_generation;

ALTER TABLE pricing_configs
    DROP COLUMN IF EXISTS batch_image_discount_multiplier,
    DROP COLUMN IF EXISTS batch_image_hold_multiplier;
