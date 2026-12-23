package site

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"image/png"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// favicon.go binds the browser-rendered PNG to the exact logo saved with it.
// The source digest lets public settings select a link without loading the PNG.
// A stale derivative must never advertise a previous brand after a logo change.

const (
	// The source key is derived by the site participant and is never client writable.
	SettingKeySiteFavicon   = "site_favicon"
	settingKeyFaviconSource = "site_favicon_source"

	// An uncompressed RGBA canvas takes 144 KiB before PNG framing.
	faviconSize     = 192
	faviconMaxBytes = 192 << 10
	faviconPrefix   = "data:image/png;base64,"
)

// prepareFavicon publishes a derivative with its source, or retires a stale one.
// Legacy clients that resend an unchanged logo need not upload its PNG again.
// @project-doc docs/interfaces/configuration.md#site_favicon
func prepareFavicon(input settings.Fields, current, values map[string]string) error {
	logo, sent := values[SettingKeySiteLogo]
	raw, uploaded := input[SettingKeySiteFavicon]
	if !uploaded {
		if sent && logo != current[SettingKeySiteLogo] {
			values[SettingKeySiteFavicon] = ""
			values[settingKeyFaviconSource] = ""
		}
		return nil
	}

	var encoded string
	if !sent || strings.TrimSpace(logo) == "" || json.Unmarshal(raw, &encoded) != nil {
		return apperror.BadRequest("INVALID_FAVICON", "Submit the favicon with its site logo.")
	}
	data, err := decodeFavicon(encoded)
	if err != nil {
		return err
	}
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		return apperror.BadRequest("INVALID_FAVICON", "The favicon PNG is damaged.")
	}
	values[SettingKeySiteFavicon] = encoded
	values[settingKeyFaviconSource] = faviconSource(logo)
	return nil
}

// decodeFavicon bounds the encoded input and checks dimensions before pixel decoding.
func decodeFavicon(encoded string) ([]byte, error) {
	invalid := apperror.BadRequest("INVALID_FAVICON", "Expected a 192 by 192 PNG up to 192 KiB.")
	payload, ok := strings.CutPrefix(encoded, faviconPrefix)
	if !ok || len(payload) > base64.StdEncoding.EncodedLen(faviconMaxBytes) {
		return nil, invalid
	}
	data, err := base64.StdEncoding.Strict().DecodeString(payload)
	if err != nil || len(data) > faviconMaxBytes {
		return nil, invalid
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != faviconSize || cfg.Height != faviconSize {
		return nil, invalid
	}
	return data, nil
}

// FaviconReady checks whether the stored derivative belongs to this custom logo.
func FaviconReady(values map[string]string) bool {
	source := values[settingKeyFaviconSource]
	return source != "" && source == faviconSource(values[SettingKeySiteLogo])
}

// faviconSource identifies the original logo independently of the rendered PNG.
func faviconSource(logo string) string {
	digest := sha256.Sum256([]byte(logo))
	return hex.EncodeToString(digest[:])
}

// GetCustomFavicon returns nil for unbranded sites and a not-found error
// while the configured logo is waiting for its PNG.
func (s *PublicService) GetCustomFavicon(ctx context.Context) ([]byte, error) {
	values, err := s.source.LoadSiteFavicon(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(values[SettingKeySiteLogo]) == "" {
		return nil, nil
	}
	if !FaviconReady(values) {
		return nil, apperror.NotFound("FAVICON_NOT_FOUND", "The site favicon is not ready.")
	}
	data, err := decodeFavicon(values[SettingKeySiteFavicon])
	if err != nil {
		return nil, apperror.InternalServer("INVALID_STORED_FAVICON", "The stored favicon is invalid.")
	}
	return data, nil
}
