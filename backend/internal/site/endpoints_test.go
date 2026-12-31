package site

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/pkg/locale"
	"github.com/TokenFlux/TokenRouter/internal/site/content"
)

// endpoints_test.go checks accepted destinations and the separation between
// editable and publicly resolved API endpoint data.

// TestAPIEndpointURLs covers the URL grammar used by migration and browser setup.
func TestAPIEndpointURLs(t *testing.T) {
	for _, value := range []string{"https://api.example.com/v1", "http://127.0.0.1:8080", "https://[::1]:9443/proxy", "/", "/proxy/v1beta", "/path%20name"} {
		require.True(t, validEndpointURL(value), value)
	}
	for _, value := range []string{"", "abc", "api.example/v1", "//host/v1", "/\\other", "/a b", "/bad%xx", "/v1?", "/v1#", "/a%0a", "https://", "https://:80", "https://a:65536", "https://[no]", "https://user:pass@example.com", "https://a/?token=bad", "file:///v1"} {
		require.False(t, validEndpointURL(value), value)
	}
}

// TestAPIEndpointIdentityAndLocalization verifies the full historical capacity,
// stable IDs, and removal of editor-only translation metadata on public reads.
func TestAPIEndpointIdentityAndLocalization(t *testing.T) {
	rows := make([]content.APIEndpoint, 11)
	for i := range rows {
		rows[i] = content.APIEndpoint{Name: "Route", Endpoint: " /v1 "}
	}
	en := "en"
	copy := locale.Original(content.EndpointCopy{Name: "Route"})
	copy.SourceLocale = &en
	copy.SourceRevision = 1
	copy.Translations["zh-Hans"] = locale.Translation[content.EndpointCopy]{Value: content.EndpointCopy{Name: "线路", Description: "可用"}, SourceRevision: 1}
	rows[0].Localization = &locale.Update[content.EndpointCopy]{Content: copy}
	raw, err := EncodeAPIEndpoints(rows)
	require.NoError(t, err)
	localized := publicEndpoints(raw, "zh-Hans")
	require.Len(t, localized, 11)
	require.NotEqual(t, localized[0].ID, localized[1].ID)
	require.Equal(t, "/v1", localized[0].Endpoint)
	require.Equal(t, "线路", localized[0].Name)
	require.Equal(t, "可用", localized[0].Description)
	require.Nil(t, localized[0].Localization)
	require.NotNil(t, ParseAPIEndpoints(raw)[0].Localization)
	public, err := json.Marshal(localized)
	require.NoError(t, err)
	require.NotContains(t, string(public), "translations")
	_, err = EncodeAPIEndpoints(append(rows, content.APIEndpoint{Name: "Over", Endpoint: "/"}))
	require.Error(t, err)
}
