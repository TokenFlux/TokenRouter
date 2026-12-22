package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// authorization_test.go verifies key request admission HTTP status mapping,
// Retry-After header rounding, Responses WebSocket turn deferral, and API-key
// context lookup. Key request admission translates the limiter result into
// either standard or Google errors and releases successful HTTP leases after
// use.

// gatewayLimitCache returns a configured admission result and counts lease releases.
type gatewayLimitCache struct {
	apikey.APIKeyCache       // unused cache methods
	err                error // configured reservation failure
	// calls and released record reservations and cleanup independently. Ambiguous
	// store failures can require cleanup despite failed admission, unlike known limit rejections.
	calls    int // reservation call count
	released int // lease release count
}

type authTestKeyRepo struct {
	apikey.APIKeyRepository
	key          *apikey.APIKey
	lastUsedHits int
}

type authTestSubscriptions struct {
	reserved  bool
	calls     int
	sub       *billing.UserSubscription
	refreshed *billing.UserSubscription
}

// ReserveRequest records admission and returns the configured reservation result.
// The fixed wait is one and a half seconds so the HTTP assertion can verify
// upward rounding of Retry-After for either protocol's limit error.
func (s *gatewayLimitCache) ReserveRequest(context.Context, int64, string, int, int) (time.Duration, error) {
	s.calls++
	// Exercise fractional-second waits in HTTP retry-header rounding.
	return 1500 * time.Millisecond, s.err
}

// RefreshRequest lets admitted test leases renew through the service's normal lifecycle.
func (s *gatewayLimitCache) RefreshRequest(context.Context, int64, string) error { return nil }

// ReleaseRequest records a cleanup attempt and reports a successful test release.
func (s *gatewayLimitCache) ReleaseRequest(context.Context, int64, string) error {
	s.released++
	return nil
}

// TestKeyRequestAdmissionHTTP exercises standard and Google admission options
// across allowed, limited, unavailable-store, and non-consuming requests.
// Each case checks status, reservation count, and cleanup count; limit rejections
// also require a whole-second Retry-After rounded upward from the reported duration.
func TestKeyRequestAdmissionHTTP(t *testing.T) {
	for _, google := range []bool{false, true} {
		for _, tc := range []struct {
			// name identifies the case, while method and path select the admission
			// route; the same scenario runs through standard and Google error output.
			name, method, path string // name: case label; method: request verb; path: endpoint path
			err                error  // simulated store result
			// status, calls, and released describe one complete admission attempt.
			// Cleanup may occur after an uncertain store error even when the request is rejected.
			status, calls, released int // status: HTTP result; calls: reservation count; released: cleanup count
		}{
			{"allowed", "POST", "/v1/responses", nil, 200, 1, 1},
			{"concurrency", "POST", "/v1/responses", apikey.ErrKeyConcurrencyExceeded, 429, 1, 0},
			{"rpm", "POST", "/v1/responses", apikey.ErrKeyRPMExceeded, 429, 1, 0},
			{"unavailable", "POST", "/v1/responses", apikey.ErrKeyLimiterUnavailable, 503, 1, 1},
			{"usage", "GET", "/v1/usage", apikey.ErrKeyRPMExceeded, 200, 0, 0},
			{"models", "GET", "/v1/models", apikey.ErrKeyRPMExceeded, 200, 0, 0},
			{"video", "GET", "/v1/videos/1", apikey.ErrKeyRPMExceeded, 200, 0, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cache := &gatewayLimitCache{err: tc.err}
				keys := apikey.NewAPIKeyService(nil, nil, nil, nil, nil, cache, nil)
				// Stop the service after each case so lease renewal workers finish
				// before the next case observes its independent reservation and release counts.
				defer keys.Stop()
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest(tc.method, tc.path, nil)
				options := APIKeyAuthorizationOptions{}
				options.Authentication.Google = google
				release, ok := acquireKeyRequest(c, keys, &apikey.APIKey{ID: 1, ConcurrencyLimit: 2, RPMLimit: 3}, options)
				if ok {
					// Return admitted capacity before checking counts. Release joins its
					// renewal worker and records cleanup synchronously, so these reads include completed cleanup.
					release()
				}
				require.Equal(t, tc.status, recorder.Code)
				require.Equal(t, tc.calls, cache.calls)
				require.Equal(t, tc.released, cache.released)
				if tc.status == 429 {
					require.Equal(t, "2", recorder.Header().Get("Retry-After"))
				}
			})
		}
	}
}

// TestResponsesAdmissionUsesTurns checks that only Responses WebSocket upgrades use per-turn admission.
// Supported GET roots must match when upgrade headers are present; ordinary
// GET, POST, and another WebSocket path must retain their own admission timing.
func TestResponsesAdmissionUsesTurns(t *testing.T) {
	for _, tc := range []struct {
		// method and path choose the request target. upgrade supplies WebSocket
		// headers, and want records whether this combination defers admission to turns.
		method, path  string // method: request verb; path: endpoint path
		upgrade, want bool   // upgrade: header presence; want: turn-admission result
	}{
		{"GET", "/responses", true, true},
		{"GET", "/v1/responses", true, true},
		{"GET", "/backend-api/codex/responses", true, true},
		{"POST", "/v1/responses", true, false},
		{"GET", "/v1/responses", false, false},
		{"GET", "/realtime", true, false},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(tc.method, tc.path, nil)
		if tc.upgrade {
			c.Request.Header.Set("Upgrade", "websocket")
			c.Request.Header.Set("Connection", "Upgrade")
		}
		require.Equal(t, tc.want, isResponsesTurnAdmission(c))
	}
}

// TestGetAPIKeyIDFromContext supplies absent, mistyped, and nil-pointer context values.
// Each unusable value must return the zero sentinel, while a stored APIKey
// exposes its identifier for request observation.
func TestGetAPIKeyIDFromContext(t *testing.T) {
	t.Run("context 为 nil", func(t *testing.T) {
		require.Equal(t, int64(0), APIKeyIDFromContext(nil))
	})

	t.Run("上下文没有 api_key", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		require.Equal(t, int64(0), APIKeyIDFromContext(c))
	})

	t.Run("api_key 类型错误", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set("api_key", "not-api-key")
		require.Equal(t, int64(0), APIKeyIDFromContext(c))
	})

	t.Run("api_key 指针为空", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		var k *apikey.APIKey
		c.Set("api_key", k)
		require.Equal(t, int64(0), APIKeyIDFromContext(c))
	})

	t.Run("正常读取 api_key_id", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set("api_key", &apikey.APIKey{ID: 12345})
		require.Equal(t, int64(12345), APIKeyIDFromContext(c))
	})
}

func (r *authTestKeyRepo) GetByKeyForAuth(context.Context, string) (*apikey.APIKey, error) {
	return apikey.CopyAPIKey(r.key), nil
}

func (r *authTestKeyRepo) UpdateLastUsed(context.Context, int64, time.Time) error {
	r.lastUsedHits++
	return nil
}

func (s *authTestSubscriptions) GetUsableSubscription(context.Context, int64, ...int64) (*billing.UserSubscription, bool, error) {
	s.calls++
	return s.sub, false, nil
}

func (s *authTestSubscriptions) GetSubscriptionForAPIKey(context.Context, int64, int64) (*billing.UserSubscription, error) {
	s.calls++
	return s.sub, nil
}

func (s *authTestSubscriptions) ValidateAndCheckLimits(sub *billing.UserSubscription) (bool, error) {
	if s.refreshed != nil && sub == s.sub {
		return true, billing.ErrDailyLimitExceeded
	}
	return false, nil
}

func (s *authTestSubscriptions) EnsureWindowMaintenance(_ context.Context, sub *billing.UserSubscription) (*billing.UserSubscription, error) {
	if s.refreshed != nil && sub == s.sub {
		return s.refreshed, nil
	}
	return sub, nil
}

// TestAPIKeyAuthorizationParityAndVideoReadBypass verifies that standard and
// Google authorization share unbound-group rejection, mark
// billingContext.Available after subscription checks, and allow exhausted or
// expired ordinary keys to read existing GET /v1/videos/:id tasks.
func TestAPIKeyAuthorizationParityAndVideoReadBypass(t *testing.T) {
	t.Run("google rejects unbound ordinary key before funding or RPM", func(t *testing.T) {
		repo := &authTestKeyRepo{key: &apikey.APIKey{
			ID:     1,
			Key:    "sk-unbound",
			Status: apikey.StatusAPIKeyActive,
			UserID: 10,
			User:   &identity.User{ID: 10, Status: identity.StatusActive, Balance: 100, Role: "user"},
		}}
		subs := &authTestSubscriptions{}
		cache := &gatewayLimitCache{}
		keys := apikey.NewAPIKeyService(repo, nil, nil, nil, nil, cache, nil)
		defer keys.Stop()

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)
		c.Request.Header.Set("x-goog-api-key", "sk-unbound")

		var rejectedReason string
		mw := NewGoogleAPIKeyAuthorization(keys, subs, APIKeyAuthorizationOptions{
			Authentication: keyhttp.AuthenticationOptions{
				Rejected: func(_ *gin.Context, reason string) { rejectedReason = reason },
			},
		})
		mw(c)

		require.True(t, c.IsAborted())
		require.Equal(t, http.StatusForbidden, rec.Code)
		require.Equal(t, "group_unassigned", rejectedReason)
		require.Zero(t, subs.calls)
		require.Zero(t, cache.calls)
		require.Zero(t, repo.lastUsedHits)
	})

	t.Run("google marks billingContext.Available after consumption check", func(t *testing.T) {
		groupID := int64(5)
		subID := int64(9)
		now := time.Now()
		repo := &authTestKeyRepo{key: &apikey.APIKey{
			ID:                      2,
			Key:                     "sk-sub",
			Status:                  apikey.StatusAPIKeyActive,
			UserID:                  11,
			GroupID:                 &groupID,
			Group:                   &routing.Group{ID: groupID, Status: routing.StatusActive, Hydrated: true},
			BillingMode:             billing.APIKeyBillingModeSubscription,
			PreferredSubscriptionID: &subID,
			User:                    &identity.User{ID: 11, Status: identity.StatusActive, Role: "user"},
		}}
		staleSub := &billing.UserSubscription{
			ID:        subID,
			UserID:    11,
			PlanID:    groupID,
			Status:    billing.SubscriptionStatusActive,
			StartsAt:  now.Add(-time.Hour),
			ExpiresAt: now.Add(time.Hour),
		}
		refreshedSub := &billing.UserSubscription{
			ID:        subID,
			UserID:    11,
			PlanID:    groupID,
			Status:    billing.SubscriptionStatusActive,
			StartsAt:  now.Add(-time.Hour),
			ExpiresAt: now.Add(time.Hour),
		}
		subs := &authTestSubscriptions{sub: staleSub, refreshed: refreshedSub}
		keys := apikey.NewAPIKeyService(repo, nil, nil, nil, nil, &gatewayLimitCache{}, nil)
		defer keys.Stop()

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)
		c.Request.Header.Set("x-goog-api-key", "sk-sub")

		NewGoogleAPIKeyAuthorization(keys, subs, APIKeyAuthorizationOptions{})(c)
		require.False(t, c.IsAborted(), rec.Body.String())
		raw, ok := c.Get(ContextKeyAPIKeyBilling)
		require.True(t, ok)
		bc, ok := raw.(*billing.APIKeyBillingContext)
		require.True(t, ok)
		require.True(t, bc.Available)
	})

	t.Run("ordinary exhausted expired key may read existing video task", func(t *testing.T) {
		for _, google := range []bool{false, true} {
			groupID := int64(6)
			past := time.Now().Add(-time.Hour)
			repo := &authTestKeyRepo{key: &apikey.APIKey{
				ID:        3,
				Key:       "sk-expired",
				Status:    apikey.StatusAPIKeyActive,
				UserID:    12,
				GroupID:   &groupID,
				Group:     &routing.Group{ID: groupID, Status: routing.StatusActive, Hydrated: true},
				Quota:     10,
				QuotaUsed: 10,
				ExpiresAt: &past,
				User:      &identity.User{ID: 12, Status: identity.StatusActive, Balance: 0, Role: "user"},
			}}
			keys := apikey.NewAPIKeyService(repo, nil, nil, nil, nil, &gatewayLimitCache{}, nil)
			defer keys.Stop()

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, "/v1/videos/vid_123", nil)
			c.Request.Header.Set("Authorization", "Bearer sk-expired")

			var mw gin.HandlerFunc
			if google {
				mw = NewGoogleAPIKeyAuthorization(keys, &authTestSubscriptions{}, APIKeyAuthorizationOptions{})
			} else {
				mw = NewAPIKeyAuthorization(keys, &authTestSubscriptions{}, APIKeyAuthorizationOptions{})
			}
			mw(c)
			require.False(t, c.IsAborted(), "google=%v body=%s", google, rec.Body.String())
		}
	})
}

func (s *authTestSubscriptions) HasReservedSubscriptionCapacity(context.Context, int64, int64) (bool, error) {
	return s.reserved, nil
}

// TestAuthorizationHeldQuota checks the status before model pricing when
// a task has temporarily consumed the payer's entire available allowance.
func TestAuthorizationHeldQuota(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		pending bool
		frozen  float64
		status  int
	}{
		{billing.APIKeyBillingModeAuto, true, 0, http.StatusTooManyRequests},
		{billing.APIKeyBillingModeAuto, false, 0, http.StatusForbidden},
		{billing.APIKeyBillingModeBalance, true, 0, http.StatusForbidden},
		{billing.APIKeyBillingModeBalance, false, 8, http.StatusTooManyRequests},
	} {
		repo := &authTestKeyRepo{key: &apikey.APIKey{
			ID: 3, Key: "sk-hold", Status: apikey.StatusAPIKeyActive, UserID: 12, GroupID: new(int64(6)), BillingMode: tc.mode,
			Group: &routing.Group{ID: 6, Status: routing.StatusActive, Hydrated: true},
			User:  &identity.User{ID: 12, Status: identity.StatusActive, FrozenBalance: tc.frozen, Role: "user"},
		}}
		keys := apikey.NewAPIKeyService(repo, nil, nil, nil, nil, &gatewayLimitCache{}, nil)
		t.Cleanup(keys.Stop)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
		c.Request.Header.Set("Authorization", "Bearer sk-hold")
		NewAPIKeyAuthorization(keys, &authTestSubscriptions{reserved: tc.pending}, APIKeyAuthorizationOptions{})(c)
		require.True(t, c.IsAborted())
		require.Equal(t, tc.status, rec.Code, "mode=%s pending=%v frozen=%v body=%s", tc.mode, tc.pending, tc.frozen, rec.Body.String())
	}
}
