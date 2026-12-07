-- Add group-level Anthropic cache breakpoint and TTL policies and remove obsolete global and provider-level cache TTL overrides.
ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS anthropic_cache_breakpoint_policy VARCHAR(24) NOT NULL DEFAULT 'passthrough',
    ADD COLUMN IF NOT EXISTS anthropic_cache_breakpoint_mode VARCHAR(16) NOT NULL DEFAULT 'explicit',
    ADD COLUMN IF NOT EXISTS anthropic_cache_ttl_policy VARCHAR(20) NOT NULL DEFAULT 'follow_request';

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'groups_anthropic_cache_breakpoint_policy_check'
          AND conrelid = 'groups'::regclass
    ) THEN
        ALTER TABLE groups
            ADD CONSTRAINT groups_anthropic_cache_breakpoint_policy_check
            CHECK (anthropic_cache_breakpoint_policy IN ('passthrough', 'converted_only', 'inject_if_missing', 'rewrite'));
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'groups_anthropic_cache_breakpoint_mode_check'
          AND conrelid = 'groups'::regclass
    ) THEN
        ALTER TABLE groups
            ADD CONSTRAINT groups_anthropic_cache_breakpoint_mode_check
            CHECK (anthropic_cache_breakpoint_mode IN ('explicit', 'top_level'));
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'groups_anthropic_cache_ttl_policy_check'
          AND conrelid = 'groups'::regclass
    ) THEN
        ALTER TABLE groups
            ADD CONSTRAINT groups_anthropic_cache_ttl_policy_check
            CHECK (anthropic_cache_ttl_policy IN ('follow_request', '5m', '1h'));
    END IF;
END $$;

COMMENT ON COLUMN groups.anthropic_cache_breakpoint_policy IS
    'Group Anthropic prompt cache breakpoint policy: passthrough (default), converted_only, inject_if_missing, or rewrite';
COMMENT ON COLUMN groups.anthropic_cache_breakpoint_mode IS
    'Group Anthropic prompt cache breakpoint injection mode: explicit (default) or top_level';
COMMENT ON COLUMN groups.anthropic_cache_ttl_policy IS
    'Group Anthropic prompt cache TTL override policy: follow_request (default), 5m, or 1h';

DELETE FROM settings
WHERE key IN ('enable_anthropic_cache_ttl_1h_injection', 'rewrite_message_cache_control');

UPDATE providers
SET extra = extra - 'cache_ttl_override_enabled' - 'cache_ttl_override_target'
WHERE extra ?| ARRAY['cache_ttl_override_enabled', 'cache_ttl_override_target'];
