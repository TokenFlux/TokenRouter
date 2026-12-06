-- 为分组增加 OpenAI 加速档位白名单与禁用档位处理动作。
-- 默认仅开放 priority（Fast）并在命中禁用档位时自动降级为 Fast；
-- 仅在首次创建列时为既有 force_ultrafast 分组补齐 ultrafast，重复运行不覆盖人工配置。
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = current_schema()
          AND table_name = 'groups'
          AND column_name = 'openai_fast_allowed_tiers'
    ) THEN
        ALTER TABLE groups
            ADD COLUMN openai_fast_allowed_tiers JSONB NOT NULL DEFAULT '["priority"]'::jsonb;
        UPDATE groups
            SET openai_fast_allowed_tiers = '["priority","ultrafast"]'::jsonb
            WHERE openai_fast_policy = 'force_ultrafast';
    END IF;
END $$;

ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS openai_fast_disallowed_action VARCHAR(20) NOT NULL DEFAULT 'downgrade';

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'groups_openai_fast_disallowed_action_check'
    ) THEN
        ALTER TABLE groups
            ADD CONSTRAINT groups_openai_fast_disallowed_action_check
            CHECK (openai_fast_disallowed_action IN ('block', 'downgrade', 'filter'));
    END IF;
END $$;

COMMENT ON COLUMN groups.openai_fast_allowed_tiers IS
    '分组允许的 OpenAI 加速档位集合（priority / ultrafast），默认仅允许 priority，不影响 flex 与普通档位';
COMMENT ON COLUMN groups.openai_fast_disallowed_action IS
    '命中分组禁用加速档位时的处理方式：downgrade 降级为 Fast 或回退普通（默认），block 拒绝请求，filter 移除档位回退普通';
