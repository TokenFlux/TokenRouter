package usage

import (
	"context"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// export_access.go binds a CSV to the actor and disclosure rights used to
// produce it. Browser tickets do not carry the original authenticated context.

// ExportVisibility records which restricted columns may have been emitted.
// Nil visibility on an older task means all columns may be present.
type ExportVisibility struct {
	IP      bool `json:"ip"`
	Costs   bool `json:"costs"`
	Details bool `json:"details"`
}

// ExportAccess limits administrative jobs and browser-ticket redemption.
type ExportAccess struct {
	UserID    int64
	Version   int64
	Columns   ExportVisibility
	CanIssue  bool
	CanCreate bool
}

type exportAccessKey struct{}

// ExportToolGrant identifies a credential without including its secret in a ticket.
type ExportToolGrant struct {
	Source  string `json:"source"`
	ID      int64  `json:"id"`
	Version int64  `json:"version"`
}

type exportToolKey struct{}

// WithExportAccess transfers the checked credential scope into the export use case.
func WithExportAccess(ctx context.Context, a ExportAccess) context.Context {
	return context.WithValue(ctx, exportAccessKey{}, a)
}

func exportAccess(ctx context.Context) *ExportAccess {
	a, ok := ctx.Value(exportAccessKey{}).(ExportAccess)
	if !ok {
		return nil
	}
	return &a
}

func (a *ExportAccess) permits(task *UsageExportTask) bool {
	if a == nil {
		return true
	}
	v := task.Filters.Visibility
	return a.UserID == task.CreatedBy && v != nil && (!v.IP || a.Columns.IP) && (!v.Costs || a.Columns.Costs) && (!v.Details || a.Columns.Details)
}

func (s *UsageExportService) authorizeExport(ctx context.Context, uid int64, version int64, task *UsageExportTask) (context.Context, error) {
	if s.ResolveAdminAccess == nil {
		return ctx, nil
	}
	a, err := s.ResolveAdminAccess(ctx, uid)
	if err != nil {
		return ctx, err
	}
	if a == nil {
		if task == nil && version != 0 {
			return ctx, apperror.Forbidden("EXPORT_ACCESS_CHANGED", "Export access has changed")
		}
		return ctx, nil
	}
	if task != nil {
		if !a.CanCreate || !a.permits(task) {
			return ctx, apperror.Forbidden("EXPORT_ACCESS_CHANGED", "Export permission changed")
		}
	} else if !a.CanIssue || a.Version != version {
		return ctx, apperror.Forbidden("EXPORT_ACCESS_CHANGED", "Export permission changed")
	}
	return WithExportAccess(ctx, *a), nil
}

// WithExportTool binds a download ticket to the current MCP grant revision.
func WithExportTool(ctx context.Context, grant ExportToolGrant) context.Context {
	return context.WithValue(ctx, exportToolKey{}, grant)
}

func exportTool(ctx context.Context) *ExportToolGrant {
	g, ok := ctx.Value(exportToolKey{}).(ExportToolGrant)
	if !ok {
		return nil
	}
	return &g
}
