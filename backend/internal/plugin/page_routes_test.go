package plugin

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/plugin-sdk/go/manifest"
)

// page_routes_test.go checks the same reservations used by installation, administration and rollback.

// TestPageRoutesRetainRedirectsAcrossMoves also exercises the explicit release option.
func TestPageRoutesRetainRedirectsAcrossMoves(t *testing.T) {
	m, s, store, _, _ := managerFixture(t, 2)
	item := managerInstallation(t, "test.pages", true)
	item.Manifest.Frontend = &manifest.Frontend{Pages: []manifest.Page{{ID: "farm", Audience: "public", Mount: "/farm/", Document: "frontend/index.html", Title: manifest.LocalizedText{"en": "Farm"}}}}
	require.NoError(t, m.savePages(t.Context(), item))
	require.NoError(t, m.Sync(t.Context(), item.PluginID))
	for _, addr := range []string{"/garden/", "/orchard"} {
		require.NoError(t, s.SetPageLocation(t.Context(), item.PluginID, "farm", addr, true, 1))
	}
	saved, err := store.Get(t.Context(), item.PluginID)
	require.NoError(t, err)
	require.Len(t, saved.PageRoutes(), 3)
	for _, r := range saved.PageRoutes() {
		require.Equal(t, "/orchard", r.Target)
	}
	require.Equal(t, []string{"/farm", "/garden"}, saved.PageLocations["farm"].Aliases)
	require.ErrorIs(t, s.SetPageLocation(t.Context(), item.PluginID, "farm", "/login", false, 1), ErrPageConflict)
	loaded, _ := m.Snapshot(item.PluginID)
	require.Equal(t, "/orchard", loaded.Installation.PageRoutes()[0].Path)
	require.NoError(t, s.SetPageLocation(t.Context(), item.PluginID, "farm", "", false, 1))
	loaded, _ = m.Snapshot(item.PluginID)
	require.Len(t, loaded.Installation.PageRoutes(), 1)
	require.Equal(t, "/farm", loaded.Installation.PageRoutes()[0].Path)
}

// TestPageRouteReservationsRace checks that simultaneous conflicting installations have one owner.
func TestPageRouteReservationsRace(t *testing.T) {
	m, _, _, _, _ := managerFixture(t, 2)
	install := func(id, path string, doc bool) *Installation {
		item := managerInstallation(t, id, true)
		page := manifest.Page{ID: "home", Audience: "user", Mount: path, Title: manifest.LocalizedText{"en": "Home"}}
		if doc {
			page.Document = "frontend/index.html"
		}
		item.Manifest.Frontend = &manifest.Frontend{Entry: "frontend/main.js", Pages: []manifest.Page{page}}
		return item
	}
	a, b := install("test.example", "/farm", true), install("test.other", "/farm/history", false)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, candidate := range []*Installation{a, b} {
		wg.Go(func() { errs <- m.savePages(t.Context(), candidate) })
	}
	wg.Wait()
	first, second := <-errs, <-errs
	if first == nil {
		first, second = second, first
	}
	require.ErrorIs(t, first, ErrPageConflict)
	require.NoError(t, second)
	require.NoError(t, m.savePages(t.Context(), install("test.unique", "/farmers", true)))
	require.ErrorIs(t, m.savePages(t.Context(), install("test.custom", "/custom/example", false)), ErrPageConflict)
}

// TestResolvePageUsesPublishedPaths verifies that disabling a plugin and
// replacing its default URL also retires the in-memory address lookup.
func TestResolvePageUsesPublishedPaths(t *testing.T) {
	manager, service, store, _, _ := managerFixture(t, 1)
	item := managerInstallation(t, "test.site", true)
	item.Manifest.Frontend = &manifest.Frontend{Pages: []manifest.Page{{ID: "site", Audience: "user", Document: "frontend/app/index.html", Mount: "/site", Title: manifest.LocalizedText{"en": "Demo"}}}}
	require.NoError(t, store.Save(t.Context(), item))
	require.NoError(t, manager.Sync(t.Context(), item.PluginID))
	_, r, ok := manager.ResolvePage("/site/a/child")
	require.True(t, ok)
	require.Equal(t, "/site", r.Target)
	require.NoError(t, service.SetPageLocation(t.Context(), item.PluginID, "site", "/new-path", true, 7))
	_, r, ok = manager.ResolvePage("/site/a/child")
	require.True(t, ok)
	require.Equal(t, "/new-path", r.Target)
	_, err := service.Disable(t.Context(), item.PluginID, 7)
	require.NoError(t, err)
	_, _, ok = manager.ResolvePage("/new-path")
	require.False(t, ok)
	_, _, ok = manager.ResolvePage("/site")
	require.False(t, ok)
}
