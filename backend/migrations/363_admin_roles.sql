-- Global administrator identity stays on users. These roles grant only explicitly
-- selected management actions, independently of teams and gateway credentials.
CREATE TABLE admin_roles (
    id BIGSERIAL PRIMARY KEY,
    name VARCHAR(80) NOT NULL CHECK (btrim(name) <> ''),
    description VARCHAR(500) NOT NULL DEFAULT '',
    version BIGINT NOT NULL DEFAULT 1,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX admin_roles_name_idx ON admin_roles (lower(name));
CREATE TABLE admin_role_permissions (
    role_id BIGINT NOT NULL REFERENCES admin_roles(id) ON DELETE CASCADE,
    permission TEXT NOT NULL,
    PRIMARY KEY (role_id, permission)
);
CREATE TABLE user_admin_roles (
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role_id BIGINT NOT NULL REFERENCES admin_roles(id) ON DELETE RESTRICT,
    PRIMARY KEY (user_id, role_id)
);
CREATE INDEX user_admin_roles_members_idx ON user_admin_roles (role_id, user_id);
CREATE TABLE admin_access_versions (
    user_id BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    version BIGINT NOT NULL DEFAULT 1
);

CREATE OR REPLACE FUNCTION admin_grants_for(uid BIGINT) RETURNS TEXT[]
LANGUAGE SQL STABLE AS $$
    SELECT ARRAY(SELECT DISTINCT permission FROM user_admin_roles b
        JOIN admin_role_permissions p ON p.role_id=b.role_id
        WHERE b.user_id=uid ORDER BY permission)
$$;

-- Called in the same transaction as any change to the effective role union.
-- Updating the credential version invalidates pending confirmations. An empty
-- operation list is valid, but loss of MCP access permanently revokes the grant.
CREATE OR REPLACE FUNCTION reconcile_admin_grants(uid BIGINT) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE
    allowed TEXT[] := admin_grants_for(uid);
    lost_mcp BOOLEAN := NOT ('mcp.use'=ANY(allowed));
BEGIN
    INSERT INTO admin_access_versions(user_id) VALUES (uid)
        ON CONFLICT (user_id) DO UPDATE SET version=admin_access_versions.version+1;
    UPDATE mcp_access_tokens AS t SET
        permissions=to_jsonb(ARRAY(SELECT v FROM jsonb_array_elements_text(t.permissions) v WHERE v=ANY(allowed))),
        enabled=t.enabled AND NOT lost_mcp,
        revoked_at=CASE WHEN lost_mcp THEN clock_timestamp() END,
        updated_at=clock_timestamp()
        WHERE t.user_id=uid AND t.revoked_at IS NULL AND
        (lost_mcp OR NOT t.permissions <@ to_jsonb(allowed));
    UPDATE mcp_oauth_grants AS g SET
        permissions=to_jsonb(ARRAY(SELECT v FROM jsonb_array_elements_text(g.permissions) v WHERE v=ANY(allowed))),
        enabled=g.enabled AND NOT lost_mcp,
        revoked_at=CASE WHEN lost_mcp THEN clock_timestamp() END,
        updated_at=clock_timestamp()
        WHERE g.user_id=uid AND g.revoked_at IS NULL AND
        (lost_mcp OR NOT g.permissions <@ to_jsonb(allowed));
    IF lost_mcp THEN
        UPDATE mcp_oauth_sessions s SET active=FALSE FROM mcp_oauth_grants g
            WHERE s.grant_id=g.id AND g.user_id=uid AND s.active;
        UPDATE mcp_oauth_pending SET consumed=TRUE WHERE user_id=uid AND NOT consumed;
    END IF;
END
$$;

-- Keep the data scope of a delegated token if the owner later becomes a
-- super administrator. Existing administrator grants keep their original scope.
ALTER TABLE mcp_access_tokens ADD COLUMN role_scoped BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE mcp_oauth_grants ADD COLUMN role_scoped BOOLEAN NOT NULL DEFAULT FALSE;

-- Recheck after waiting on a concurrent assignment change. Grant issuance
-- cannot race a loss of membership, even when its HTTP check ran earlier.
CREATE OR REPLACE FUNCTION check_admin_mcp_grant() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    owner_role TEXT;
    allowed TEXT[];
BEGIN
    IF NEW.revoked_at IS NOT NULL THEN RETURN NEW; END IF;
    -- A role can be narrowed while one of its members is suspended. A strict
    -- subset with unchanged ownership and state cannot grant new privileges.
    IF TG_OP='UPDATE' AND NEW.user_id=OLD.user_id AND OLD.role_scoped
        AND NEW.enabled=OLD.enabled AND NEW.permissions <@ OLD.permissions
        AND NEW.permissions<>OLD.permissions AND NOT NEW.skip_browser_confirmation THEN
        RETURN NEW;
    END IF;
    SELECT role INTO owner_role FROM users WHERE id=NEW.user_id AND status='active'
        AND deleted_at IS NULL FOR SHARE;
    IF owner_role='admin' THEN RETURN NEW; END IF;
    NEW.role_scoped := TRUE;
    NEW.skip_browser_confirmation := FALSE;
    allowed := admin_grants_for(NEW.user_id);
    IF owner_role IS NULL OR NOT ('mcp.use'=ANY(allowed)) OR
        NOT NEW.permissions <@ to_jsonb(allowed) THEN
        RAISE EXCEPTION 'MCP grant exceeds current access' USING ERRCODE='42501';
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER mcp_token_role_check BEFORE INSERT OR UPDATE OF permissions
    ON mcp_access_tokens FOR EACH ROW EXECUTE FUNCTION check_admin_mcp_grant();
CREATE TRIGGER mcp_oauth_role_check BEFORE INSERT OR UPDATE OF permissions
    ON mcp_oauth_grants FOR EACH ROW EXECUTE FUNCTION check_admin_mcp_grant();

-- Serialize manual demotions, including changes outside the role editor.
CREATE OR REPLACE FUNCTION guard_global_admin_change() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.role='admin' THEN
        PERFORM pg_advisory_xact_lock(363,1);
        IF NOT EXISTS (SELECT 1 FROM users WHERE role='admin' AND status='active'
            AND id<>OLD.id AND deleted_at IS NULL) THEN
            RAISE EXCEPTION 'cannot demote the last active administrator' USING ERRCODE='23514';
        END IF;
        PERFORM reconcile_admin_grants(NEW.id);
    ELSE
        DELETE FROM user_admin_roles WHERE user_id=NEW.id;
        INSERT INTO admin_access_versions(user_id) VALUES (NEW.id)
            ON CONFLICT (user_id) DO UPDATE SET version=admin_access_versions.version+1;
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER global_admin_role_change AFTER UPDATE OF role ON users
    FOR EACH ROW WHEN (OLD.role IS DISTINCT FROM NEW.role)
    EXECUTE FUNCTION guard_global_admin_change();

-- User deletion is soft. A foreign key alone would leave an unremovable
-- membership, and restoring an account could silently reinstate delegation.
CREATE OR REPLACE FUNCTION retire_admin_membership() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM user_admin_roles WHERE user_id=NEW.id;
    IF FOUND OR OLD.role='admin' THEN
        PERFORM reconcile_admin_grants(NEW.id);
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER retire_admin_membership AFTER UPDATE OF deleted_at ON users
    FOR EACH ROW WHEN (OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL)
    EXECUTE FUNCTION retire_admin_membership();
