-- Forward-only idempotent repair for historical migrations 019, 024, and 037.
-- The migration runner executes each SQL file verbatim without parsing Goose
-- markers, so those three files previously ran both their Up and Down sections
-- inside one transaction. Do not alter the original files or their checksums.

-- 1. Recreate ops_alert_silences and its lookup index from migration 037.
CREATE TABLE IF NOT EXISTS ops_alert_silences (
    id BIGSERIAL PRIMARY KEY,

    rule_id BIGINT NOT NULL,
    platform VARCHAR(64) NOT NULL,
    group_id BIGINT,
    region VARCHAR(64),

    until TIMESTAMPTZ NOT NULL,
    reason TEXT,

    created_by BIGINT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_ops_alert_silences_lookup
    ON ops_alert_silences (rule_id, platform, group_id, region, until);

-- 2. Idempotently finish migrating users.wechat into user_attribute_values from
-- migration 019 when the legacy column is still present. Already-migrated
-- databases without users.wechat are left untouched.
DO $$
DECLARE
    v_attr_id BIGINT;
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM information_schema.columns
        WHERE table_schema = 'public'
          AND table_name = 'users'
          AND column_name = 'wechat'
    ) THEN
        RETURN;
    END IF;

    SELECT id
    INTO v_attr_id
    FROM user_attribute_definitions
    WHERE key = 'wechat'
      AND deleted_at IS NULL
    ORDER BY id ASC
    LIMIT 1;

    IF v_attr_id IS NULL THEN
        SELECT id
        INTO v_attr_id
        FROM user_attribute_definitions
        WHERE key = 'wechat'
          AND deleted_at IS NOT NULL
        ORDER BY id ASC
        LIMIT 1;

        IF v_attr_id IS NOT NULL THEN
            UPDATE user_attribute_definitions
            SET deleted_at = NULL,
                updated_at = NOW()
            WHERE id = v_attr_id;
        ELSE
            INSERT INTO user_attribute_definitions (
                key,
                name,
                description,
                type,
                options,
                required,
                validation,
                placeholder,
                display_order,
                enabled,
                created_at,
                updated_at
            )
            VALUES (
                'wechat',
                '微信',
                '用户微信号',
                'text',
                '[]'::jsonb,
                false,
                '{}'::jsonb,
                '请输入微信号',
                0,
                true,
                NOW(),
                NOW()
            )
            RETURNING id INTO v_attr_id;
        END IF;
    END IF;

    -- Use dynamic SQL so planning this block does not require users.wechat on
    -- databases where the column was already removed.
    EXECUTE '
        INSERT INTO user_attribute_values (user_id, attribute_id, value, created_at, updated_at)
        SELECT u.id, $1, u.wechat, NOW(), NOW()
        FROM users u
        WHERE u.wechat IS NOT NULL
          AND u.wechat <> ''''
          AND u.deleted_at IS NULL
        ON CONFLICT (user_id, attribute_id) DO NOTHING
    ' USING v_attr_id;

    ALTER TABLE users DROP COLUMN IF EXISTS wechat;
END $$;

-- 3. Idempotently backfill missing tier_id values to LEGACY on Gemini Code
-- Assist / legacy OAuth providers (renamed from accounts in migration 282),
-- without overwriting any existing non-empty tier_id.
UPDATE providers
SET credentials = jsonb_set(
    credentials,
    '{tier_id}',
    '"LEGACY"',
    true
)
WHERE platform = 'gemini'
  AND type = 'oauth'
  AND jsonb_typeof(credentials) = 'object'
  AND NULLIF(BTRIM(credentials->>'tier_id'), '') IS NULL
  AND (
      credentials->>'oauth_type' = 'code_assist'
      OR (credentials->>'oauth_type' IS NULL AND credentials->>'project_id' IS NOT NULL)
  );
