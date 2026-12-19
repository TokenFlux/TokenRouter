package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// A timing collector can be selected by a UI path or marker while disclosure
// still depends on role and user-path scope. The fixture sets role before
// output and exercises status-only, early-commit, flush, and cache-outcome
// paths.

// runServerTimingRequest serves a chosen path with optional UI markers and a
// role injected before handler output. It returns the recorder after timing
// middleware finishes; callers supply a nonnil handler to choose the commitment
// operation.
func runServerTimingRequest(
	t *testing.T,
	enabled bool,
	path string,
	adminMarker string,
	userMarker string,
	role string,
	handler gin.HandlerFunc,
) *httptest.ResponseRecorder {
	t.Helper()

	engine := gin.New()
	engine.Use(ServerTiming(enabled))
	engine.Any("/*path", func(c *gin.Context) {
		if role != "" {
			c.Set(string(authctx.ContextKeyUserRole), role)
		}
		handler(c)
	})

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	if adminMarker != "" {
		request.Header.Set(timing.AdminUIHeader, adminMarker)
	}
	if userMarker != "" {
		request.Header.Set(timing.UserUIHeader, userMarker)
	}
	engine.ServeHTTP(recorder, request)
	return recorder
}

// TestServerTimingScopesAndRoleGate varies collection enablement, path, marker
// values, and injected roles. Header presence protects the separate collection
// and disclosure gates, including excluded payment and unrecognized marker
// cases.
func TestServerTimingScopesAndRoleGate(t *testing.T) {
	tests := []struct {
		name        string // timing scenario label
		enabled     bool   // collector enablement under test
		path        string // request URL path
		adminMarker string // administrator UI marker value
		userMarker  string // user UI marker value
		role        string // injected authentication role
		wantHeader  bool   // expected timing header presence
	}{
		{name: "disabled", enabled: false, path: "/api/v1/admin/users", role: "admin"},
		{name: "admin API path", enabled: true, path: "/api/v1/admin/users", role: "admin", wantHeader: true},
		{name: "shared API marked by admin UI", enabled: true, path: "/api/v1/groups/available", adminMarker: "1", role: "admin", wantHeader: true},
		{name: "user role on allowlisted path", enabled: true, path: "/api/v1/groups/available", role: "user", wantHeader: true},
		{name: "user role with user UI marker on allowlisted path", enabled: true, path: "/api/v1/keys", userMarker: "1", role: "user", wantHeader: true},
		{name: "user role cannot use admin marker on non-user path", enabled: true, path: "/api/v1/settings/public", adminMarker: "1", role: "user"},
		{name: "user marker alone does not authorize non-user path", enabled: true, path: "/api/v1/settings/public", userMarker: "1", role: "user"},
		{name: "unauthenticated public request", enabled: true, path: "/api/v1/settings/public", adminMarker: "1"},
		{name: "unauthenticated user path", enabled: true, path: "/api/v1/keys"},
		{name: "unmarked shared API still scopes by path for admin", enabled: true, path: "/api/v1/groups/available", role: "admin", wantHeader: true},
		{name: "invalid admin marker on non-scoped path", enabled: true, path: "/api/v1/settings/public", adminMarker: "true", role: "admin"},
		{name: "admin prefix boundary", enabled: true, path: "/api/v1/administrator", role: "admin"},
		{name: "auth me path", enabled: true, path: "/api/v1/auth/me", role: "user", wantHeader: true},
		{name: "payment user path", enabled: true, path: "/api/v1/payment/plans", role: "user", wantHeader: true},
		{name: "payment public excluded", enabled: true, path: "/api/v1/payment/public/orders/verify", userMarker: "1", role: "user"},
		{name: "payment webhook excluded", enabled: true, path: "/api/v1/payment/webhook/stripe", userMarker: "1", role: "user"},
		{name: "channel monitors path", enabled: true, path: "/api/v1/channel-monitors/1/status", role: "user", wantHeader: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := runServerTimingRequest(t, tt.enabled, tt.path, tt.adminMarker, tt.userMarker, tt.role, func(c *gin.Context) {
				c.JSON(http.StatusOK, gin.H{"ok": true})
			})
			header := recorder.Header().Get(timing.HeaderName)
			if tt.wantHeader && header == "" {
				t.Fatalf("%s header missing", timing.HeaderName)
			}
			if !tt.wantHeader && header != "" {
				t.Fatalf("unexpected %s header: %q", timing.HeaderName, header)
			}
			if header != "" && (!strings.Contains(header, "total;dur=") || !strings.Contains(header, `cache;desc="bypass"`)) {
				t.Fatalf("incomplete timing header: %q", header)
			}
		})
	}
}

// TestIsUserTimingPath compares the listed user resources with administrator,
// login, public-payment, and webhook paths. The predicate accepts the intended
// user categories while denying the excluded categories represented here.
func TestIsUserTimingPath(t *testing.T) {
	tests := []struct {
		path string // request URL path
		want bool   // expected user path eligibility
	}{
		{"/api/v1/auth/me", true},
		{"/api/v1/auth/revoke-all-sessions", true},
		{"/api/v1/auth/oauth/bind-token", true},
		{"/api/v1/auth/login", false},
		{"/api/v1/user", true},
		{"/api/v1/user/profile", true},
		{"/api/v1/user/totp/status", true},
		{"/api/v1/keys", true},
		{"/api/v1/keys/12", true},
		{"/api/v1/groups/available", true},
		{"/api/v1/groups/rates", true},
		{"/api/v1/groups", false},
		{"/api/v1/channels/available", true},
		{"/api/v1/channels", false},
		{"/api/v1/usage/stats", true},
		{"/api/v1/announcements", true},
		{"/api/v1/redeem/history", true},
		{"/api/v1/subscriptions/active", true},
		{"/api/v1/channel-monitors", true},
		{"/api/v1/payment/config", true},
		{"/api/v1/payment/orders/my", true},
		{"/api/v1/payment/public/orders/verify", false},
		{"/api/v1/payment/webhook/easypay", false},
		{"/api/v1/admin/users", false},
		{"/api/v1/settings/public", false},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			if got := isUserTimingPath(tt.path); got != tt.want {
				t.Fatalf("isUserTimingPath(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

// TestServerTimingCollectorIsRequestScoped serves an eligible request that
// selects a status without writing a body. Its handler sees an active collector
// and the completed response still receives a timing header.
func TestServerTimingCollectorIsRequestScoped(t *testing.T) {
	active := false
	recorder := runServerTimingRequest(t, true, "/api/v1/keys", "1", "", "admin", func(c *gin.Context) {
		active = timing.Active(c.Request.Context())
		c.Status(http.StatusNoContent)
	})
	if !active {
		t.Fatal("collector was not attached to marked request context")
	}
	if recorder.Header().Get(timing.HeaderName) == "" {
		t.Fatal("timing header missing from status-only response")
	}
}

// TestServerTimingCollectorForUserUIMarker uses a path outside user disclosure
// categories with an administrator role. A user UI marker installs collection,
// and the administrator role permits the resulting header.
func TestServerTimingCollectorForUserUIMarker(t *testing.T) {
	active := false
	// Choose an otherwise uncollected path so this request isolates the user
	// marker's collection effect. The administrator role separately controls
	// whether the header is disclosed.
	recorder := runServerTimingRequest(t, true, "/api/v1/settings/public", "", "1", "admin", func(c *gin.Context) {
		active = timing.Active(c.Request.Context())
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	if !active {
		t.Fatal("collector was not attached for user UI marker")
	}
	// Administrators can receive collected timings outside the user allowlist.
	if recorder.Header().Get(timing.HeaderName) == "" {
		t.Fatal("admin timing header missing for user-UI-marked request")
	}
}

// TestServerTimingFinalizesBeforeEarlyCommit asks the handler to commit its
// selected status immediately. After the request finishes, the returned
// recorder's mutable header map contains the rendered timing value.
func TestServerTimingFinalizesBeforeEarlyCommit(t *testing.T) {
	recorder := runServerTimingRequest(t, true, "/api/v1/admin/stream", "", "", "admin", func(c *gin.Context) {
		c.Status(http.StatusAccepted)
		c.Writer.WriteHeaderNow()
	})
	if got := recorder.Header().Get(timing.HeaderName); got == "" {
		t.Fatal("timing header was not written before response commit")
	}
}

// TestServerTimingFinalizesOnFlush flushes an eligible administrator response
// before writing a body. After the request finishes, the returned recorder's
// mutable header map contains the rendered timing value.
func TestServerTimingFinalizesOnFlush(t *testing.T) {
	recorder := runServerTimingRequest(t, true, "/api/v1/admin/export", "", "", "admin", func(c *gin.Context) {
		c.Writer.Flush()
	})
	if got := recorder.Header().Get(timing.HeaderName); got == "" {
		t.Fatal("timing header was not written before stream flush")
	}
}

// TestServerTimingStatusResponses returns status-only cache-validation and
// server-error responses from eligible administrator paths. Both statuses
// remain intact and middleware return still supplies their timing headers.
func TestServerTimingStatusResponses(t *testing.T) {
	tests := []struct {
		name   string // timing scenario label
		status int    // selected response status code
	}{
		{name: "not modified", status: http.StatusNotModified},
		{name: "internal error", status: http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := runServerTimingRequest(t, true, "/api/v1/admin/test", "", "", "admin", func(c *gin.Context) {
				c.Status(tt.status)
			})
			if recorder.Code != tt.status {
				t.Fatalf("status = %d, want %d", recorder.Code, tt.status)
			}
			if got := recorder.Header().Get(timing.HeaderName); got == "" {
				t.Fatalf("timing header missing from status %d response", tt.status)
			}
		})
	}
}

// TestServerTimingResponseWriterUnwraps places a Gin writer inside the timing
// wrapper. Unwrap returns that same object so response-controller capability
// traversal can reach the underlying writer.
func TestServerTimingResponseWriterUnwraps(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	baseWriter := c.Writer
	writer := &serverTimingResponseWriter{ResponseWriter: baseWriter}
	if got := writer.Unwrap(); got != baseWriter {
		t.Fatalf("Unwrap() = %T, want original Gin writer", got)
	}
}

// TestServerTimingCacheOutcome supplies recognized and invalid handler cache
// headers before response output. Timing rendering normalizes the cache label
// and uses bypass for the invalid observation.
func TestServerTimingCacheOutcome(t *testing.T) {
	tests := []struct {
		name       string // timing scenario label
		headerName string // handler cache header name
		value      string // handler cache observation value
		want       string // expected rendered cache label
	}{
		{name: "snapshot hit", headerName: httpx.HeaderSnapshotCache, value: "hit", want: "hit"},
		{name: "usage miss", headerName: httpx.HeaderUsageStatsCache, value: "MISS", want: "miss"},
		{name: "invalid", headerName: httpx.HeaderSnapshotCache, value: "stale", want: "bypass"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := runServerTimingRequest(t, true, "/api/v1/admin/dashboard", "", "", "admin", func(c *gin.Context) {
				c.Header(tt.headerName, tt.value)
				c.JSON(http.StatusOK, gin.H{"ok": true})
			})
			want := `cache;desc="` + tt.want + `"`
			if got := recorder.Header().Get(timing.HeaderName); !strings.Contains(got, want) {
				t.Fatalf("timing header %q does not contain %q", got, want)
			}
		})
	}
}
