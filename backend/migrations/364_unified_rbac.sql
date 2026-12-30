-- Upgrade the role directory in place. Keys, never translated display names
-- or sequence values, identify built-ins. Keep every existing custom name.
DROP TRIGGER global_admin_role_change ON users;
DROP FUNCTION guard_global_admin_change();
DROP TRIGGER retire_admin_membership ON users;
DROP FUNCTION retire_admin_membership();

ALTER TABLE admin_roles ADD COLUMN builtin TEXT UNIQUE CHECK (builtin IN ('user','admin'));
DROP INDEX admin_roles_name_idx;
CREATE UNIQUE INDEX admin_roles_name_idx ON admin_roles (lower(name)) WHERE builtin IS NULL;
INSERT INTO admin_roles(name,builtin) VALUES ('User','user'),('Super administrator','admin');
INSERT INTO user_admin_roles(user_id,role_id)
    SELECT u.id,r.id FROM users u CROSS JOIN admin_roles r
    WHERE u.deleted_at IS NULL AND (r.builtin='user' OR (r.builtin='admin' AND u.role='admin'));

-- Shared compatibility projection for Ent, the current-user fast path and
-- existing API clients. A custom role can never confer this identity.
CREATE OR REPLACE FUNCTION account_role(uid BIGINT) RETURNS TEXT
LANGUAGE SQL STABLE AS $$
    SELECT CASE WHEN EXISTS (
        SELECT 1 FROM user_admin_roles b JOIN admin_roles r ON r.id=b.role_id
        WHERE b.user_id=uid AND r.builtin='admin'
    ) THEN 'admin' ELSE 'user' END
$$;

CREATE OR REPLACE FUNCTION protect_builtin_role() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_TABLE_NAME='admin_roles' THEN
        IF OLD.builtin IS NOT NULL OR (TG_OP='UPDATE' AND NEW.builtin IS NOT NULL) THEN
            RAISE EXCEPTION 'built-in roles are immutable' USING ERRCODE='23514';
        END IF;
        IF TG_OP='DELETE' THEN RETURN OLD; END IF;
    ELSIF EXISTS (SELECT 1 FROM admin_roles WHERE id=NEW.role_id AND builtin IS NOT NULL) THEN
        RAISE EXCEPTION 'built-in grants cannot be edited' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER immutable_builtin_roles BEFORE UPDATE OR DELETE ON admin_roles
    FOR EACH ROW EXECUTE FUNCTION protect_builtin_role();
CREATE TRIGGER immutable_builtin_grants BEFORE INSERT OR UPDATE ON admin_role_permissions
    FOR EACH ROW EXECUTE FUNCTION protect_builtin_role();

-- Lock the owner before observing membership. A waiting credential writer
-- must see the newly committed union after a concurrent role replacement.
CREATE OR REPLACE FUNCTION check_admin_mcp_grant() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    enabled_owner BOOLEAN;
    allowed TEXT[];
BEGIN
    IF NEW.revoked_at IS NOT NULL THEN RETURN NEW; END IF;
    SELECT status='active' AND deleted_at IS NULL INTO enabled_owner FROM users
        WHERE id=NEW.user_id FOR SHARE;
    IF enabled_owner AND account_role(NEW.user_id)='admin' THEN RETURN NEW; END IF;
    NEW.role_scoped := TRUE;
    NEW.skip_browser_confirmation := FALSE;
    allowed := admin_grants_for(NEW.user_id);
    IF TG_OP='UPDATE' AND NEW.user_id=OLD.user_id AND NEW.enabled=OLD.enabled
        AND NEW.permissions <@ OLD.permissions AND NEW.permissions <@ to_jsonb(allowed)
        AND (NEW.permissions<>OLD.permissions OR NOT OLD.role_scoped) THEN
        RETURN NEW;
    END IF;
    IF enabled_owner IS NOT TRUE OR NOT ('mcp.use'=ANY(allowed)) OR
        NOT NEW.permissions <@ to_jsonb(allowed) THEN
        RAISE EXCEPTION 'MCP grant exceeds current access' USING ERRCODE='42501';
    END IF;
    RETURN NEW;
END
$$;

-- Administrators keep the original scope of every credential. On demotion
-- even a credential whose operations fit the remaining roles must lose
-- super-only data access and browser confirmation exemptions permanently.
CREATE OR REPLACE FUNCTION reconcile_admin_grants(uid BIGINT) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE
    allowed TEXT[];
    lost_mcp BOOLEAN;
BEGIN
    INSERT INTO admin_access_versions(user_id) VALUES (uid)
        ON CONFLICT (user_id) DO UPDATE SET version=admin_access_versions.version+1;
    IF account_role(uid)='admin' THEN RETURN; END IF;
    allowed := admin_grants_for(uid);
    lost_mcp := NOT ('mcp.use'=ANY(allowed));
    UPDATE mcp_access_tokens AS t SET
        permissions=to_jsonb(ARRAY(SELECT v FROM jsonb_array_elements_text(t.permissions) v WHERE v=ANY(allowed))),
        role_scoped=TRUE, skip_browser_confirmation=FALSE,
        enabled=t.enabled AND NOT lost_mcp,
        revoked_at=CASE WHEN lost_mcp THEN clock_timestamp() END,
        updated_at=clock_timestamp()
        WHERE t.user_id=uid AND t.revoked_at IS NULL AND
        (lost_mcp OR NOT t.role_scoped OR NOT t.permissions <@ to_jsonb(allowed));
    UPDATE mcp_oauth_grants AS g SET
        permissions=to_jsonb(ARRAY(SELECT v FROM jsonb_array_elements_text(g.permissions) v WHERE v=ANY(allowed))),
        role_scoped=TRUE, skip_browser_confirmation=FALSE,
        enabled=g.enabled AND NOT lost_mcp,
        revoked_at=CASE WHEN lost_mcp THEN clock_timestamp() END,
        updated_at=clock_timestamp()
        WHERE g.user_id=uid AND g.revoked_at IS NULL AND
        (lost_mcp OR NOT g.role_scoped OR NOT g.permissions <@ to_jsonb(allowed));
    IF lost_mcp THEN
        UPDATE mcp_oauth_sessions s SET active=FALSE FROM mcp_oauth_grants g
            WHERE s.grant_id=g.id AND g.user_id=uid AND s.active;
        UPDATE mcp_oauth_pending SET consumed=TRUE WHERE user_id=uid AND NOT consumed;
    END IF;
END
$$;

-- Serializing losses of active administrators covers concurrent demotions
-- and suspension/deletion, including writes outside the management endpoint.
CREATE OR REPLACE FUNCTION guard_last_admin(uid BIGINT) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(363,1);
    IF NOT EXISTS (SELECT 1 FROM user_admin_roles b JOIN admin_roles r ON r.id=b.role_id
        JOIN users u ON u.id=b.user_id WHERE r.builtin='admin' AND u.id<>uid
        AND u.status='active' AND u.deleted_at IS NULL) THEN
        RAISE EXCEPTION 'cannot remove the last active administrator' USING ERRCODE='23514';
    END IF;
END
$$;

CREATE OR REPLACE FUNCTION guard_role_membership() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    kind TEXT;
BEGIN
    IF TG_OP='UPDATE' THEN
        RAISE EXCEPTION 'replace memberships using insert and delete' USING ERRCODE='23514';
    END IF;
    SELECT builtin INTO kind FROM admin_roles WHERE id=OLD.role_id;
    IF kind IS NOT NULL AND EXISTS (SELECT 1 FROM users WHERE id=OLD.user_id AND deleted_at IS NULL) THEN
        IF kind='user' THEN
            RAISE EXCEPTION 'the base user role is required' USING ERRCODE='23514';
        END IF;
        PERFORM guard_last_admin(OLD.user_id);
    END IF;
    RETURN OLD;
END
$$;
CREATE TRIGGER protect_membership BEFORE UPDATE OR DELETE ON user_admin_roles
    FOR EACH ROW EXECUTE FUNCTION guard_role_membership();

CREATE OR REPLACE FUNCTION maintain_user_roles() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP<>'INSERT' AND OLD.deleted_at IS NULL AND OLD.status='active'
        AND (TG_OP='DELETE' OR NEW.status<>'active' OR NEW.deleted_at IS NOT NULL)
        AND account_role(OLD.id)='admin' THEN
        PERFORM guard_last_admin(OLD.id);
    END IF;
    IF TG_OP='DELETE' THEN RETURN OLD; END IF;
    IF NEW.deleted_at IS NULL AND (TG_OP='INSERT' OR OLD.deleted_at IS NOT NULL) THEN
        INSERT INTO user_admin_roles(user_id,role_id) SELECT NEW.id,id FROM admin_roles WHERE builtin='user';
    ELSIF NEW.deleted_at IS NOT NULL AND TG_OP='UPDATE' AND OLD.deleted_at IS NULL THEN
        DELETE FROM user_admin_roles WHERE user_id=NEW.id;
        PERFORM reconcile_admin_grants(NEW.id);
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER maintain_user_roles AFTER INSERT OR UPDATE OF deleted_at,status ON users
    FOR EACH ROW EXECUTE FUNCTION maintain_user_roles();
CREATE TRIGGER protect_last_admin BEFORE DELETE ON users
    FOR EACH ROW EXECUTE FUNCTION maintain_user_roles();

-- Legacy writes toggle just the administrator membership. They must never
-- replace the custom roles selected in the role editor.
CREATE OR REPLACE FUNCTION set_super_admin(uid BIGINT, granted BOOLEAN) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(363,1);
    PERFORM id FROM users WHERE id=uid AND deleted_at IS NULL FOR UPDATE;
    IF NOT FOUND THEN RAISE EXCEPTION 'user not found' USING ERRCODE='23503'; END IF;
    IF granted THEN
        INSERT INTO user_admin_roles(user_id,role_id) SELECT uid,id FROM admin_roles
            WHERE builtin='admin' ON CONFLICT DO NOTHING;
    ELSE
        DELETE FROM user_admin_roles WHERE user_id=uid AND role_id=(SELECT id FROM admin_roles WHERE builtin='admin');
    END IF;
    IF FOUND THEN PERFORM reconcile_admin_grants(uid); END IF;
END
$$;

-- Keep the existing auth-cache outbox for user fields and move role
-- invalidation to the membership that actually changes the key projection.
CREATE OR REPLACE FUNCTION enqueue_user_auth_cache_invalidation()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND OLD.status IS NOT DISTINCT FROM NEW.status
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

CREATE OR REPLACE FUNCTION invalidate_super_admin_keys() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM admin_roles WHERE id=COALESCE(NEW.role_id,OLD.role_id) AND builtin='admin') THEN
        PERFORM enqueue_user_keys_auth_cache_invalidation(COALESCE(NEW.user_id,OLD.user_id));
    END IF;
    RETURN NULL;
END
$$;
CREATE TRIGGER invalidate_super_admin_keys AFTER INSERT OR DELETE ON user_admin_roles
    FOR EACH ROW EXECUTE FUNCTION invalidate_super_admin_keys();

ALTER TABLE users DROP COLUMN role;
