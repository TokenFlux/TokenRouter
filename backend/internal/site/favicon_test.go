package site

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// favicon_test.go verifies ownership, upload validation, and public configuration.
// A ready flag can be shared in HTML, but the PNG bytes belong to the image route.

// TestFaviconValidation rejects incorrect media and damaged payloads before persistence.
func TestFaviconValidation(t *testing.T) {
	valid := pngDataURL(t, 192, 192)
	for _, value := range []string{
		"",
		strings.Replace(valid, "image/png", "image/jpeg", 1),
		faviconPrefix + strings.Repeat("a", base64.StdEncoding.EncodedLen(faviconMaxBytes)+4),
		valid[:len(faviconPrefix)+96],
		faviconPrefix + "invalid!",
		pngDataURL(t, 192, 191),
	} {
		raw, err := json.Marshal(value)
		require.NoError(t, err)
		values := map[string]string{SettingKeySiteLogo: "/logo.svg"}
		require.Error(t, prepareFavicon(settings.Fields{SettingKeySiteFavicon: raw}, nil, values))
		require.NotContains(t, values, SettingKeySiteFavicon)
	}
}

// TestFaviconPublication ties the injected flag and image to a single saved logo.
func TestFaviconPublication(t *testing.T) {
	encoded := pngDataURL(t, 192, 192)
	raw, err := json.Marshal(encoded)
	require.NoError(t, err)
	change, err := SettingsParticipant().Prepare(t.Context(), settings.Fields{
		SettingKeySiteLogo:    json.RawMessage(`"/custom.svg"`),
		SettingKeySiteFavicon: raw,
	}, nil)
	require.NoError(t, err)
	values := homeTextSource(change.Values)
	service := NewPublicService(values, timezone.NewCalendar(time.UTC), "UTC")
	require.NotContains(t, PublicInputKeys(), SettingKeySiteFavicon)
	require.NotContains(t, PublicValueKeys(), SettingKeySiteFavicon)
	require.Contains(t, PublicInputKeys(), settingKeyFaviconSource)
	require.Contains(t, PublicValueKeys(), settingKeyFaviconSource)
	public, err := service.GetPublicSettings(t.Context())
	require.NoError(t, err)
	require.True(t, public.SiteFaviconReady)
	injection, err := service.GetPublicSettingsForInjection(t.Context())
	require.NoError(t, err)
	result, err := json.Marshal(injection)
	require.NoError(t, err)
	require.Contains(t, string(result), `"site_favicon_ready":true`)
	require.NotContains(t, string(result), encoded)
	require.NotContains(t, string(result), settingKeyFaviconSource)
	values[SettingKeySiteLogo] = "/other.svg"
	require.False(t, FaviconReady(values))
	_, err = service.GetCustomFavicon(t.Context())
	require.Error(t, err)
}
