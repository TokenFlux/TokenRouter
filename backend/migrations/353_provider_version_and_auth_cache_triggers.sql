-- 353_provider_version_and_auth_cache_triggers.sql adds a monotonic optimistic
-- concurrency version column to providers and brings the durable authentication
-- cache invalidation triggers in line with the current APIKeyAuthSnapshot schema.
--
-- Compatibility window: existing provider rows start at version 1 (older
-- binaries ignore the new column because PostgreSQL supplies DEFAULT 1 on
-- insert). Updated trigger functions and new join-table triggers are strictly
-- additive/forward-idempotent and never store plaintext API keys in
-- auth_cache_invalidation_outbox.

-- ---------------------------------------------------------------------------
-- PR-04: monotonic optimistic-concurrency version on providers
-- ---------------------------------------------------------------------------

ALTER TABLE providers
    ADD COLUMN IF NOT EXISTS version BIGINT NOT NULL DEFAULT 1;

COMMENT ON COLUMN providers.version IS
    'Monotonically incremented row version for conditional provider state and configuration updates.';

-- ---------------------------------------------------------------------------
-- PR-03: complete auth-cache invalidation outbox triggers (incl. composite keys)
-- ---------------------------------------------------------------------------

CREATE OR REPLACE FUNCTION enqueue_user_keys_auth_cache_invalidation(target_user_id BIGINT)
RETURNS VOID
LANGUAGE plpgsql
AS $$
BEGIN
    IF target_user_id IS NULL THEN
        RETURN;
    END IF;
    INSERT INTO auth_cache_invalidation_outbox (cache_key)
    SELECT encode(sha256(convert_to(k.key, 'UTF8')), 'hex')
    FROM api_keys AS k
    WHERE k.user_id = target_user_id
      AND k.deleted_at IS NULL
      AND k.key <> '';
END;
$$;

CREATE OR REPLACE FUNCTION enqueue_group_keys_auth_cache_invalidation(target_group_id BIGINT)
RETURNS VOID
LANGUAGE plpgsql
AS $$
BEGIN
    IF target_group_id IS NULL THEN
        RETURN;
    END IF;
    INSERT INTO auth_cache_invalidation_outbox (cache_key)
    SELECT encode(sha256(convert_to(k.key, 'UTF8')), 'hex')
    FROM (
        SELECT k.key
        FROM api_keys AS k
        WHERE k.group_id = target_group_id
          AND k.deleted_at IS NULL
          AND k.key <> ''
        UNION
        SELECT k.key
        FROM api_key_composite_groups AS cg
        INNER JOIN api_keys AS k ON k.id = cg.api_key_id
        WHERE cg.group_id = target_group_id
          AND k.deleted_at IS NULL
          AND k.key <> ''
    ) AS k;
END;
$$;

CREATE OR REPLACE FUNCTION enqueue_user_group_keys_auth_cache_invalidation(target_user_id BIGINT, target_group_id BIGINT)
RETURNS VOID
LANGUAGE plpgsql
AS $$
BEGIN
    IF target_user_id IS NULL OR target_group_id IS NULL THEN
        RETURN;
    END IF;
    INSERT INTO auth_cache_invalidation_outbox (cache_key)
    SELECT encode(sha256(convert_to(k.key, 'UTF8')), 'hex')
    FROM (
        SELECT k.key
        FROM api_keys AS k
        WHERE k.user_id = target_user_id
          AND k.group_id = target_group_id
          AND k.deleted_at IS NULL
          AND k.key <> ''
        UNION
        SELECT k.key
        FROM api_key_composite_groups AS cg
        INNER JOIN api_keys AS k ON k.id = cg.api_key_id
        WHERE k.user_id = target_user_id
          AND cg.group_id = target_group_id
          AND k.deleted_at IS NULL
          AND k.key <> ''
    ) AS k;
END;
$$;

CREATE OR REPLACE FUNCTION enqueue_api_key_id_auth_cache_invalidation(target_api_key_id BIGINT)
RETURNS VOID
LANGUAGE plpgsql
AS $$
BEGIN
    IF target_api_key_id IS NULL THEN
        RETURN;
    END IF;
    INSERT INTO auth_cache_invalidation_outbox (cache_key)
    SELECT encode(sha256(convert_to(k.key, 'UTF8')), 'hex')
    FROM api_keys AS k
    WHERE k.id = target_api_key_id
      AND k.deleted_at IS NULL
      AND k.key <> '';
END;
$$;

-- Excludes cosmetic display names and hot-path spending/activity counters
-- (quota_used, usage_*, window_*_start, last_used_at).
CREATE OR REPLACE FUNCTION enqueue_api_key_auth_cache_invalidation()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        PERFORM enqueue_auth_cache_invalidation(OLD.key);
        RETURN OLD;
    END IF;

    IF OLD.key IS DISTINCT FROM NEW.key
       OR OLD.status IS DISTINCT FROM NEW.status
       OR OLD.deleted_at IS DISTINCT FROM NEW.deleted_at
       OR OLD.user_id IS DISTINCT FROM NEW.user_id
       OR OLD.team_id IS DISTINCT FROM NEW.team_id
       OR OLD.team_owner_disabled IS DISTINCT FROM NEW.team_owner_disabled
       OR OLD.group_id IS DISTINCT FROM NEW.group_id
       OR OLD.is_composite IS DISTINCT FROM NEW.is_composite
       OR OLD.fast_mode_policy IS DISTINCT FROM NEW.fast_mode_policy
       OR OLD.force_claude_1h_cache IS DISTINCT FROM NEW.force_claude_1h_cache
       OR OLD.billing_mode IS DISTINCT FROM NEW.billing_mode
       OR OLD.preferred_subscription_id IS DISTINCT FROM NEW.preferred_subscription_id
       OR OLD.model_mapping IS DISTINCT FROM NEW.model_mapping
       OR OLD.ip_whitelist IS DISTINCT FROM NEW.ip_whitelist
       OR OLD.ip_blacklist IS DISTINCT FROM NEW.ip_blacklist
       OR OLD.quota IS DISTINCT FROM NEW.quota
       OR OLD.expires_at IS DISTINCT FROM NEW.expires_at
       OR OLD.concurrency_limit IS DISTINCT FROM NEW.concurrency_limit
       OR OLD.rpm_limit IS DISTINCT FROM NEW.rpm_limit
       OR OLD.rate_limit_5h IS DISTINCT FROM NEW.rate_limit_5h
       OR OLD.rate_limit_1d IS DISTINCT FROM NEW.rate_limit_1d
       OR OLD.rate_limit_7d IS DISTINCT FROM NEW.rate_limit_7d
       OR OLD.fallback_when_group_unavailable IS DISTINCT FROM NEW.fallback_when_group_unavailable THEN
        PERFORM enqueue_auth_cache_invalidation(OLD.key);
        IF NEW.deleted_at IS NULL AND NEW.key IS DISTINCT FROM OLD.key THEN
            PERFORM enqueue_auth_cache_invalidation(NEW.key);
        END IF;
    END IF;
    RETURN NEW;
END;
$$;

-- Excludes hot-path wallet balances, login/activity timestamps, and cosmetic
-- profile fields so balance deductions do not fan out invalidations.
CREATE OR REPLACE FUNCTION enqueue_user_auth_cache_invalidation()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND OLD.status IS NOT DISTINCT FROM NEW.status
       AND OLD.role IS NOT DISTINCT FROM NEW.role
       AND OLD.deleted_at IS NOT DISTINCT FROM NEW.deleted_at
       AND OLD.concurrency IS NOT DISTINCT FROM NEW.concurrency
       AND OLD.rpm_limit IS NOT DISTINCT FROM NEW.rpm_limit
       AND OLD.balance_notify_enabled IS NOT DISTINCT FROM NEW.balance_notify_enabled
       AND OLD.balance_notify_threshold_type IS NOT DISTINCT FROM NEW.balance_notify_threshold_type
       AND OLD.balance_notify_threshold IS NOT DISTINCT FROM NEW.balance_notify_threshold
       AND OLD.balance_notify_extra_emails IS NOT DISTINCT FROM NEW.balance_notify_extra_emails THEN
        RETURN NEW;
    END IF;

    PERFORM enqueue_user_keys_auth_cache_invalidation(OLD.id);
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;

-- Covers all non-cosmetic columns projected into APIKeyAuthGroupSnapshot
-- (excluding id and cosmetic name) plus soft deletion, invalidating both
-- ordinary keys and composite-group keys referencing the group.
CREATE OR REPLACE FUNCTION enqueue_group_auth_cache_invalidation()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND OLD.deleted_at IS NOT DISTINCT FROM NEW.deleted_at
       AND OLD.scheduler_type IS NOT DISTINCT FROM NEW.scheduler_type
       AND OLD.advanced_scheduler_overrides IS NOT DISTINCT FROM NEW.advanced_scheduler_overrides
       AND OLD.is_exclusive IS NOT DISTINCT FROM NEW.is_exclusive
       AND OLD.status IS NOT DISTINCT FROM NEW.status
       AND OLD.rate_multiplier IS NOT DISTINCT FROM NEW.rate_multiplier
       AND OLD.allow_image_generation IS NOT DISTINCT FROM NEW.allow_image_generation
       AND OLD.routing_policy IS NOT DISTINCT FROM NEW.routing_policy
       AND OLD.claude_code_only IS NOT DISTINCT FROM NEW.claude_code_only
       AND OLD.claude_code_allowed_clients IS NOT DISTINCT FROM NEW.claude_code_allowed_clients
       AND OLD.fallback_group_id IS NOT DISTINCT FROM NEW.fallback_group_id
       AND OLD.unavailable_fallback_group_id IS NOT DISTINCT FROM NEW.unavailable_fallback_group_id
       AND OLD.model_routing_enabled IS NOT DISTINCT FROM NEW.model_routing_enabled
       AND OLD.model_routing IS NOT DISTINCT FROM NEW.model_routing
       AND OLD.allowed_protocols IS NOT DISTINCT FROM NEW.allowed_protocols
       AND OLD.protocol_fallbacks IS NOT DISTINCT FROM NEW.protocol_fallbacks
       AND OLD.responses_image_policy IS NOT DISTINCT FROM NEW.responses_image_policy
       AND OLD.default_image_model IS NOT DISTINCT FROM NEW.default_image_model
       AND OLD.force_openai_fast IS NOT DISTINCT FROM NEW.force_openai_fast
       AND OLD.openai_fast_policy IS NOT DISTINCT FROM NEW.openai_fast_policy
       AND OLD.openai_fast_allowed_tiers IS NOT DISTINCT FROM NEW.openai_fast_allowed_tiers
       AND OLD.openai_fast_disallowed_action IS NOT DISTINCT FROM NEW.openai_fast_disallowed_action
       AND OLD.anthropic_fast_policy IS NOT DISTINCT FROM NEW.anthropic_fast_policy
       AND OLD.anthropic_context_1m_policy IS NOT DISTINCT FROM NEW.anthropic_context_1m_policy
       AND OLD.anthropic_cache_breakpoint_policy IS NOT DISTINCT FROM NEW.anthropic_cache_breakpoint_policy
       AND OLD.anthropic_cache_breakpoint_mode IS NOT DISTINCT FROM NEW.anthropic_cache_breakpoint_mode
       AND OLD.anthropic_cache_ttl_policy IS NOT DISTINCT FROM NEW.anthropic_cache_ttl_policy
       AND OLD.models_list_config IS NOT DISTINCT FROM NEW.models_list_config
       AND OLD.rpm_limit IS NOT DISTINCT FROM NEW.rpm_limit
       AND OLD.openai_persistent_enabled IS NOT DISTINCT FROM NEW.openai_persistent_enabled
       AND OLD.max_reasoning_effort IS NOT DISTINCT FROM NEW.max_reasoning_effort
       AND OLD.max_reasoning_effort_over_limit IS NOT DISTINCT FROM NEW.max_reasoning_effort_over_limit
       AND OLD.reasoning_effort_mappings IS NOT DISTINCT FROM NEW.reasoning_effort_mappings
       AND OLD.session_isolation_enabled IS NOT DISTINCT FROM NEW.session_isolation_enabled THEN
        RETURN NEW;
    END IF;

    PERFORM enqueue_group_keys_auth_cache_invalidation(OLD.id);
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;

-- AllowedGroups and DisabledPublicGroups are embedded in APIKeyAuthUserSnapshot
-- for every key owned by the user (including ordinary, composite, and fallback
-- targets), so changes enqueue all active keys of the affected user(s).
CREATE OR REPLACE FUNCTION enqueue_allowed_group_auth_cache_invalidation()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF OLD.user_id IS NOT DISTINCT FROM NEW.user_id
           AND OLD.group_id IS NOT DISTINCT FROM NEW.group_id THEN
            RETURN NEW;
        END IF;
        PERFORM enqueue_user_keys_auth_cache_invalidation(OLD.user_id);
        IF NEW.user_id IS DISTINCT FROM OLD.user_id THEN
            PERFORM enqueue_user_keys_auth_cache_invalidation(NEW.user_id);
        END IF;
        RETURN NEW;
    ELSIF TG_OP = 'INSERT' THEN
        PERFORM enqueue_user_keys_auth_cache_invalidation(NEW.user_id);
        RETURN NEW;
    ELSE
        PERFORM enqueue_user_keys_auth_cache_invalidation(OLD.user_id);
        RETURN OLD;
    END IF;
END;
$$;

DROP TRIGGER IF EXISTS trg_user_allowed_groups_auth_cache_invalidation ON user_allowed_groups;
CREATE TRIGGER trg_user_allowed_groups_auth_cache_invalidation
AFTER INSERT OR UPDATE OR DELETE ON user_allowed_groups
FOR EACH ROW EXECUTE FUNCTION enqueue_allowed_group_auth_cache_invalidation();

CREATE OR REPLACE FUNCTION enqueue_disabled_public_group_auth_cache_invalidation()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF OLD.user_id IS NOT DISTINCT FROM NEW.user_id
           AND OLD.group_id IS NOT DISTINCT FROM NEW.group_id THEN
            RETURN NEW;
        END IF;
        PERFORM enqueue_user_keys_auth_cache_invalidation(OLD.user_id);
        IF NEW.user_id IS DISTINCT FROM OLD.user_id THEN
            PERFORM enqueue_user_keys_auth_cache_invalidation(NEW.user_id);
        END IF;
        RETURN NEW;
    ELSIF TG_OP = 'INSERT' THEN
        PERFORM enqueue_user_keys_auth_cache_invalidation(NEW.user_id);
        RETURN NEW;
    ELSE
        PERFORM enqueue_user_keys_auth_cache_invalidation(OLD.user_id);
        RETURN OLD;
    END IF;
END;
$$;

DROP TRIGGER IF EXISTS trg_user_disabled_public_groups_auth_cache_invalidation ON user_disabled_public_groups;
CREATE TRIGGER trg_user_disabled_public_groups_auth_cache_invalidation
AFTER INSERT OR UPDATE OR DELETE ON user_disabled_public_groups
FOR EACH ROW EXECUTE FUNCTION enqueue_disabled_public_group_auth_cache_invalidation();

CREATE OR REPLACE FUNCTION enqueue_api_key_composite_group_auth_cache_invalidation()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF OLD.api_key_id IS NOT DISTINCT FROM NEW.api_key_id
           AND OLD.group_id IS NOT DISTINCT FROM NEW.group_id
           AND OLD.prefix IS NOT DISTINCT FROM NEW.prefix
           AND OLD.normalized_prefix IS NOT DISTINCT FROM NEW.normalized_prefix
           AND OLD.sort_order IS NOT DISTINCT FROM NEW.sort_order THEN
            RETURN NEW;
        END IF;
        PERFORM enqueue_api_key_id_auth_cache_invalidation(OLD.api_key_id);
        IF NEW.api_key_id IS DISTINCT FROM OLD.api_key_id THEN
            PERFORM enqueue_api_key_id_auth_cache_invalidation(NEW.api_key_id);
        END IF;
        RETURN NEW;
    ELSIF TG_OP = 'INSERT' THEN
        PERFORM enqueue_api_key_id_auth_cache_invalidation(NEW.api_key_id);
        RETURN NEW;
    ELSE
        PERFORM enqueue_api_key_id_auth_cache_invalidation(OLD.api_key_id);
        RETURN OLD;
    END IF;
END;
$$;

DROP TRIGGER IF EXISTS trg_api_key_composite_groups_auth_cache_invalidation ON api_key_composite_groups;
CREATE TRIGGER trg_api_key_composite_groups_auth_cache_invalidation
AFTER INSERT OR UPDATE OR DELETE ON api_key_composite_groups
FOR EACH ROW EXECUTE FUNCTION enqueue_api_key_composite_group_auth_cache_invalidation();

-- Only rpm_override is cached inside APIKeyAuthSnapshot (UserGroupRPMOverride
-- on ordinary and composite bindings); pure rate_multiplier edits do not enter
-- the auth snapshot.
CREATE OR REPLACE FUNCTION enqueue_user_group_rate_multiplier_auth_cache_invalidation()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF OLD.user_id IS DISTINCT FROM NEW.user_id
           OR OLD.group_id IS DISTINCT FROM NEW.group_id THEN
            IF OLD.rpm_override IS NOT NULL THEN
                PERFORM enqueue_user_group_keys_auth_cache_invalidation(OLD.user_id, OLD.group_id);
            END IF;
            IF NEW.rpm_override IS NOT NULL THEN
                PERFORM enqueue_user_group_keys_auth_cache_invalidation(NEW.user_id, NEW.group_id);
            END IF;
        ELSIF OLD.rpm_override IS DISTINCT FROM NEW.rpm_override THEN
            PERFORM enqueue_user_group_keys_auth_cache_invalidation(NEW.user_id, NEW.group_id);
        END IF;
        RETURN NEW;
    ELSIF TG_OP = 'INSERT' THEN
        IF NEW.rpm_override IS NOT NULL THEN
            PERFORM enqueue_user_group_keys_auth_cache_invalidation(NEW.user_id, NEW.group_id);
        END IF;
        RETURN NEW;
    ELSE
        IF OLD.rpm_override IS NOT NULL THEN
            PERFORM enqueue_user_group_keys_auth_cache_invalidation(OLD.user_id, OLD.group_id);
        END IF;
        RETURN OLD;
    END IF;
END;
$$;

DROP TRIGGER IF EXISTS trg_user_group_rate_multipliers_auth_cache_invalidation ON user_group_rate_multipliers;
CREATE TRIGGER trg_user_group_rate_multipliers_auth_cache_invalidation
AFTER INSERT OR UPDATE OR DELETE ON user_group_rate_multipliers
FOR EACH ROW EXECUTE FUNCTION enqueue_user_group_rate_multiplier_auth_cache_invalidation();
