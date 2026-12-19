package dto

import (
	"encoding/json"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/site/content"
)

// navigation.go parses public navigation responses and filters
// administrator-only menu entries.
// Public navigation retains stable entry IDs while selecting display text for
// menus, endpoints, and footer links. The response mapper excludes admin-only
// menu entries, and featured model IDs remain a plain JSON string list.

// ParseHomeFeaturedModels parses the JSON list of home page model IDs.
// Blank, empty-array, or malformed input returns an empty slice. A successful
// JSON null returns nil, so callers can retain that distinction when encoding.
func ParseHomeFeaturedModels(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" {
		return []string{}
	}
	var models []string
	// A malformed model list leaves the home-page feature list empty; partial
	// decoder output is discarded so the response contains a usable string collection.
	if err := json.Unmarshal([]byte(raw), &models); err != nil {
		return []string{}
	}
	return models
}

// ParseUserVisibleMenuItems returns menus whose visibility differs from literal admin.
// It retains entry order and every other visibility value, including empty
// values. This exclusion matches site.Pages.ImagePath for public page images;
// Markdown reads separately consider the authenticated caller's administrator role.
func ParseUserVisibleMenuItems(raw string) []content.CustomMenuItem {
	items := content.ParseMenus(raw)
	filtered := make([]content.CustomMenuItem, 0, len(items))
	for _, item := range items {
		if item.Visibility != "admin" {
			filtered = append(filtered, item)
		}
	}
	return filtered
}
