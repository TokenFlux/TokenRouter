-- Rename only the four supported settings. Existing destination values win.
-- Deploy the admin client and server together after draining old requests.
WITH renamed(old_key, new_key) AS (VALUES
    ('chat_cost_guard_enabled', 'api_cost_guard_enabled'),
    ('chat_cost_guard_max_request_cost', 'api_cost_guard_max_request_cost'),
    ('chat_cost_guard_overdraft_tolerance', 'api_cost_guard_overdraft_tolerance'),
    ('chat_cost_guard_estimate_multiplier', 'api_cost_guard_estimate_multiplier')
), moved AS (
    DELETE FROM settings s USING renamed r
    WHERE s.key = r.old_key
    RETURNING r.new_key, s.value, s.updated_at
)
INSERT INTO settings(key, value, updated_at)
SELECT new_key, value, updated_at FROM moved
ON CONFLICT (key) DO NOTHING;
