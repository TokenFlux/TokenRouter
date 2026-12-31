package site

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/TokenFlux/TokenRouter/internal/site/content"
)

// endpoints.go owns the ordered API endpoint list shared by the settings
// editor, public API and injected browser configuration. IDs follow entries
// through reordering, including entries with the same name or address.

// The previous site configuration could hold one standalone URL and ten named entries.
const maxAPIEndpoints = 11

var (
	// Endpoint IDs are stable across renaming and reordering.
	endpointID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,32}$`)
	// Browser URLs must identify a host directly, without escaped authorities.
	endpointHost = regexp.MustCompile(`^[\pL\pN_.-]+$`)
)

// validateEndpointCopy checks both original and translated endpoint copy.
func validateEndpointCopy(c content.EndpointCopy) error {
	if strings.TrimSpace(c.Name) == "" {
		return errors.New("name is required")
	}
	if utf8.RuneCountInString(c.Name) > 50 {
		return errors.New("name is too long (max 50 characters)")
	}
	if utf8.RuneCountInString(c.Description) > 200 {
		return errors.New("description is too long (max 200 characters)")
	}
	return nil
}

// validEndpointURL excludes ambiguous browser authority forms and URL parts
// that would be lost or change meaning when appending a client protocol path.
// @project-doc docs/interfaces/configuration.md#site_link_addresses
func validEndpointURL(value string) bool {
	if value == "" || strings.ContainsAny(value, "\\?#") || strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		return false
	}
	u, err := url.Parse(value)
	if err != nil || u.User != nil || strings.IndexFunc(u.Path, unicode.IsControl) >= 0 {
		return false
	}
	if strings.HasPrefix(value, "/") {
		return !strings.HasPrefix(value, "//")
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if strings.HasPrefix(u.Host, "[") {
		addr, err := netip.ParseAddr(u.Hostname())
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return false
		}
	} else if !endpointHost.MatchString(u.Hostname()) {
		return false
	}
	if port := u.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return false
		}
	}
	return true
}

// validateEndpoints only assigns missing IDs on writes. Readers must never
// invent a new identity or expose a partial list on malformed storage.
func validateEndpoints(items []content.APIEndpoint, writing bool) error {
	if items == nil {
		return errors.New("API endpoints must be an array")
	}
	if len(items) > maxAPIEndpoints {
		return fmt.Errorf("too many API endpoints (max %d)", maxAPIEndpoints)
	}
	seen := make(map[string]bool, len(items))
	for i := range items {
		item := &items[i]
		if err := validateEndpointCopy(content.EndpointCopy{Name: item.Name, Description: item.Description}); err != nil {
			return fmt.Errorf("API endpoint %d: %w", i+1, err)
		}
		if len(item.Endpoint) > 2048 {
			return fmt.Errorf("API endpoint %d: URL is too long (max 2048 bytes)", i+1)
		}
		item.Endpoint = strings.TrimSpace(item.Endpoint)
		if !validEndpointURL(item.Endpoint) {
			return fmt.Errorf("API endpoint %d: expected an HTTP(S) URL or a site-relative path", i+1)
		}
		if writing && item.ID == "" {
			item.ID = rand.Text()
		}
		if !endpointID.MatchString(item.ID) || seen[item.ID] {
			return fmt.Errorf("API endpoint %d: invalid or duplicate ID", i+1)
		}
		seen[item.ID] = true
		item.Resolution = nil
	}
	return nil
}

// EncodeAPIEndpoints validates an explicit replacement and encodes it for the
// settings participant. The caller owns the submitted slice.
func EncodeAPIEndpoints(items []content.APIEndpoint) (string, error) {
	if err := validateEndpoints(items, true); err != nil {
		return "", err
	}
	data, err := json.Marshal(items)
	return string(data), err
}

// ParseAPIEndpoints returns an empty array for an unconfigured site and nil for
// malformed stored data. Only a confirmed empty list permits a site URL fallback.
func ParseAPIEndpoints(raw string) []content.APIEndpoint {
	if raw == "" {
		return []content.APIEndpoint{}
	}
	var items []content.APIEndpoint
	if json.Unmarshal([]byte(raw), &items) != nil || validateEndpoints(items, false) != nil {
		return nil
	}
	return items
}

// publicEndpoints resolves display text once for both public transports and
// removes all editor content before returning the list.
func publicEndpoints(raw, code string) []content.APIEndpoint {
	items := ParseAPIEndpoints(raw)
	for i := range items {
		item := &items[i]
		if item.Localization != nil {
			copy, resolution := item.Localization.Resolve(code)
			item.Name, item.Description = copy.Name, copy.Description
			item.Resolution = &resolution
			item.Localization = nil
		}
	}
	return items
}
