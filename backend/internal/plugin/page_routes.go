package plugin

import (
	"context"
	"strings"

	"github.com/TokenFlux/TokenRouter/plugin-sdk/go/manifest"
)

// page_routes.go separates immutable page identity from site-specific routing.
// A component owns one exact URL. A document also owns every descendant so that
// its client router can resolve deep links without a new host deployment.

// PageLocation persists an administrator's mount and redirect choices across releases.
type PageLocation struct {
	Path    string   `json:"path,omitempty"`    // empty selects the manifest default
	Aliases []string `json:"aliases,omitempty"` // previous addresses retained by the operator
}

// PageRoute represents one primary path or one direct redirect to its current owner.
type PageRoute struct {
	Page   manifest.Page // verified entry including its authorization scope
	Path   string        // normalized incoming path, without a trailing slash
	Target string        // canonical current path
}

// pageOwner identifies an enabled page in the same publication as its package.
type pageOwner struct {
	id    string    // installation identity
	route PageRoute // active address
}

// setLoaded updates the lookup index under the caller's publication lock. No
// request needs to sort or enumerate all releases to rule out a plugin route.
func (m *Manager) setLoaded(id string, next Loaded) {
	if previous, ok := m.loaded[id]; ok {
		for _, r := range previous.Installation.PageRoutes() {
			delete(m.pageIndex, r.Path)
		}
	}
	if next.Installation == nil {
		delete(m.loaded, id)
		return
	}
	m.loaded[id] = next
	if !next.Installation.Enabled {
		return
	}
	if m.pageIndex == nil {
		m.pageIndex = make(map[string]pageOwner)
	}
	for _, r := range next.Installation.PageRoutes() {
		m.pageIndex[r.Path] = pageOwner{id: id, route: r}
	}
}

// ResolvePage matches an exact address or an application ancestor and captures
// its verified package under one lock, even when an administrator changes paths.
func (m *Manager) ResolvePage(address string) (Loaded, PageRoute, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for key := address; key != ""; {
		if owner, ok := m.pageIndex[key]; ok && owner.route.Matches(address) {
			return m.loaded[owner.id], owner.route, true
		}
		last := strings.LastIndexByte(key, '/')
		if last <= 0 {
			break
		}
		key = key[:last]
	}
	return Loaded{}, PageRoute{}, false
}

// PagePath resolves a page URL, retaining original extension URLs for legacy declarations.
func (i *Installation) PagePath(page manifest.Page) string {
	if value := i.PageLocations[page.ID].Path; value != "" {
		return strings.TrimSuffix(value, "/")
	}
	if page.Mount != "" {
		return strings.TrimSuffix(page.Mount, "/")
	}
	if page.Document != "" {
		return "/apps/" + i.PluginID + "/" + page.ID
	}
	prefix := "/ext/"
	switch page.Audience {
	case "admin":
		prefix = "/admin/ext/"
	case "public":
		prefix = "/public/ext/"
	}
	return strings.TrimSuffix(prefix+i.PluginID+"/"+page.Path, "/")
}

// PageRoutes enumerates only current page identities. Removed pages cannot keep
// serving redirects, and a restored snapshot still uses its installation settings.
func (i *Installation) PageRoutes() []PageRoute {
	if i == nil || i.Manifest == nil || i.Manifest.Frontend == nil {
		return nil
	}
	var result []PageRoute
	for _, page := range i.Manifest.Frontend.Pages {
		target := i.PagePath(page)
		result = append(result, PageRoute{Page: page, Path: target, Target: target})
		for _, alias := range i.PageLocations[page.ID].Aliases {
			result = append(result, PageRoute{Page: page, Path: alias, Target: target})
		}
	}
	return result
}

// Matches compares complete segments, so /farm never captures /farmers.
func (r PageRoute) Matches(path string) bool {
	return r.Path == path || (r.Page.Document != "" && strings.HasPrefix(path, r.Path+"/"))
}

// ReserveSitePaths adds server route families after the application router is assembled.
func (m *Manager) ReserveSitePaths(paths []string) {
	m.routesMu.Lock()
	defer m.routesMu.Unlock()
	for _, p := range paths {
		root, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
		m.siteRoots[root] = true
	}
}

// checkPageRoutes rejects ambiguous ownership across all audiences, including
// hidden administrator pages. Callers hold routesMu until their save completes.
// @project-doc docs/architecture/plugin_system.md#page_routes
func (m *Manager) checkPageRoutes(item *Installation, others []Installation) error {
	routes := item.PageRoutes()
	for n, r := range routes {
		root, _, _ := strings.Cut(strings.TrimPrefix(r.Path, "/"), "/")
		custom := r.Page.Mount != "" || item.PageLocations[r.Page.ID].Path != "" || r.Path != r.Target
		if custom && !builtinPagePath(item, r) && (!manifest.ValidMount(r.Path) || m.siteRoots[root]) {
			return routeConflict(r.Path, "TokenRouter")
		}
		for _, existing := range routes[:n] {
			if existing.Matches(r.Path) || r.Matches(existing.Path) {
				return routeConflict(r.Path, item.PluginID)
			}
		}
		for j := range others {
			other := &others[j]
			if other.PluginID == item.PluginID {
				continue
			}
			for _, existing := range other.PageRoutes() {
				if existing.Matches(r.Path) || r.Matches(existing.Path) {
					return routeConflict(r.Path, other.PluginID)
				}
			}
		}
	}
	return nil
}

// builtinPagePath allows retaining a prior canonical extension address as an alias.
func builtinPagePath(item *Installation, r PageRoute) bool {
	page := r.Page
	page.Mount = ""
	return (&Installation{PluginID: item.PluginID}).PagePath(page) == r.Path
}

// routeConflict reports the occupied address and its owner for the installation editor.
func routeConflict(path, owner string) error {
	return ErrPageConflict.WithMetadata(map[string]string{"path": path, "owner": owner})
}

// savePages serializes only the ownership check and durable transition. The
// single-instance host retains per-plugin locks for downloads and child startup.
func (m *Manager) savePages(ctx context.Context, item *Installation) error {
	m.routesMu.Lock()
	defer m.routesMu.Unlock()
	if len(item.PageRoutes()) > 0 {
		all, err := m.store.List(ctx)
		if err != nil {
			return err
		}
		for _, loaded := range m.Snapshots() {
			all = append(all, *loaded.Installation)
		}
		for _, old := range m.restoring {
			all = append(all, *old)
		}
		if err = m.checkPageRoutes(item, all); err != nil {
			return err
		}
	}
	return m.store.Save(ctx, item)
}

// retainRoutes protects the previous URL set while a new process proves readiness.
func (m *Manager) retainRoutes(item *Installation) func() {
	m.routesMu.Lock()
	m.restoring[item.PluginID] = item
	m.routesMu.Unlock()
	return func() {
		m.routesMu.Lock()
		delete(m.restoring, item.PluginID)
		m.routesMu.Unlock()
	}
}

// SetPageLocation edits one entry under its stable ID. Old aliases target that
// ID rather than another address, preventing chains when an entry is renamed.
func (s *Service) SetPageLocation(ctx context.Context, id, pageID, path string, keep bool, actor int64) error {
	return s.manager.locked(ctx, id, func() error {
		item, err := s.manager.store.Get(ctx, id)
		if err != nil {
			return err
		}
		if path != "" && !manifest.ValidMount(path) {
			return ErrInvalidArgument
		}
		for _, r := range item.PageRoutes() {
			if r.Page.ID != pageID || r.Path != r.Target {
				continue
			}
			if item.PageLocations == nil {
				item.PageLocations = make(map[string]PageLocation)
			}
			old := item.PageLocations[pageID]
			current := PageLocation{Path: strings.TrimSuffix(path, "/")}
			item.PageLocations[pageID] = current
			next := item.PagePath(r.Page)
			if keep {
				for _, alias := range old.Aliases {
					if alias != next {
						current.Aliases = append(current.Aliases, alias)
					}
				}
				if r.Path != next {
					current.Aliases = append(current.Aliases, r.Path)
				}
			}
			item.PageLocations[pageID] = current
			item.UpdatedBy = &actor
			if err = s.manager.savePages(ctx, item); err != nil {
				return err
			}
			return s.manager.syncLocked(ctx, id)
		}
		return ErrRouteNotFound
	})
}
