package identity

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// admin_roles.go defines built-in and custom site roles, independent of
// gateway capabilities and team membership.

const (
	// Data permissions only widen fields on an independently authorized action.
	AdminKeys    = "data.api_keys"
	AdminIP      = "data.request_ip"
	AdminCosts   = "data.upstream_cost"
	AdminSecrets = "data.credentials"
	AdminPayment = "data.payment_details"
	AdminDetails = "data.request_details"
	AdminMCP     = "mcp.use"
)

// AdminAccess is the current union of concrete grants for an account.
type AdminAccess struct {
	Version     int64    `json:"version"`
	RoleIDs     []int64  `json:"role_ids"` // assignable roles, excluding the mandatory base
	SuperAdmin  bool     `json:"super_admin,omitempty"`
	Permissions []string `json:"permissions"`
}

// AdminRole contains explicit grants. Templates are copied, never linked.
type AdminRole struct {
	Builtin     string   `json:"builtin,omitempty"` // stable key for immutable system roles
	ID          int64    `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Version     int64    `json:"version"`
	Members     int      `json:"members"`
	Permissions []string `json:"permissions"`
}

// AdminAssignment replaces the full set using the last observed version.
type AdminAssignment struct {
	Version int64   `json:"version"`
	RoleIDs []int64 `json:"role_ids"`
}

// AdminAccessReader resolves grants without consulting stale login claims.
type AdminAccessReader interface {
	AdminAccess(context.Context, int64) (AdminAccess, error)
}

// AdminRoleStore owns version checks and credential reconciliation.
type AdminRoleStore interface {
	AdminAccessReader
	AdminRoles(context.Context) ([]AdminRole, error)
	AdminRoleNames(context.Context, []int64) (map[int64][]string, error)
	SaveAdminRole(context.Context, int64, AdminRole) (int64, error)
	DeleteAdminRole(context.Context, int64, int64, int64) error
	AssignAdminRoles(context.Context, int64, int64, AdminAssignment) error
}

// Allows applies the built-in administrator grant or an exact custom grant.
func (a AdminAccess) Allows(action string) bool {
	return a.SuperAdmin || slices.Contains(a.Permissions, action)
}

// CanEnter requires an actionable permission. Data flags alone have no entrypoint.
func (a AdminAccess) CanEnter() bool {
	return a.SuperAdmin || slices.ContainsFunc(a.Permissions, func(id string) bool { return !strings.HasPrefix(id, "data.") })
}

// Intersect restricts delegation to the current credential.
func (a AdminAccess) Intersect(ids []string) AdminAccess {
	out := a
	out.SuperAdmin = false
	out.Permissions = make([]string, 0, len(ids))
	for _, id := range ids {
		if a.Allows(id) {
			out.Permissions = append(out.Permissions, id)
		}
	}
	return out
}

// ReadAdminAccess treats account readers without delegation support as unprivileged.
func ReadAdminAccess(ctx context.Context, reader any, id int64) (AdminAccess, error) {
	if r, ok := reader.(AdminAccessReader); ok && id > 0 {
		return r.AdminAccess(ctx, id)
	}
	return AdminAccess{}, nil
}

// AdminAccess resolves the account's latest grants through the profile service.
func (s *UserService) AdminAccess(ctx context.Context, id int64) (AdminAccess, error) {
	if s == nil {
		return AdminAccess{}, nil
	}
	return ReadAdminAccess(ctx, s.userRepo, id)
}

// CanManagePanel checks login eligibility without granting global exemptions.
func CanManagePanel(ctx context.Context, reader any, u *User) bool {
	if u == nil || !u.IsActive() {
		return false
	}
	if u.IsAdmin() {
		return true
	}
	access, err := ReadAdminAccess(ctx, reader, u.ID)
	return err == nil && access.CanEnter()
}

// AllowsMCP separately checks tool use even for a valid panel session.
func AllowsMCP(ctx context.Context, reader any, u *User) bool {
	if u == nil || !u.IsActive() {
		return false
	}
	if u.IsAdmin() {
		return true
	}
	access, err := ReadAdminAccess(ctx, reader, u.ID)
	return err == nil && access.Allows(AdminMCP)
}

// Normalize validates the selected permissions against the mounted catalogue.
func (r *AdminRole) Normalize(allowed func(string) bool) error {
	r.Name = strings.TrimSpace(r.Name)
	r.Description = strings.TrimSpace(r.Description)
	if r.Name == "" || utf8.RuneCountInString(r.Name) > 80 || utf8.RuneCountInString(r.Description) > 500 || r.Permissions == nil {
		return apperror.BadRequest("INVALID_ADMIN_ROLE", "Invalid role name, description or permissions")
	}
	for _, id := range r.Permissions {
		if !allowed(id) {
			return apperror.BadRequest("INVALID_ADMIN_PERMISSION", "Unknown or protected permission")
		}
	}
	slices.Sort(r.Permissions)
	r.Permissions = slices.Compact(r.Permissions)
	return nil
}
