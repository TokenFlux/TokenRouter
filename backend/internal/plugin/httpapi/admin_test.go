package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/plugin"
)

// storageFixture binds storage to one test installation without starting its process.
type storageFixture struct {
	plugin.InstallationStore                  // unused version and configuration operations
	snapshot                 plugin.KVStorage // last persisted counters and limits
	actor                    int64            // administrator from the step-up protected request
}

// Get resolves only the registered fixture identity.
func (s *storageFixture) Get(_ context.Context, id string) (*plugin.Installation, error) {
	if id != "test.storage" {
		return nil, plugin.ErrPluginNotFound
	}
	return &plugin.Installation{PluginID: id}, nil
}

// KVStorage returns an independent copy of the persisted counters.
func (s *storageFixture) KVStorage(context.Context, string) (plugin.KVStorage, error) {
	return s.snapshot, nil
}

// SetKVQuota records the authenticated administrator without changing usage.
func (s *storageFixture) SetKVQuota(_ context.Context, _ string, quota plugin.KVQuota, actor int64) (plugin.KVStorage, error) {
	s.actor = actor
	s.snapshot.KVQuota = quota
	return s.snapshot, nil
}

// TestInstallationResponseExcludesConfigurationAndPaths serializes a domain record containing synthetic plaintext, ciphertext, and filesystem locations.
// The administrative projection exposes none of these internal representations, including those in the rollback snapshot.
func TestInstallationResponseExcludesConfigurationAndPaths(t *testing.T) {
	item := &plugin.Installation{
		PluginID:        "test.plugin",
		LocalDirectory:  "/private/dev",
		VersionSnapshot: plugin.VersionSnapshot{Version: "1.0.0", Config: map[string]any{"private": "plaintext-value"}, SecretConfig: "ciphertext-value"},
		Previous:        &plugin.VersionSnapshot{Version: "0.9.0", SecretConfig: "old-ciphertext"},
	}
	data, err := json.Marshal(installationDTO(item, plugin.Status{State: plugin.StateStopped}))
	require.NoError(t, err)
	for _, private := range []string{"/private/dev", "plaintext-value", "ciphertext-value", "old-ciphertext", "secret_config"} {
		require.NotContains(t, string(data), private)
	}
	require.Contains(t, string(data), "0.9.0")
}

// TestMalformedConfigurationDoesNotEchoSecretBytes supplies malformed and trailing JSON with synthetic secret content.
// Parser diagnostics remain generic and never include submitted values in the error response.
func TestMalformedConfigurationDoesNotEchoSecretBytes(t *testing.T) {
	for _, body := range []string{`{"values":{"color":secret-input}}`, `{"values":{"color":"secret-input"}} {}`} {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/plugins/test.plugin/config", strings.NewReader(body))
		var input ConfigInput
		require.False(t, decodeBody(ctx, &input))
		require.NotContains(t, recorder.Body.String(), "secret-input")
	}
}

// TestStorageAdministration validates both ceilings, rejects forged counters,
// and verifies that a ten GiB policy survives the HTTP response round trip.
func TestStorageAdministration(t *testing.T) {
	store := &storageFixture{snapshot: plugin.KVStorage{Bytes: 95, Keys: 3}}
	manager := plugin.NewManager(plugin.ManagerOptions{Enabled: true}, store, nil, nil, nil, nil)
	handler := NewHandler(plugin.NewService(manager, nil, nil, nil), manager, nil, nil)
	router := gin.New()
	RegisterAdminRoutes(router.Group("/api/v1/admin"), handler, func(c *gin.Context) {
		c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 43})
	})
	request := func(method, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, "/api/v1/admin/plugins/test.storage/storage", strings.NewReader(body)))
		return rec
	}
	for _, bad := range []string{`{}`, `{"max_keys":0}`, `{"max_keys":null,"max_bytes":1}`, `{"max_keys":1,"max_bytes":-1}`, `{"max_keys":1,"max_bytes":2,"used_keys":1}`} {
		require.Equal(t, 400, request("PUT", bad).Code, bad)
	}
	require.Zero(t, store.actor)
	saved := request("PUT", `{"max_keys":6000000,"max_bytes":10737418240}`)
	require.Equal(t, 200, saved.Code)
	require.Equal(t, int64(43), store.actor)
	read := request("GET", "")
	require.JSONEq(t, saved.Body.String(), read.Body.String())
	var result struct{ Data plugin.KVStorage }
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &result))
	require.Equal(t, plugin.KVStorage{KVQuota: plugin.KVQuota{MaxKeys: 6_000_000, MaxBytes: 10 << 30}, Keys: 3, Bytes: 95}, result.Data)
	require.Equal(t, 200, request("PUT", `{"max_keys":0,"max_bytes":0}`).Code)
}
