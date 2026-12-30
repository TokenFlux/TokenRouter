-- check_model_mappings.sql lists model rules to review before upgrading.
-- Run with psql -X -v ON_ERROR_STOP=1 -f tools/check_model_mappings.sql.
-- Only configuration IDs and model patterns leave the query. A finding is a
-- review hint, not proof that a live request will select the affected rule.
BEGIN READ ONLY;

WITH tables(kind, owner_id, rules) AS (
    SELECT 'api_key', id, model_mapping FROM api_keys
    UNION ALL SELECT 'group', id, routing_policy->'model_mapping' FROM groups
    UNION ALL SELECT 'provider', id, credentials->'model_mapping' FROM providers
    UNION ALL SELECT 'compact', id, credentials->'compact_model_mapping' FROM providers
    UNION ALL SELECT 'effort', id, credentials->'effort_model_mapping' FROM providers
), pairs AS (
    SELECT kind, owner_id, item.key AS source, item.value AS target
    FROM tables CROSS JOIN LATERAL jsonb_each(
        CASE WHEN jsonb_typeof(rules) = 'object' THEN rules ELSE '{}' END
    ) AS item
), entries(kind, owner_id, scope, source, target, is_reference) AS (
    SELECT kind, owner_id, '', source, target #>> '{}', false
    FROM pairs WHERE kind <> 'effort'
    UNION ALL
    SELECT kind, owner_id, replace(replace(lower(trim(e.key)), '-', ''), '_', ''),
           source, e.value, false
    FROM pairs CROSS JOIN LATERAL jsonb_each_text(
        CASE WHEN jsonb_typeof(target) = 'object' THEN target ELSE '{}' END
    ) AS e WHERE kind = 'effort'
    UNION ALL
    SELECT 'price', pricing_config_id, '', m.value, nullif(trim(reference_model), ''), reference_model <> ''
    FROM pricing_config_model_pricing CROSS JOIN LATERAL jsonb_array_elements_text(models) AS m
    UNION ALL
    SELECT 'attribute', id, coalesce(rule->'match', '{}')::text, m.value,
           nullif(trim(rule->>'reference_model'), ''), coalesce(rule->>'reference_model','') <> ''
    FROM model_attribute_configs CROSS JOIN LATERAL jsonb_array_elements(rules) AS rule
         CROSS JOIN LATERAL jsonb_array_elements_text(rule->'models') AS m
), normalized AS (
    SELECT *, lower(trim(source)) AS pattern,
           count(*) OVER (PARTITION BY kind, owner_id, scope, lower(trim(source))) AS copies,
           count(*) OVER (PARTITION BY kind, owner_id) AS siblings
    FROM entries
), findings AS (
    SELECT kind, owner_id, source, 'duplicate_source' AS issue FROM normalized WHERE copies > 1
    UNION ALL
    SELECT kind, owner_id, source, 'expanded_wildcard' FROM normalized
    WHERE pattern LIKE '%*_%' OR (source LIKE '%* ' AND pattern LIKE '%*')
    UNION ALL
    SELECT kind, owner_id, source, 'invalid_rule' FROM normalized
    WHERE pattern = '' OR pattern LIKE '%*%*%' OR target LIKE '%*%'
       OR (kind NOT IN ('price','attribute') AND coalesce(trim(target),'') = '')
    UNION ALL
    SELECT kind, owner_id, source, 'review_attribute_priority' FROM normalized
    WHERE kind = 'attribute' AND siblings > 1 AND (pattern LIKE '%*%' OR scope <> '{}')
    UNION ALL
    SELECT DISTINCT a.kind, a.owner_id, a.source, 'reference_chain'
    FROM normalized a JOIN normalized b USING (kind, owner_id)
    CROSS JOIN LATERAL (VALUES (lower(a.target)),
        (regexp_replace(lower(a.target), '^(/+)?(.*publishers/google/)?models/', ''))) AS t(name)
    WHERE a.is_reference AND b.is_reference AND (
        t.name = b.pattern OR (b.pattern LIKE '%*%'
        AND length(t.name) >= length(b.pattern) - 1
        AND starts_with(t.name, split_part(b.pattern, '*', 1))
        AND right(t.name, length(split_part(b.pattern, '*', 2))) = split_part(b.pattern, '*', 2)))
)
SELECT DISTINCT kind, owner_id, source, issue FROM findings ORDER BY 1, 2, 3, 4;

COMMIT;
