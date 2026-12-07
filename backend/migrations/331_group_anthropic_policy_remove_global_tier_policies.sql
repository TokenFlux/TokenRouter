-- Add group-level Anthropic Fast Mode and 1M Context policies and remove obsolete global tier policy rows.
ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS anthropic_fast_policy VARCHAR(20) NOT NULL DEFAULT 'filter',
    ADD COLUMN IF NOT EXISTS anthropic_context_1m_policy VARCHAR(20) NOT NULL DEFAULT 'pass';

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'groups_anthropic_fast_policy_check'
          AND conrelid = 'groups'::regclass
    ) THEN
        ALTER TABLE groups
            ADD CONSTRAINT groups_anthropic_fast_policy_check
            CHECK (anthropic_fast_policy IN ('follow_request', 'force_fast', 'filter', 'block'));
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'groups_anthropic_context_1m_policy_check'
          AND conrelid = 'groups'::regclass
    ) THEN
        ALTER TABLE groups
            ADD CONSTRAINT groups_anthropic_context_1m_policy_check
            CHECK (anthropic_context_1m_policy IN ('pass', 'filter', 'block'));
    END IF;
END $$;

COMMENT ON COLUMN groups.openai_fast_allowed_tiers IS
    'Allowed OpenAI accelerated tiers (priority / ultrafast); defaults to priority only';
COMMENT ON COLUMN groups.openai_fast_disallowed_action IS
    'Action when an OpenAI request hits a disallowed accelerated tier: downgrade (default), block, or filter';
COMMENT ON COLUMN groups.anthropic_fast_policy IS
    'Group Anthropic Fast Mode policy: follow_request, force_fast, filter (default), or block';
COMMENT ON COLUMN groups.anthropic_context_1m_policy IS
    'Group Anthropic 1M Context beta policy: pass (default), filter, or block';

DELETE FROM settings
WHERE key IN ('openai_fast_policy_settings', 'beta_policy_settings');
