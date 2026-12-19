-- Remove retired openai_live protocol identifier from persisted group policies and notify scheduler snapshots.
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
                WHERE elem <> 'openai_live'
            ),
            '[]'::jsonb
        ) AS next_allowed,
        CASE
            WHEN jsonb_typeof(g.protocol_fallbacks) = 'object' THEN g.protocol_fallbacks - 'openai_live'
            ELSE '{}'::jsonb
        END AS next_fallbacks
    FROM groups g
    WHERE (jsonb_typeof(g.allowed_protocols) = 'array' AND g.allowed_protocols ? 'openai_live')
       OR (jsonb_typeof(g.protocol_fallbacks) = 'object' AND g.protocol_fallbacks ? 'openai_live')
),
updated_groups AS (
    UPDATE groups g
    SET allowed_protocols = c.next_allowed,
        protocol_fallbacks = c.next_fallbacks,
        updated_at = NOW()
    FROM cleaned_groups c
    WHERE g.id = c.id
    RETURNING g.id
)
INSERT INTO scheduler_outbox (event_type, group_id)
SELECT 'group_changed', id
FROM updated_groups;

-- Remove retired openai_live upstream protocol from persisted providers and notify scheduler snapshots.
WITH updated_providers AS (
    UPDATE providers p
    SET credentials = jsonb_set(
            p.credentials,
            '{upstream_protocols}',
            COALESCE(
                (
                    SELECT jsonb_agg(elem ORDER BY ord)
                    FROM jsonb_array_elements_text(p.credentials->'upstream_protocols') WITH ORDINALITY AS t(elem, ord)
                    WHERE elem <> 'openai_live'
                ),
                '[]'::jsonb
            )
        ),
        updated_at = NOW()
    WHERE jsonb_typeof(p.credentials->'upstream_protocols') = 'array'
      AND (p.credentials->'upstream_protocols') ? 'openai_live'
    RETURNING p.id
)
INSERT INTO scheduler_outbox (event_type, provider_id)
SELECT 'provider_changed', id
FROM updated_providers;

-- Prune the retired groups.live_capability.list permission from MCP tokens and OAuth grants.
WITH retired AS (
    SELECT ARRAY['groups.live_capability.list'] AS ids
), prune_tokens AS (
    UPDATE mcp_access_tokens
    SET permissions = permissions - retired.ids, updated_at = clock_timestamp()
    FROM retired
    WHERE permissions ?| retired.ids
)
UPDATE mcp_oauth_grants
SET permissions = permissions - retired.ids, updated_at = clock_timestamp()
FROM retired
WHERE permissions ?| retired.ids;

ALTER TABLE groups
    DROP COLUMN IF EXISTS allow_live;
