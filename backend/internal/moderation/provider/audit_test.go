package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// audit_test.go checks bounded 2xx decoding and shared client construction in
// AuditClient.

// TestAuditClientRejectsOversizedResponse verifies 2xx responses exceeding
// maxModerationAuditResponseBytes are rejected with a size-limit error, while
// valid responses within the cap decode through NewAuditClient and zero-value
// AuditClient instances.
func TestAuditClientRejectsOversizedResponse(t *testing.T) {
	oversized := `{"results":[{"flagged":false}]}` + strings.Repeat(" ", maxModerationAuditResponseBytes)
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(oversized))
	}))
	defer bigSrv.Close()

	var out map[string]any
	status, _, err := NewAuditClient().Execute(context.Background(), bigSrv.URL, "sk-test", []byte(`{}`), func() (string, error) {
		return "", nil
	}, &out)
	require.Equal(t, http.StatusOK, status)
	require.Error(t, err)
	require.Contains(t, err.Error(), "exceeds")

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer okSrv.Close()

	var zeroOut map[string]bool
	status, _, err = (&AuditClient{}).Execute(context.Background(), okSrv.URL, "sk-test", []byte(`{}`), func() (string, error) {
		return "", nil
	}, &zeroOut)
	require.Equal(t, http.StatusOK, status)
	require.NoError(t, err)
	require.True(t, zeroOut["ok"])
}
