package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/backup"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// emptyBackupSettings supplies absent settings for direct restore password validation scenarios.
type emptyBackupSettings struct{}

// GetValue reports missing fixture settings without requiring a persistent repository.
func (emptyBackupSettings) GetValue(context.Context, string) (string, error) { return "", nil }

// Set accepts fixture writes inertly because these scenarios store no real archive.
func (emptyBackupSettings) Set(context.Context, string, string) error { return nil }

// TestRestorePasswordBoundary calls the handler with missing passwords, absent
// subjects, and rejected or accepted verification. Status and verifier call counts
// must reflect each gate; accepted verification must reach the missing-record service error.
func TestRestorePasswordBoundary(t *testing.T) {
	for _, tc := range []struct {
		// name and body select one direct handler scenario. The request text is bound
		// as supplied so password errors can be observed before service record lookup.
		name, body string // name: validation scenario label; body: request JSON text
		// subject and valid control authentication and password verification independently.
		// An absent subject prevents verification, while valid determines the verifier's returned acceptance result.
		subject, valid bool // subject: supply authentication data; valid: accept supplied password
		// status and calls are compared after handler return. Together they distinguish
		// an early authentication or password rejection from acceptance reaching the missing-record service error.
		status, calls int // status: expected HTTP response; calls: expected verifier invocations
	}{
		{"missing-password", `{}`, true, false, http.StatusBadRequest, 0},
		{"missing-subject", `{"password":"fixture"}`, false, false, http.StatusUnauthorized, 0},
		{"wrong-password", `{"password":"fixture"}`, true, false, http.StatusBadRequest, 1},
		{"valid-password-enters-use-case", `{"password":"fixture"}`, true, true, http.StatusNotFound, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core := backup.New(emptyBackupSettings{}, backup.Options{}, nil, nil, nil, nil, nil)
			defer core.Stop()
			calls := 0
			handler := NewBackupHandler(core, func(ctx context.Context, id int64, password string) (bool, error) {
				calls++
				require.Equal(t, int64(42), id)
				require.Equal(t, "fixture", password)
				return tc.valid, nil
			})
			router := gin.New()
			router.POST("/:id/restore", func(c *gin.Context) {
				if tc.subject {
					authctx.SetPrincipal(c, identity.Principal{UserID: 42, Role: "admin"}, 1, "")
				}
				handler.RestoreBackup(c)
			})
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/fixture/restore", strings.NewReader(tc.body)))
			require.Equal(t, tc.status, response.Code, response.Body.String())
			require.Equal(t, tc.calls, calls)
			if tc.valid {
				require.Contains(t, response.Body.String(), "BACKUP_NOT_FOUND")
			}
		})
	}
}

// TestSanitizeBackupConnectionTestError verifies 4xx ApplicationError messages
// pass through while raw or 5xx errors collapse to the generic fallback.
func TestSanitizeBackupConnectionTestError(t *testing.T) {
	raw := errors.New("dial tcp 10.0.0.9:9000: connection refused secret=abc")
	require.Equal(t, "S3 connection test failed", sanitizeBackupConnectionTestError(raw, "S3 connection test failed"))

	serverErr := apperror.New(apperror.CategoryInternalServer, "INTERNAL", "db password leak")
	require.Equal(t, "storage connection test failed", sanitizeBackupConnectionTestError(serverErr, "storage connection test failed"))

	clientErr := apperror.BadRequest("INVALID_BACKUP_S3_ENDPOINT", "invalid S3 endpoint URL").WithCause(raw)
	require.Equal(t, "invalid S3 endpoint URL", sanitizeBackupConnectionTestError(clientErr, "S3 connection test failed"))
}
