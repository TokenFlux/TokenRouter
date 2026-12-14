-- Retain provider IDs for historical usage and billing. Record the former
-- memberships before detaching the rows so the scheduler can rebuild them.
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_attribute
        WHERE attrelid = 'providers'::regclass AND attname = 'parent_provider_id' AND NOT attisdropped
    ) THEN
        RETURN;
    END IF;

    INSERT INTO scheduler_outbox (event_type, provider_id, payload)
    SELECT 'provider_changed', p.id,
           jsonb_build_object('group_ids', COALESCE(
               jsonb_agg(pg.group_id ORDER BY pg.group_id) FILTER (WHERE pg.group_id IS NOT NULL), '[]'::jsonb
           ))
    FROM providers p
    LEFT JOIN provider_groups pg ON pg.provider_id = p.id
    WHERE p.parent_provider_id IS NOT NULL AND p.quota_dimension = 'spark'
    GROUP BY p.id;

    DELETE FROM provider_groups pg USING providers p
    WHERE pg.provider_id = p.id AND p.parent_provider_id IS NOT NULL AND p.quota_dimension = 'spark';

    -- Test results follow their plan through ON DELETE CASCADE.
    DELETE FROM scheduled_test_plans plan USING providers p
    WHERE plan.provider_id = p.id AND p.parent_provider_id IS NOT NULL AND p.quota_dimension = 'spark';

    UPDATE providers
    SET deleted_at = NOW(), updated_at = NOW(), schedulable = FALSE
    WHERE parent_provider_id IS NOT NULL AND quota_dimension = 'spark' AND deleted_at IS NULL;
END $$;

-- PostgreSQL drops the local foreign key, checks and indexes with the columns.
ALTER TABLE providers
    DROP COLUMN IF EXISTS parent_provider_id,
    DROP COLUMN IF EXISTS quota_dimension;
