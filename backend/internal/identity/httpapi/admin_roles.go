package httpapi

import (
	"slices"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/server/adminapi"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// admin_roles.go exposes the mounted permission catalogue, role definitions
// and user assignments. Templates are version-independent starting selections.

var (
	adminTemplates = map[string][]string{
		"support": {
			"users.list", "users.get", "users.notes.update",
			"users.usage.list", "usage.list", "usage.stats.list",
			"usage.search_users.list", "dashboard.users_usage.create", "payment.orders.list",
			"payment.orders.get",
		},
		"finance": {
			"payment.orders.list", "payment.orders.get", "payment.dashboard.list",
			"users.list", "users.get", "users.balance_history.list",
		},
		"operations": {
			"providers.list", "providers.get", "providers.schedulable.create",
			"providers.stats.list", "providers.today_stats.batch.create", "providers.today_stats.list",
			"ops.dashboard.overview.list", "ops.dashboard.snapshot_v2.list", "ops.dashboard.throughput_trend.list",
			"ops.dashboard.error_trend.list", "ops.dashboard.latency_histogram.list", "ops.provider_availability.list",
			"ops.concurrency.list", "ops.realtime_traffic.list",
		},
		"marketing": {
			"announcements.list", "announcements.get", "announcements.create",
			"announcements.update", "dashboard.stats.list", "dashboard.trend.list",
			"dashboard.snapshot_v2.list", "dashboard.models.list", "dashboard.groups.list",
		},
		"observer": {
			"dashboard.stats.list", "dashboard.trend.list", "dashboard.snapshot_v2.list",
			"dashboard.models.list", "dashboard.groups.list", "ops.dashboard.overview.list",
			"ops.dashboard.snapshot_v2.list", "ops.dashboard.throughput_trend.list", "ops.dashboard.error_trend.list",
			"ops.dashboard.latency_histogram.list",
		},
	}
	dataPermissions = []PermissionOption{
		{ID: identity.AdminKeys, Module: "data", Title: "Full API keys", TitleZH: "完整 API Key"},
		{ID: identity.AdminIP, Module: "data", Title: "Request IP addresses", TitleZH: "请求 IP"},
		{ID: identity.AdminCosts, Module: "data", Title: "Upstream costs", TitleZH: "上游成本与倍率"},
		{ID: identity.AdminSecrets, Module: "data", Title: "Provider and service credentials", TitleZH: "提供商及服务凭据"},
		{ID: identity.AdminPayment, Module: "data", Title: "Payment details and redemption codes", TitleZH: "支付明细与兑换码"},
		{ID: identity.AdminDetails, Module: "data", Title: "Request diagnostics", TitleZH: "请求诊断详情"},
	}
)

// RoleInput contains only editable role fields.
type RoleInput struct {
	Name        string   `json:"name" binding:"required"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions" binding:"required"`
	Version     int64    `json:"version"`
}

// RoleAssignmentInput requires an explicit list even for complete revocation.
type RoleAssignmentInput struct {
	RoleIDs []int64 `json:"role_ids" binding:"required"`
	Version int64   `json:"version"`
}

// NoteInput separates support notes from changes to login credentials.
type NoteInput struct {
	Notes *string `json:"notes" binding:"required"`
}

// PermissionOption describes an individual action without exposing schemas.
type PermissionOption struct {
	ID        string `json:"id"`
	Module    string `json:"module"`
	Title     string `json:"title"`
	TitleZH   string `json:"title_zh"`
	Sensitive bool   `json:"sensitive"`
	Requires  string `json:"requires,omitempty"`
	Protected bool   `json:"protected,omitempty"`
}

func permissionDependency(op *adminapi.Operation) string {
	switch op.Access {
	case adminapi.WithCredentials:
		return identity.AdminSecrets
	case adminapi.WithPayment:
		return identity.AdminPayment
	case adminapi.WithDetails:
		return identity.AdminDetails
	default:
		return ""
	}
}

// DelegableOperation requires a reviewed policy and any additional data grant.
func DelegableOperation(a identity.AdminAccess, op *adminapi.Operation) bool {
	if op == nil {
		return false
	}
	switch op.Access {
	case adminapi.OwnMCP:
		return a.Allows(identity.AdminMCP)
	case adminapi.Delegated, adminapi.WithCredentials, adminapi.WithPayment, adminapi.WithDetails:
		dep := permissionDependency(op)
		return a.Allows(op.ID) && (dep == "" || a.Allows(dep))
	}
	return false
}

func (h *AdminUserHandler[K]) permissionOptions() []PermissionOption {
	options := append([]PermissionOption{{ID: identity.AdminMCP, Module: "mcp", Title: "Use MCP", TitleZH: "使用 MCP", Sensitive: true}}, dataPermissions...)
	for _, op := range h.Operations() {
		if op.Access == adminapi.OwnMCP {
			continue
		}
		options = append(options, PermissionOption{ID: op.ID, Module: op.Module, Title: op.Title, TitleZH: op.TitleZH, Sensitive: op.Sensitive, Requires: permissionDependency(op), Protected: op.Access == adminapi.SuperOnly || op.Access == 0})
	}
	return options
}

// ListRoles presents the role editor with one coherent catalogue.
func (h *AdminUserHandler[K]) ListRoles(c *gin.Context) {
	roles, err := h.Roles.AdminRoles(c.Request.Context())
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	httpx.Success(c, gin.H{"roles": roles, "permissions": h.permissionOptions(), "templates": adminTemplates})
}

// CreateRole issues a new role without an existing assignment.
func (h *AdminUserHandler[K]) CreateRole(c *gin.Context) { h.saveRole(c, 0) }

// UpdateRole changes the shared definition for all its members.
func (h *AdminUserHandler[K]) UpdateRole(c *gin.Context) {
	if id, ok := roleResourceID(c); ok {
		h.saveRole(c, id)
	}
}

func (h *AdminUserHandler[K]) saveRole(c *gin.Context, id int64) {
	var in RoleInput
	if httpx.BindJSONStrict(c, &in) != nil {
		httpx.BadRequest(c, "Invalid role")
		return
	}
	role := identity.AdminRole{ID: id, Name: in.Name, Description: in.Description, Version: in.Version, Permissions: in.Permissions}
	allowed := map[string]bool{}
	for _, option := range h.permissionOptions() {
		allowed[option.ID] = !option.Protected
	}
	if err := role.Normalize(func(key string) bool { return allowed[key] }); err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	var previous []string
	if id != 0 {
		existing, err := h.Roles.AdminRoles(c.Request.Context())
		if err != nil {
			httpx.ErrorFrom(c, err)
			return
		}
		for _, item := range existing {
			if item.ID == id {
				previous = item.Permissions
				break
			}
		}
	}
	saved, err := h.Roles.SaveAdminRole(c.Request.Context(), adminID(c), role)
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	recordAccessChange(c, "role", saved, previous, role.Permissions)
	httpx.Success(c, gin.H{"id": saved})
}

func (h *AdminUserHandler[K]) allowAccountMutation(c *gin.Context, userID int64) bool {
	if _, limited := authctx.DelegatedAccess(c.Request.Context()); !limited {
		return true
	}
	target, err := h.adminService.GetUser(c.Request.Context(), userID)
	if err != nil {
		httpx.ErrorFrom(c, err)
		return false
	}
	if target.IsAdmin() {
		httpx.Forbidden(c, "Management accounts are protected")
		return false
	}
	access, err := h.Roles.AdminAccess(c.Request.Context(), userID)
	if err != nil {
		httpx.ErrorFrom(c, err)
		return false
	}
	if userID == adminID(c) || len(access.RoleIDs) > 0 {
		httpx.Forbidden(c, "Management accounts are protected")
		return false
	}
	return true
}

func roleResourceID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.BadRequest(c, "Invalid ID")
		return 0, false
	}
	return id, true
}

// DeleteRole removes a role only after its last member is detached.
func (h *AdminUserHandler[K]) DeleteRole(c *gin.Context) {
	id, ok := roleResourceID(c)
	if !ok {
		return
	}
	version, err := strconv.ParseInt(c.Query("version"), 10, 64)
	if err != nil || version <= 0 {
		httpx.BadRequest(c, "Role version required")
		return
	}
	if err = h.Roles.DeleteAdminRole(c.Request.Context(), adminID(c), id, version); err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	httpx.Success(c, gin.H{"id": id})
}

// GetRoles returns membership and the current union for an editor.
func (h *AdminUserHandler[K]) GetRoles(c *gin.Context) {
	id, ok := roleResourceID(c)
	if !ok {
		return
	}
	access, err := h.Roles.AdminAccess(c.Request.Context(), id)
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	httpx.Success(c, access)
}

// SetRoles applies an observed-version replacement with one credential reconciliation.
func (h *AdminUserHandler[K]) SetRoles(c *gin.Context) {
	id, ok := roleResourceID(c)
	if !ok {
		return
	}
	var in RoleAssignmentInput
	if httpx.BindJSONStrict(c, &in) != nil {
		httpx.BadRequest(c, "Invalid role assignment")
		return
	}
	previous, err := h.Roles.AdminAccess(c.Request.Context(), id)
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	err = h.Roles.AssignAdminRoles(c.Request.Context(), adminID(c), id, identity.AdminAssignment{RoleIDs: in.RoleIDs, Version: in.Version})
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	if h.Invalidator != nil {
		h.Invalidator.InvalidateAuthCacheByUserID(c.Request.Context(), id)
	}
	recordAccessChange(c, "user", id, previous.RoleIDs, in.RoleIDs)
	httpx.Success(c, gin.H{"id": id})
}

// UpdateNotes rejects any extra fields before invoking the account service.
func (h *AdminUserHandler[K]) UpdateNotes(c *gin.Context) {
	id, ok := roleResourceID(c)
	if !ok {
		return
	}
	var in NoteInput
	if httpx.BindJSONStrict(c, &in) != nil || in.Notes == nil {
		httpx.BadRequest(c, "Only notes may be supplied")
		return
	}
	_, err := h.adminService.UpdateUser(c.Request.Context(), id, &identity.UpdateUserInput{Notes: in.Notes, ActorAdminID: adminID(c)})
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	httpx.Success(c, gin.H{"id": id})
}

// AdminDataPermissions returns the independent disclosure controls for tool consent.
func AdminDataPermissions() []PermissionOption { return slices.Clone(dataPermissions) }

// recordAccessChange publishes only identifiers. The version check on the
// write ensures that the observed state was still current at commit.
func recordAccessChange[T comparable](c *gin.Context, target string, id int64, before, after []T) {
	difference := func(left, right []T) []T {
		result := []T{}
		for _, item := range left {
			if !slices.Contains(right, item) {
				result = append(result, item)
			}
		}
		return result
	}
	c.Set("admin_access_change", gin.H{"target": target, "target_id": id, "added": difference(after, before), "removed": difference(before, after)})
}
