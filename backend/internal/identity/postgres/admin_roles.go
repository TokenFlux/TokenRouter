package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/lib/pq"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// admin_roles.go stores role definitions and bindings under a common writer
// lock. User row locks serialize changes against concurrent credential creation.

const (
	accessSQL = `SELECT COALESCE(v.version,0),
   to_json(ARRAY(SELECT b.role_id FROM user_admin_roles b JOIN admin_roles r ON r.id=b.role_id
        WHERE b.user_id=u.id AND r.builtin IS DISTINCT FROM 'user' ORDER BY b.role_id)),
   to_json(admin_grants_for(u.id)),account_role(u.id)='admin' FROM users u
   LEFT JOIN admin_access_versions v ON v.user_id=u.id WHERE u.id=$1 AND u.deleted_at IS NULL`
)

type roleReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// AdminAccess reads membership, version and grants in a single snapshot.
func (r *UserStore) AdminAccess(ctx context.Context, id int64) (identity.AdminAccess, error) {
	db, ok := r.sql.(roleReader)
	if !ok {
		return identity.AdminAccess{}, nil
	}
	return readAccess(ctx, db, id)
}

func readAccess(ctx context.Context, db roleReader, id int64) (identity.AdminAccess, error) {
	var a identity.AdminAccess
	var roles, permissions []byte
	err := db.QueryRowContext(ctx, accessSQL, id).Scan(&a.Version, &roles, &permissions, &a.SuperAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		return a, apperror.NotFound("USER_NOT_FOUND", "User not found")
	}
	if err != nil {
		return a, err
	}
	if err = json.Unmarshal(roles, &a.RoleIDs); err != nil {
		return a, err
	}
	err = json.Unmarshal(permissions, &a.Permissions)
	return a, err
}

// AdminRoleNames loads only display names for the accounts on one page.
// The ordering matches the assignment dialog, including after a rename.
func (r *UserStore) AdminRoleNames(ctx context.Context, ids []int64) (map[int64][]string, error) {
	names := make(map[int64][]string)
	if len(ids) == 0 {
		return names, nil
	}
	rows, err := r.sql.QueryContext(ctx, `
        SELECT b.user_id, r.name
        FROM user_admin_roles b
        JOIN admin_roles r ON r.id = b.role_id
        WHERE b.user_id = ANY($1) AND r.builtin IS NULL
        ORDER BY b.user_id, lower(r.name), r.id`, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		names[id] = append(names[id], name)
	}
	return names, rows.Err()
}

// AdminRoles returns member counts without disclosing account details.
func (r *UserStore) AdminRoles(ctx context.Context) ([]identity.AdminRole, error) {
	rows, err := r.sql.QueryContext(ctx, `SELECT id,name,description,version,COALESCE(builtin,''),
  (SELECT count(*) FROM user_admin_roles WHERE role_id=r.id),
  to_json(ARRAY(SELECT permission FROM admin_role_permissions WHERE role_id=r.id ORDER BY permission))
  FROM admin_roles r ORDER BY builtin DESC NULLS LAST,lower(name),id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := []identity.AdminRole{}
	for rows.Next() {
		var role identity.AdminRole
		var raw []byte
		if err = rows.Scan(&role.ID, &role.Name, &role.Description, &role.Version, &role.Builtin, &role.Members, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &role.Permissions); err != nil {
			return nil, err
		}
		result = append(result, role)
	}
	return result, rows.Err()
}

// SaveAdminRole replaces a definition and reconciles the effective union for
// each member, including permissions retained through another role.
func (r *UserStore) SaveAdminRole(ctx context.Context, actor int64, role identity.AdminRole) (int64, error) {
	err := r.roleMutation(ctx, actor, func(tx *sql.Tx) error {
		if role.ID == 0 {
			if err := tx.QueryRowContext(ctx, "INSERT INTO admin_roles(name,description) VALUES($1,$2) RETURNING id", role.Name, role.Description).Scan(&role.ID); err != nil {
				return err
			}
		} else {
			result, err := tx.ExecContext(ctx, `UPDATE admin_roles SET name=$2,description=$3,version=version+1,updated_at=now() WHERE id=$1 AND builtin IS NULL AND version=$4`, role.ID, role.Name, role.Description, role.Version)
			if err != nil {
				return err
			}
			if err = checkRoleVersion(result); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `SELECT u.id FROM users u JOIN user_admin_roles b ON u.id=b.user_id WHERE b.role_id=$1 ORDER BY u.id FOR UPDATE OF u`, role.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM admin_role_permissions WHERE role_id=$1", role.ID); err != nil {
			return err
		}
		raw, err := json.Marshal(role.Permissions)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO admin_role_permissions(role_id,permission) SELECT $1,jsonb_array_elements_text($2::jsonb)`, role.ID, string(raw)); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "SELECT reconcile_admin_grants(user_id) FROM user_admin_roles WHERE role_id=$1 ORDER BY user_id", role.ID)
		return err
	})
	return role.ID, err
}

// DeleteAdminRole refuses to silently detach members.
func (r *UserStore) DeleteAdminRole(ctx context.Context, actor, id, version int64) error {
	return r.roleMutation(ctx, actor, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `DELETE FROM admin_roles WHERE id=$1 AND builtin IS NULL AND version=$2 AND NOT EXISTS(SELECT 1 FROM user_admin_roles WHERE role_id=$1)`, id, version)
		if err != nil {
			return err
		}
		return checkRoleVersion(result)
	})
}

// AssignAdminRoles checks the target after acquiring its lock. A stale
// replacement cannot undo a more recent role edit or password-owner change.
func (r *UserStore) AssignAdminRoles(ctx context.Context, actor, id int64, input identity.AdminAssignment) error {
	if input.RoleIDs == nil {
		return apperror.BadRequest("INVALID_ROLE_IDS", "Supply an explicit role list")
	}
	slices.Sort(input.RoleIDs)
	ids := slices.Compact(input.RoleIDs)
	return r.roleMutation(ctx, actor, func(tx *sql.Tx) error {
		var target int64
		err := tx.QueryRowContext(ctx, "SELECT id FROM users WHERE id=$1 AND deleted_at IS NULL FOR UPDATE", id).Scan(&target)
		if errors.Is(err, sql.ErrNoRows) {
			return apperror.NotFound("USER_NOT_FOUND", "User not found")
		}
		if err != nil {
			return err
		}
		prev, err := readAccess(ctx, tx, id)
		if err != nil {
			return err
		}
		if input.Version != prev.Version {
			return staleRole()
		}
		if slices.Equal(ids, prev.RoleIDs) {
			return nil
		}
		var count int
		var promote bool
		if err = tx.QueryRowContext(ctx, `SELECT count(*),COALESCE(bool_or(builtin='admin'),false)
            FROM admin_roles WHERE id=ANY($1) AND builtin IS DISTINCT FROM 'user'`, pq.Array(ids)).Scan(&count, &promote); err != nil {
			return err
		}
		if count != len(ids) {
			return staleRole()
		}
		if actor == id && !promote {
			return apperror.Forbidden("SELF_DEMOTION", "Cannot remove your own super administrator role")
		}
		// Preserve unchanged memberships. An intermediate demotion would also
		// discard credential grants that still belong to the final union.
		if _, err = tx.ExecContext(ctx, `DELETE FROM user_admin_roles b USING admin_roles r
            WHERE b.user_id=$1 AND b.role_id=r.id AND r.builtin IS DISTINCT FROM 'user'
              AND NOT (b.role_id=ANY($2))`, id, pq.Array(ids)); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO user_admin_roles(user_id,role_id)
            SELECT $1,unnest($2::bigint[]) ON CONFLICT DO NOTHING`, id, pq.Array(ids)); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "SELECT reconcile_admin_grants($1)", id)
		return err
	})
}

func (r *UserStore) roleMutation(ctx context.Context, actor int64, fn func(*sql.Tx) error) error {
	db, ok := r.sql.(*sql.DB)
	if !ok {
		return apperror.ServiceUnavailable("ROLE_STORE_UNAVAILABLE", "Role storage unavailable")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(363,1)"); err != nil {
		return err
	}
	var permitted bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND account_role(id)='admin' AND status='active' AND deleted_at IS NULL)`, actor).Scan(&permitted); err != nil {
		return err
	}
	if !permitted {
		return apperror.Forbidden("SUPER_ADMIN_REQUIRED", "Super administrator required")
	}
	if err = fn(tx); err != nil {
		var state interface{ SQLState() string }
		if errors.As(err, &state) && state.SQLState() == "23505" {
			return apperror.Conflict("ROLE_NAME_TAKEN", "Role name already exists")
		}
		return err
	}
	return tx.Commit()
}

func checkRoleVersion(result sql.Result) error {
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return staleRole()
	}
	return nil
}

func staleRole() error {
	return apperror.Conflict("ROLE_CHANGED", "Role was changed, removed or is in use. Refresh and retry.")
}
