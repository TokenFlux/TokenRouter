-- Retire the global credential without rewriting historical audit events.
DELETE FROM settings WHERE key = 'admin_api_key';

-- Only changed grants get a new version, invalidating their pending approvals.
WITH retired AS (
    SELECT ARRAY[
        'settings.admin_api_key.list',
        'settings.admin_api_key.delete',
        'settings.admin_api_key.regenerate.create'
    ] AS ids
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
