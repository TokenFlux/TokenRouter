package site

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
)

// public_test.go verifies that public settings and HTML injection expose only
// their defined presentation fields. The source deliberately includes private
// metrics settings, so serialization must not leak controls or the deployment's
// persistent identifier even if an input source supplies a wider map.

// metricsInputSource supplies private settings to exercise the public output whitelist.
type metricsInputSource struct{}

// LoadSitePublicInputs returns reporting settings alongside their private instance identifier.
func (metricsInputSource) LoadSitePublicInputs(context.Context) (PublicInputs, error) {
	return PublicInputs{Values: map[string]string{
		"bstats_enabled":       "true",
		"bstats_log_sent_data": "true",
		"bstats_server_uuid":   "private-instance-identifier",
	}}, nil
}

// PublicVersion returns the non-sensitive build value expected by public injection.
func (metricsInputSource) PublicVersion() string { return "test-version" }

// TestPublicSettingsExcludeMetricsIdentity supplies private bStats keys through
// the public source. Both ordinary API output and embedded HTML settings must
// omit the controls and persistent instance identifier from serialized data.
func TestPublicSettingsExcludeMetricsIdentity(t *testing.T) {
	service := NewPublicService(metricsInputSource{}, timezone.NewCalendar(time.UTC), "UTC")
	public, err := service.GetPublicSettings(context.Background())
	require.NoError(t, err)
	injection, err := service.GetPublicSettingsForInjection(context.Background())
	require.NoError(t, err)
	for _, output := range []any{public, injection} {
		encoded, err := json.Marshal(output)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), "bstats")
		require.NotContains(t, string(encoded), "private-instance-identifier")
	}
}

// TestPublicEndpointList verifies that injected and fetched endpoint lists
// retain order and identity and distinguish unavailable data from an empty list.
func TestPublicEndpointList(t *testing.T) {
	const list = `[{"id":"x","name":"West","endpoint":"/proxy/v1","description":""},{"id":"y","name":"East","endpoint":"/proxy/v1","description":""}]`
	for _, tc := range []struct {
		raw  string // persisted representation
		want string // public JSON
	}{
		{"", "[]"}, {"[]", "[]"}, {"null", "null"}, {"[", "null"}, {list, list},
	} {
		service := NewPublicService(homeTextSource{SettingKeyAPIEndpoints: tc.raw}, timezone.NewCalendar(time.UTC), "UTC")
		public, err := service.GetPublicSettings(t.Context())
		require.NoError(t, err)
		items, err := json.Marshal(public.APIEndpoints)
		require.NoError(t, err)
		require.JSONEq(t, tc.want, string(items))
		injected, err := service.GetPublicSettingsForInjection(t.Context())
		require.NoError(t, err)
		data, err := json.Marshal(injected)
		require.NoError(t, err)
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(data, &fields))
		require.JSONEq(t, tc.want, string(fields["api_endpoints"]))
		require.NotContains(t, fields, "api_base_url")
		require.NotContains(t, fields, "custom_endpoints")
	}
}

// LoadSiteShareImage leaves this text-only fixture without an uploaded cover.
func (metricsInputSource) LoadSiteShareImage(context.Context) (string, error) { return "", nil }

// LoadSiteFavicon leaves the fixture on the bundled icon.
func (metricsInputSource) LoadSiteFavicon(context.Context) (map[string]string, error) {
	return nil, nil
}
