package provider

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	acct "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
)

// Antigravity model windows, credit exhaustion and provider error policies can
// send the same HTTP failure down different retry paths. These cases bind the
// provider adapter to the upstream loop and inspect selected request bodies,
// model keys and sticky callbacks. Single-provider mode and shared capacity
// have separate recovery rules. Endpoint overrides require serial tests and
// restoration of both global URL selectors.
//
// The response transport pairs configured responses with errors by index and
// captures request bodies before replaying fresh response readers. Its shallow
// copies retain shared headers, while health fixtures record only the methods
// each case asserts. Empty exchanges in several network-named cases contain
// neither a response nor an error; successful adapter-level cases and fixed
// wait constants do not establish full network timing guarantees.

// epFixedUpstream counts serial exchanges and returns a fixed response.
type epFixedUpstream struct {
	statusCode int    // Status for every exchange.
	body       string // Response bytes for every exchange.
	calls      int    // Serial transport invocation count.
}

// epProviderRepo separates provider-wide health counts from accepted model writes.
type epProviderRepo struct {
	// HealthStore supplies unconfigured methods through a nil embedded interface;
	// tests must call only the concrete methods implemented by this fixture.
	acct.HealthStore
	tempCalls   int // Provider-wide temporary write count.
	setErrCalls int // Generic provider error count.
}

// epTrackingRepo records generic health writes and their latest provider identities.
type epTrackingRepo struct {
	// HealthStore is nil for unsupported operations, which must not be invoked
	// by these policy cases; concrete fixture methods record the relevant writes.
	acct.HealthStore
	rateLimitedCalls int   // Generic rate-limit write count.
	rateLimitedID    int64 // Latest rate-limited provider identity.
	setErrCalls      int   // Generic error write count.
	setErrID         int64 // Latest errored provider identity.
	tempCalls        int   // Provider-wide temporary write count.
}

// antigravityFamilyStoreFixture records ordered exact-model and family-scope health keys.
type antigravityFamilyStoreFixture struct {
	// AntigravityHealthStore leaves unconfigured methods nil; callers must use
	// the concrete model-window method supplied here rather than other writes.
	acct.AntigravityHealthStore
	// modelRateLimitCalls retains each requested key in invocation order;
	// provider identities and reset times are deliberately not recorded here.
	modelRateLimitCalls []struct {
		modelKey string /* Requested model or family key. */
	}
}

// antigravityPolicyStoreFixture records policy model scopes and provider temporary writes.
type antigravityPolicyStoreFixture struct {
	// HealthStore supplies no default operations through this nil interface;
	// only the concrete fixture methods may be called during policy evaluation.
	acct.HealthStore
	tempCalls int // Provider-wide temporary write count.
	// modelRateLimitCalls records the key twice so separate scope and model
	// assertions can observe the same ordered production request.
	modelRateLimitCalls []struct { /* scope is the recorded health scope key;
		modelKey is the key inspected by model assertions. Both receive the same
		argument on each write, with neither value normalized by the fixture. */
		scope, modelKey string
	}
}

// stubAntigravityUpstream records URL selection and distinguishes the first endpoint.
type stubAntigravityUpstream struct {
	// firstBase is the URL prefix whose requests receive generic HTTP 429.
	// secondBase holds the owning test's configured alternative endpoint, but
	// transport response selection does not read it. All URLs outside firstBase
	// succeed, so this fixture does not enforce membership in the configured list.
	firstBase, secondBase string
	calls                 []string // Request URLs in call order.
}

// recordingOKUpstream counts serial requests that pass prechecks and returns success.
type recordingOKUpstream struct {
	calls int /* Serial transport invocation count. */
}

// stubSmartRetryCache records only the sticky deletions performed by bound callbacks.
type stubSmartRetryCache struct {
	// GatewayCache is nil for all unconfigured cache methods, so callers must
	// restrict this fixture to its concrete session-provider deletion method.
	session.GatewayCache
	deleteCalls []deleteSessionCall // Deletions in callback invocation order.
}

// deleteSessionCall retains both parts of one sticky-session cache identity.
type deleteSessionCall struct {
	groupID     int64  // Group owning the sticky session.
	sessionHash string // Hash identifying the sticky session.
}

// mockSmartRetryUpstream captures serial request observations and replays response bodies.
// A selected response and error occupy matching indexes, including nil responses;
// replaying a body does not copy headers or other referenced response values.
type mockSmartRetryUpstream struct {
	// responses selects each exchange by call index; repeatLast may reuse the
	// final entry, and a nil entry produces no response for its paired error.
	responses []*http.Response
	// responseBodies caches consumed bytes by response index and supplies fresh
	// readers on later exchanges. Original response readers are closed after capture.
	responseBodies [][]byte
	// errors must contain every selected response index, including a repeated
	// final entry; the transport performs no separate bounds check for this slice.
	errors     []error
	callIdx    int      // Next serial exchange index.
	calls      []string // Request URLs in exchange order.
	userAgents []string // User agents in exchange order.
	// requestBodies captures read bytes for every exchange, including partial
	// reads; a request without a body appends nil instead of skipping its slot.
	requestBodies [][]byte
	// repeatLast reuses the final response/error pair after sequence exhaustion;
	// an empty response list still returns a nil response and nil error.
	repeatLast bool
}

// antigravityRetryStoreFixture records ordered model windows and borrowed extra-data maps.
type antigravityRetryStoreFixture struct {
	// extraUpdateCalls retains the supplied map references rather than copies;
	// any later entry mutation is therefore visible to this fixture's assertions.
	extraUpdateCalls []map[string]any
	// AntigravityHealthStore leaves unconfigured operations nil; callers must
	// use only the concrete model-window and extra-data methods implemented here.
	acct.AntigravityHealthStore
	// modelRateLimitCalls retains each provider, scope and reset time in the
	// order supplied; writes succeed without applying windows to a provider row.
	modelRateLimitCalls []struct {
		providerID int64     // Provider receiving the model window.
		modelKey   string    // Requested model or family key.
		resetAt    time.Time // Reset time supplied by the writer.
	}
}

// TestIsCreditsExhausted_UsesAICreditsKey distinguishes missing, active and
// expired credit-exhaustion markers in provider extra data. Binding exposes
// availability independently of the ordinary model rate-limit key.
func TestIsCreditsExhausted_UsesAICreditsKey(t *testing.T) {
	t.Run("无 AICredits key 则积分可用", func(t *testing.T) {
		provider := &acct.Record{
			ID:       1,
			Platform: capability.PlatformAntigravity,
			Extra: map[string]any{
				"allow_overages": true,
			},
		}
		_, input := newAntigravityRetryFixture().Bind(AntigravityRetryRequest{Provider: provider})
		require.False(t, input.CreditsExhausted())
	})

	t.Run("AICredits key 生效则积分耗尽", func(t *testing.T) {
		provider := &acct.Record{
			ID:       2,
			Platform: capability.PlatformAntigravity,
			Extra: map[string]any{
				"allow_overages": true,
				"model_rate_limits": map[string]any{
					acct.CreditsExhaustedKey: map[string]any{
						"rate_limited_at":     time.Now().UTC().Format(time.RFC3339),
						"rate_limit_reset_at": time.Now().Add(5 * time.Hour).UTC().Format(time.RFC3339),
					},
				},
			},
		}
		_, input := newAntigravityRetryFixture().Bind(AntigravityRetryRequest{Provider: provider})
		require.True(t, input.CreditsExhausted())
	})

	t.Run("AICredits key 过期则积分可用", func(t *testing.T) {
		provider := &acct.Record{
			ID:       3,
			Platform: capability.PlatformAntigravity,
			Extra: map[string]any{
				"allow_overages": true,
				"model_rate_limits": map[string]any{
					acct.CreditsExhaustedKey: map[string]any{
						"rate_limited_at":     time.Now().Add(-6 * time.Hour).UTC().Format(time.RFC3339),
						"rate_limit_reset_at": time.Now().Add(-1 * time.Hour).UTC().Format(time.RFC3339),
					},
				},
			},
		}
		_, input := newAntigravityRetryFixture().Bind(AntigravityRetryRequest{Provider: provider})
		require.False(t, input.CreditsExhausted())
	})
}

// TestHandleSmartRetry_QuotaExhausted_UsesCreditsAndStoresIndependentState
// retries an overage-enabled quota failure with AI credits. It checks enabled
// credit types, retained user agent and no ordinary model-limit writes on the
// returned response path.
func TestHandleSmartRetry_QuotaExhausted_UsesCreditsAndStoresIndependentState(t *testing.T) {
	successResp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
	}
	upstream := &mockSmartRetryUpstream{
		responses: []*http.Response{successResp},
		errors:    []error{nil},
	}
	repo := &antigravityRetryStoreFixture{}
	provider := &acct.Record{
		ID:       101,
		Name:     "acc-101",
		Type:     capability.ProviderTypeOAuth,
		Platform: capability.PlatformAntigravity,
		Extra: map[string]any{
			"allow_overages": true,
		},
		Credentials: map[string]any{
			"model_mapping": map[string]any{
				"claude-opus-4-6": "claude-sonnet-4-5",
			},
		},
	}

	respBody := []byte(`{"error":{"status":"RESOURCE_EXHAUSTED","message":"QUOTA_EXHAUSTED"}}`)
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{},
		Body:       io.NopCloser(bytes.NewReader(respBody)),
	}
	params := AntigravityRetryRequest{
		Context:     context.Background(),
		UserAgent:   "probe-client/9.9",
		Prefix:      "[test]",
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"model":"claude-opus-4-6","request":{}}`),
		Do: func(req *http.Request) (*http.Response, error) {
			return upstream.Do(req, "", provider.ID, provider.Concurrency)
		},
		ModelStore:     repo,
		RequestedModel: "claude-opus-4-6",
		HandleError: func(int, http.Header, []byte) {
		},
	}

	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(params)
	result := adapter.HandleSmartRetry(input, resp, respBody, "https://ag-1.test", 0, []string{"https://ag-1.test"})

	require.NotNil(t, result)
	require.Equal(t, antigravity.SmartRetryActionBreakWithResp, result.Action)
	require.NotNil(t, result.Resp)
	require.Nil(t, result.SwitchError)
	require.Len(t, upstream.requestBodies, 1)
	require.Contains(t, string(upstream.requestBodies[0]), "enabledCreditTypes")
	require.Equal(t, "probe-client/9.9", upstream.userAgents[0])
	require.Empty(t, repo.modelRateLimitCalls, "overages 成功后不应写入普通 model_rate_limits")
}

// TestHandleSmartRetry_RateLimited_DoesNotUseCredits retries a short
// RATE_LIMIT_EXCEEDED response through the ordinary request path. The
// successful request contains no credit selection and produces no health
// persistence calls.
func TestHandleSmartRetry_RateLimited_DoesNotUseCredits(t *testing.T) {
	successResp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
	}
	upstream := &mockSmartRetryUpstream{
		responses: []*http.Response{successResp},
		errors:    []error{nil},
	}
	repo := &antigravityRetryStoreFixture{}
	provider := &acct.Record{
		ID:       102,
		Name:     "acc-102",
		Type:     capability.ProviderTypeOAuth,
		Platform: capability.PlatformAntigravity,
		Extra: map[string]any{
			"allow_overages": true,
		},
	}

	respBody := []byte(`{
		"error": {
			"status": "RESOURCE_EXHAUSTED",
			"details": [
				{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "metadata": {"model": "claude-sonnet-4-5"}, "reason": "RATE_LIMIT_EXCEEDED"},
				{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "0.1s"}
			]
		}
	}`)
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{},
		Body:       io.NopCloser(bytes.NewReader(respBody)),
	}
	params := AntigravityRetryRequest{
		Context:     context.Background(),
		Prefix:      "[test]",
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"model":"claude-sonnet-4-5","request":{}}`),
		Do: func(req *http.Request) (*http.Response, error) {
			return upstream.Do(req, "", provider.ID, provider.Concurrency)
		},
		ModelStore: repo,
		HandleError: func(int, http.Header, []byte) {
		},
	}

	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(params)
	result := adapter.HandleSmartRetry(input, resp, respBody, "https://ag-1.test", 0, []string{"https://ag-1.test"})

	require.NotNil(t, result)
	require.Equal(t, antigravity.SmartRetryActionContinue, result.Action)
	require.Nil(t, result.Resp)
	require.Empty(t, upstream.requestBodies)
	require.Empty(t, repo.extraUpdateCalls)
	require.Empty(t, repo.modelRateLimitCalls)
}

// TestAntigravityRetryLoop_ModelRateLimited_InjectsCredits starts with an
// active model window and available overage credits. The outer loop sends one
// successful request whose body enables AI credits.
func TestAntigravityRetryLoop_ModelRateLimited_InjectsCredits(t *testing.T) {
	// Copy the global endpoint slice before replacing it and retain the
	// current availability tracker; these fixtures share process-wide retry
	// inputs and run serially.
	oldBaseURLs := append([]string(nil), antigravity.BaseURLs...)
	oldAvailability := antigravity.DefaultURLAvailability
	// Restore both process-wide inputs when this case returns, including the
	// previous tracker so later tests retain their original availability
	// state.
	defer func() {
		antigravity.BaseURLs = oldBaseURLs
		antigravity.DefaultURLAvailability = oldAvailability
	}()

	antigravity.BaseURLs = []string{"https://ag-1.test"}
	antigravity.DefaultURLAvailability = antigravity.NewURLAvailability(time.Minute)

	upstream := &mockSmartRetryUpstream{
		responses: []*http.Response{
			{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
			},
		},
		errors: []error{nil},
	}
	// A model limit with overages enabled and available credits permits credit injection.
	provider := &acct.Record{
		ID:          103,
		Name:        "acc-103",
		Type:        capability.ProviderTypeOAuth,
		Platform:    capability.PlatformAntigravity,
		Status:      billing.StatusActive,
		Schedulable: true,
		Extra: map[string]any{
			"allow_overages": true,
			"model_rate_limits": map[string]any{
				"claude-sonnet-4-5": map[string]any{
					"rate_limited_at":     time.Now().UTC().Format(time.RFC3339),
					"rate_limit_reset_at": time.Now().Add(30 * time.Minute).UTC().Format(time.RFC3339),
				},
			},
		},
	}

	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(AntigravityRetryRequest{
		Context:     context.Background(),
		Prefix:      "[test]",
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"model":"claude-sonnet-4-5","request":{}}`),
		Do: func(req *http.Request) (*http.Response, error) {
			return upstream.Do(req, "", provider.ID, provider.Concurrency)
		},
		RequestedModel: "claude-sonnet-4-5",
		HandleError: func(int, http.Header, []byte) {
		},
	})
	result, err := adapter.AntigravityRetryLoop(input)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.requestBodies, 1)
	require.Contains(t, string(upstream.requestBodies[0]), "enabledCreditTypes")
}

// TestAntigravityRetryLoop_CreditsExhausted_DoesNotInject combines an active
// model window with an active credit-exhaustion marker. The loop returns a
// provider-switch error instead of bypassing the model window.
func TestAntigravityRetryLoop_CreditsExhausted_DoesNotInject(t *testing.T) {
	// Copy the global endpoint slice before replacing it and retain the
	// current availability tracker; these fixtures share process-wide retry
	// inputs and run serially.
	oldBaseURLs := append([]string(nil), antigravity.BaseURLs...)
	oldAvailability := antigravity.DefaultURLAvailability
	// Restore both process-wide inputs when this case returns, including the
	// previous tracker so later tests retain their original availability
	// state.
	defer func() {
		antigravity.BaseURLs = oldBaseURLs
		antigravity.DefaultURLAvailability = oldAvailability
	}()

	antigravity.BaseURLs = []string{"https://ag-1.test"}
	antigravity.DefaultURLAvailability = antigravity.NewURLAvailability(time.Minute)

	// An active credits-exhausted window prevents credit injection and requests a provider switch.
	provider := &acct.Record{
		ID:          104,
		Name:        "acc-104",
		Type:        capability.ProviderTypeOAuth,
		Platform:    capability.PlatformAntigravity,
		Status:      billing.StatusActive,
		Schedulable: true,
		Extra: map[string]any{
			"allow_overages": true,
			"model_rate_limits": map[string]any{
				"claude-sonnet-4-5": map[string]any{
					"rate_limited_at":     time.Now().UTC().Format(time.RFC3339),
					"rate_limit_reset_at": time.Now().Add(30 * time.Minute).UTC().Format(time.RFC3339),
				},
				acct.CreditsExhaustedKey: map[string]any{
					"rate_limited_at":     time.Now().UTC().Format(time.RFC3339),
					"rate_limit_reset_at": time.Now().Add(5 * time.Hour).UTC().Format(time.RFC3339),
				},
			},
		},
	}

	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(AntigravityRetryRequest{
		Context:        context.Background(),
		Prefix:         "[test]",
		Provider:       provider,
		AccessToken:    "token",
		Action:         "generateContent",
		Body:           []byte(`{"model":"claude-sonnet-4-5","request":{}}`),
		RequestedModel: "claude-sonnet-4-5",
		HandleError: func(int, http.Header, []byte) {
		},
	})
	_, err := adapter.AntigravityRetryLoop(input)

	require.Error(t, err)
	var switchErr *antigravity.AntigravityProviderSwitchError
	require.ErrorAs(t, err, &switchErr)
}

// TestAntigravityRetryLoop_CreditErrorMarksExhausted receives a
// credit-specific HTTP 403 after injecting apparently available credits. It
// checks a returned retry result and one stored credit-exhaustion key after
// that configured rejection.
func TestAntigravityRetryLoop_CreditErrorMarksExhausted(t *testing.T) {
	// Copy the global endpoint slice before replacing it and retain the
	// current availability tracker; these fixtures share process-wide retry
	// inputs and run serially.
	oldBaseURLs := append([]string(nil), antigravity.BaseURLs...)
	oldAvailability := antigravity.DefaultURLAvailability
	// Restore both process-wide inputs when this case returns, including the
	// previous tracker so later tests retain their original availability
	// state.
	defer func() {
		antigravity.BaseURLs = oldBaseURLs
		antigravity.DefaultURLAvailability = oldAvailability
	}()

	antigravity.BaseURLs = []string{"https://ag-1.test"}
	antigravity.DefaultURLAvailability = antigravity.NewURLAvailability(time.Minute)

	repo := &antigravityRetryStoreFixture{}
	upstream := &mockSmartRetryUpstream{
		responses: []*http.Response{
			{
				StatusCode: http.StatusForbidden,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Insufficient GOOGLE_ONE_AI credits"}}`)),
			},
		},
		errors: []error{nil},
	}
	// Credits appear available locally, but the upstream rejects the injected-credit request.
	provider := &acct.Record{
		ID:          105,
		Name:        "acc-105",
		Type:        capability.ProviderTypeOAuth,
		Platform:    capability.PlatformAntigravity,
		Status:      billing.StatusActive,
		Schedulable: true,
		Extra: map[string]any{
			"allow_overages": true,
			"model_rate_limits": map[string]any{
				"claude-sonnet-4-5": map[string]any{
					"rate_limited_at":     time.Now().UTC().Format(time.RFC3339),
					"rate_limit_reset_at": time.Now().Add(30 * time.Minute).UTC().Format(time.RFC3339),
				},
			},
		},
	}

	svc := newAntigravityRetryFixture()
	svc.Health.Store = repo
	adapter, input := svc.Bind(AntigravityRetryRequest{
		Context:     context.Background(),
		Prefix:      "[test]",
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"model":"claude-sonnet-4-5","request":{}}`),
		Do: func(req *http.Request) (*http.Response, error) {
			return upstream.Do(req, "", provider.ID, provider.Concurrency)
		},
		ModelStore:     repo,
		RequestedModel: "claude-sonnet-4-5",
		HandleError: func(int, http.Header, []byte) {
		},
	})
	result, err := adapter.AntigravityRetryLoop(input)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, repo.modelRateLimitCalls, 1, "应通过 SetModelRateLimit 写入 AICredits key")
	require.Equal(t, acct.CreditsExhaustedKey, repo.modelRateLimitCalls[0].modelKey)
}

// TestRetryLoop_ErrorPolicy_CustomErrorCodes compares configured matches and
// skips for upstream HTTP 429 and 500 responses. Each case checks callback
// count, upstream attempts and the final response status.
func TestRetryLoop_ErrorPolicy_CustomErrorCodes(t *testing.T) {
	tests := []struct {
		name              string // Subtest case description.
		upstreamStatus    int    // Configured upstream response status.
		upstreamBody      string // Configured upstream response bytes.
		customCodes       []any  // Allowed custom error statuses.
		expectHandleError int    // Expected error callback count.
		expectUpstream    int    // Expected transport invocation count.
		expectStatusCode  int    // Expected returned response status.
	}{
		{
			name:              "429_in_custom_codes_matched",
			upstreamStatus:    429,
			upstreamBody:      `{"error":"rate limited"}`,
			customCodes:       []any{float64(429)},
			expectHandleError: 1,
			expectUpstream:    1,
			expectStatusCode:  429,
		},
		{
			name:              "429_not_in_custom_codes_skipped",
			upstreamStatus:    429,
			upstreamBody:      `{"error":"rate limited"}`,
			customCodes:       []any{float64(500)},
			expectHandleError: 0,
			expectUpstream:    1,
			expectStatusCode:  500,
		},
		{
			name:              "500_in_custom_codes_matched",
			upstreamStatus:    500,
			upstreamBody:      `{"error":"internal"}`,
			customCodes:       []any{float64(500)},
			expectHandleError: 1,
			expectUpstream:    1,
			expectStatusCode:  500,
		},
		{
			name:              "500_not_in_custom_codes_skipped",
			upstreamStatus:    500,
			upstreamBody:      `{"error":"internal"}`,
			customCodes:       []any{float64(429)},
			expectHandleError: 0,
			expectUpstream:    1,
			expectStatusCode:  500,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			saveAndSetBaseURLs(t)

			upstream := &epFixedUpstream{statusCode: tt.upstreamStatus, body: tt.upstreamBody}
			repo := &epProviderRepo{}
			rlSvc := acct.NewHealthService(repo, nil, acct.HealthOptions{})

			provider := &acct.Record{
				ID:          100,
				Type:        capability.ProviderTypeAPIKey,
				Platform:    capability.PlatformAntigravity,
				Schedulable: true,
				Status:      billing.StatusActive,
				Concurrency: 1,
				Credentials: map[string]any{
					"custom_error_codes_enabled": true,
					"custom_error_codes":         tt.customCodes,
				},
			}

			svc := newAntigravityRetryFixture()
			svc.Policy = rlSvc

			var handleErrorCount int
			p := newRetryParams(provider, upstream, func(int, http.Header, []byte) {
				handleErrorCount++
			})

			adapter, input := svc.Bind(p)
			result, err := adapter.AntigravityRetryLoop(input)

			require.NoError(t, err)
			require.NotNil(t, result)
			require.NotNil(t, result.Resp)
			// The loop returns a caller-owned response reader; close it after
			// assertions and discard close errors because this fixture
			// observes status and callbacks.
			defer func() { _ = result.Resp.Body.Close() }()

			require.Equal(t, tt.expectStatusCode, result.Resp.StatusCode)
			require.Equal(t, tt.expectHandleError, handleErrorCount, "handleError call count")
			require.Equal(t, tt.expectUpstream, upstream.calls, "upstream call count")
		})
	}
}

// TestRetryLoop_ErrorPolicy_TempUnschedulable distinguishes matching
// overload/rate keywords from an unmatched temporary-unschedulable rule.
// Matching responses switch providers, while a short context deadline
// interrupts the default backoff.
func TestRetryLoop_ErrorPolicy_TempUnschedulable(t *testing.T) {
	tempRulesProvider := func(rules []any) *acct.Record {
		return &acct.Record{
			ID:          200,
			Type:        capability.ProviderTypeOAuth,
			Platform:    capability.PlatformAntigravity,
			Schedulable: true,
			Status:      billing.StatusActive,
			Concurrency: 1,
			Credentials: map[string]any{
				"temp_unschedulable_enabled": true,
				"temp_unschedulable_rules":   rules,
			},
		}
	}

	overloadedRule := map[string]any{
		"error_code":       float64(503),
		"keywords":         []any{"overloaded"},
		"duration_minutes": float64(10),
	}

	rateLimitRule := map[string]any{
		"error_code":       float64(429),
		"keywords":         []any{"rate limited keyword"},
		"duration_minutes": float64(5),
	}

	t.Run("503_overloaded_matches_rule", func(t *testing.T) {
		saveAndSetBaseURLs(t)

		upstream := &epFixedUpstream{statusCode: 503, body: `overloaded`}
		repo := &epProviderRepo{}
		rlSvc := acct.NewHealthService(repo, nil, acct.HealthOptions{})
		svc := newAntigravityRetryFixture()
		svc.Policy = rlSvc

		provider := tempRulesProvider([]any{overloadedRule})
		p := newRetryParams(provider, upstream, func(int, http.Header, []byte) {
			t.Error("handleError should not be called for temp unschedulable")
		})

		adapter, input := svc.Bind(p)
		result, err := adapter.AntigravityRetryLoop(input)

		require.Nil(t, result)
		var switchErr *antigravity.AntigravityProviderSwitchError
		require.ErrorAs(t, err, &switchErr)
		require.Equal(t, provider.ID, switchErr.OriginalProviderID)
		require.Equal(t, 1, upstream.calls, "should not retry")
	})

	t.Run("429_rate_limited_keyword_matches_rule", func(t *testing.T) {
		saveAndSetBaseURLs(t)

		upstream := &epFixedUpstream{statusCode: 429, body: `rate limited keyword`}
		repo := &epProviderRepo{}
		rlSvc := acct.NewHealthService(repo, nil, acct.HealthOptions{})
		svc := newAntigravityRetryFixture()
		svc.Policy = rlSvc

		provider := tempRulesProvider([]any{rateLimitRule})
		p := newRetryParams(provider, upstream, func(int, http.Header, []byte) {
			t.Error("handleError should not be called for temp unschedulable")
		})

		adapter, input := svc.Bind(p)
		result, err := adapter.AntigravityRetryLoop(input)

		require.Nil(t, result)
		var switchErr *antigravity.AntigravityProviderSwitchError
		require.ErrorAs(t, err, &switchErr)
		require.Equal(t, provider.ID, switchErr.OriginalProviderID)
		require.Equal(t, 1, upstream.calls, "should not retry")
	})

	t.Run("503_body_no_match_continues_default_retry", func(t *testing.T) {
		saveAndSetBaseURLs(t)

		upstream := &epFixedUpstream{statusCode: 503, body: `random`}
		repo := &epProviderRepo{}
		rlSvc := acct.NewHealthService(repo, nil, acct.HealthOptions{})
		svc := newAntigravityRetryFixture()
		svc.Policy = rlSvc

		provider := tempRulesProvider([]any{overloadedRule})

		// The unmatched temporary rule leaves generic retry backoff active; a
		// short deadline terminates that path without waiting for the full
		// outer retry budget.
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()

		p := newRetryParams(provider, upstream, func(int, http.Header, []byte) {
		})
		p.Context = ctx

		adapter, input := svc.Bind(p)
		result, err := adapter.AntigravityRetryLoop(input)

		require.NoError(t, err)
		require.Equal(t, 503, result.Resp.StatusCode)
		require.NoError(t, result.Resp.Body.Close())
		require.Equal(t, 1, upstream.calls)
	})
}

// TestRetryLoop_ErrorPolicy_NilRateLimitService leaves the policy service
// unset while repeatedly receiving generic HTTP 429 responses. The default
// backoff remains usable and exits with the context deadline.
func TestRetryLoop_ErrorPolicy_NilRateLimitService(t *testing.T) {
	saveAndSetBaseURLs(t)

	upstream := &epFixedUpstream{statusCode: 429, body: `{"error":"rate limited"}`}
	svc := newAntigravityRetryFixture()

	provider := &acct.Record{
		ID:          300,
		Type:        capability.ProviderTypeOAuth,
		Platform:    capability.PlatformAntigravity,
		Schedulable: true,
		Status:      billing.StatusActive,
		Concurrency: 1,
	}

	// Bound the generic backoff with a short deadline so the nil-policy case
	// observes context termination instead of waiting for all default retries.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	p := newRetryParams(provider, upstream, func(int, http.Header, []byte) {
	})
	p.Context = ctx

	// The unset policy service leaves the default retry path intact;
	// cancellation returns its deadline error after at least one upstream
	// exchange.
	adapter, input := svc.Bind(p)
	result, err := adapter.AntigravityRetryLoop(input)

	require.NoError(t, err)
	require.Equal(t, 429, result.Resp.StatusCode)
	require.NoError(t, result.Resp.Body.Close())
	require.Equal(t, 1, upstream.calls)
}

// TestRetryLoop_ErrorPolicy_NoPolicy_OriginalBehavior supplies a health
// service without custom error or temporary-unschedulable rules. Generic HTTP
// 429 exhausts the outer attempt budget before one error callback handles the
// returned response.
func TestRetryLoop_ErrorPolicy_NoPolicy_OriginalBehavior(t *testing.T) {
	saveAndSetBaseURLs(t)

	upstream := &epFixedUpstream{statusCode: 429, body: `{"error":"rate limited"}`}
	repo := &epProviderRepo{}
	rlSvc := acct.NewHealthService(repo, nil, acct.HealthOptions{})
	svc := newAntigravityRetryFixture()
	svc.Policy = rlSvc

	// This active OAuth fixture configures no policy rules; generic HTTP 429
	// therefore follows the outer retry budget before the final error
	// callback.
	provider := &acct.Record{
		ID:          400,
		Type:        capability.ProviderTypeOAuth,
		Platform:    capability.PlatformAntigravity,
		Schedulable: true,
		Status:      billing.StatusActive,
		Concurrency: 1,
	}

	var handleErrorCount int
	p := newRetryParams(provider, upstream, func(int, http.Header, []byte) {
		handleErrorCount++
	})

	adapter, input := svc.Bind(p)
	result, err := adapter.AntigravityRetryLoop(input)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Resp)
	// The loop returns a caller-owned response reader; close it after
	// assertions and discard close errors because this fixture observes status
	// and callbacks.
	defer func() { _ = result.Resp.Body.Close() }()

	require.Equal(t, http.StatusTooManyRequests, result.Resp.StatusCode)
	require.Equal(t, 1, upstream.calls, "ordinary status returns to the outer scheduler")
	require.Zero(t, handleErrorCount, "the caller owns final health observation")
}

// TestCustomErrorCode599_SkippedErrors_Return500_NoRateLimit configures only
// HTTP 599 and submits several other upstream errors. Every skip becomes HTTP
// 500 after one request, with no generic rate-limit or error writes.
func TestCustomErrorCode599_SkippedErrors_Return500_NoRateLimit(t *testing.T) {
	errorCodes := []int{429, 500, 503, 401, 403}

	for _, upstreamStatus := range errorCodes {
		t.Run(http.StatusText(upstreamStatus), func(t *testing.T) {
			saveAndSetBaseURLs(t)

			upstream := &epFixedUpstream{
				statusCode: upstreamStatus,
				body:       `{"error":"some upstream error"}`,
			}
			repo := &epTrackingRepo{}
			rlSvc := acct.NewHealthService(repo, nil, acct.HealthOptions{})
			svc := newAntigravityRetryFixture()
			svc.Policy = rlSvc

			provider := &acct.Record{
				ID:          500,
				Type:        capability.ProviderTypeAPIKey,
				Platform:    capability.PlatformAntigravity,
				Schedulable: true,
				Status:      billing.StatusActive,
				Concurrency: 1,
				Credentials: map[string]any{
					"custom_error_codes_enabled": true,
					"custom_error_codes":         []any{float64(599)},
				},
			}

			var handleErrorCount int
			p := newRetryParams(provider, upstream, func(int, http.Header, []byte) {
				handleErrorCount++
			})

			adapter, input := svc.Bind(p)
			result, err := adapter.AntigravityRetryLoop(input)

			require.NoError(t, err, "should not return error")
			require.NotNil(t, result, "result should not be nil")
			require.NotNil(t, result.Resp, "response should not be nil")
			// The loop returns a caller-owned response reader; close it after
			// assertions and discard close errors because this fixture
			// observes status and callbacks.
			defer func() { _ = result.Resp.Body.Close() }()

			// Skipped custom errors are returned as HTTP 500.
			require.Equal(t, http.StatusInternalServerError, result.Resp.StatusCode,
				"skipped error should return 500, not %d", upstreamStatus)

			require.Equal(t, 0, handleErrorCount,
				"handleError should NOT be called for skipped errors")

			require.Equal(t, 0, repo.rateLimitedCalls,
				"SetRateLimited should NOT be called for skipped errors")

			require.Equal(t, 0, repo.setErrCalls,
				"SetError should NOT be called for skipped errors")

			require.Equal(t, 1, upstream.calls,
				"should call upstream exactly once (no retry)")
		})
	}
}

// TestSetAntigravityModelRateLimits_GeminiWritesFamilyScope applies a reset
// window to a Gemini model through the health helper. It records the exact
// model key before the shared Antigravity Gemini-family key.
func TestSetAntigravityModelRateLimits_GeminiWritesFamilyScope(t *testing.T) {
	repo := &antigravityFamilyStoreFixture{}
	svc := &acct.AntigravityHealth{ModelKeys: AntigravityModelLimitKeys, Logf: func(string, ...any) {}}
	provider := &acct.Record{ID: 789, Platform: capability.PlatformAntigravity}
	resetAt := time.Now().Add(30 * time.Second)

	success := svc.SetAntigravityModelRateLimits(
		context.Background(),
		repo,
		provider,
		"gemini-3-pro",
		"[test]",
		429,
		resetAt,
		false,
	)

	require.True(t, success)
	require.Len(t, repo.modelRateLimitCalls, 2)
	require.Equal(t, "gemini-3-pro", repo.modelRateLimitCalls[0].modelKey)
	require.Equal(t, "antigravity:gemini", repo.modelRateLimitCalls[1].modelKey)
}

// TestSetAntigravityModelRateLimits_ClaudeDoesNotWriteGeminiScope applies a
// reset window to a Claude model through the same health helper. Only the
// exact Claude key is recorded.
func TestSetAntigravityModelRateLimits_ClaudeDoesNotWriteGeminiScope(t *testing.T) {
	repo := &antigravityFamilyStoreFixture{}
	svc := &acct.AntigravityHealth{ModelKeys: AntigravityModelLimitKeys, Logf: func(string, ...any) {}}
	provider := &acct.Record{ID: 790, Platform: capability.PlatformAntigravity}
	resetAt := time.Now().Add(30 * time.Second)

	success := svc.SetAntigravityModelRateLimits(
		context.Background(),
		repo,
		provider,
		"claude-sonnet-4-5",
		"[test]",
		429,
		resetAt,
		false,
	)

	require.True(t, success)
	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, "claude-sonnet-4-5", repo.modelRateLimitCalls[0].modelKey)
}

// TestApplyErrorPolicy compares absent rules, custom-code matches/skips and an
// overload rule mapped to a Claude model. The overload case writes a model
// scope and switches without a provider-wide temporary write.
func TestApplyErrorPolicy(t *testing.T) {
	tests := []struct {
		name              string       // Subtest case description.
		provider          *acct.Record // Provider carrying policy credentials.
		statusCode        int          // Upstream status under classification.
		body              []byte       // Upstream body under classification.
		expectedHandled   bool         // Expected policy handling decision.
		expectedStatus    int          // Expected classified output status.
		expectedSwitchErr bool         // Expected provider-switch error presence.
		handleErrorCalls  int          // Expected fallback callback count.
	}{
		{
			name: "none_not_handled",
			provider: &acct.Record{
				ID:       10,
				Type:     capability.ProviderTypeOAuth,
				Platform: capability.PlatformAntigravity,
			},
			statusCode:       500,
			body:             []byte(`"error"`),
			expectedHandled:  false,
			expectedStatus:   500, // passthrough
			handleErrorCalls: 0,
		},
		{
			name: "skipped_handled_no_handleError",
			provider: &acct.Record{
				ID:       11,
				Type:     capability.ProviderTypeAPIKey,
				Platform: capability.PlatformAntigravity,
				Credentials: map[string]any{
					"custom_error_codes_enabled": true,
					"custom_error_codes":         []any{float64(429)},
				},
			},
			statusCode:       500, // not in custom codes
			body:             []byte(`"error"`),
			expectedHandled:  true,
			expectedStatus:   http.StatusInternalServerError, // skipped → 500
			handleErrorCalls: 0,
		},
		{
			name: "matched_handled_calls_handleError",
			provider: &acct.Record{
				ID:       12,
				Type:     capability.ProviderTypeAPIKey,
				Platform: capability.PlatformAntigravity,
				Credentials: map[string]any{
					"custom_error_codes_enabled": true,
					"custom_error_codes":         []any{float64(500)},
				},
			},
			statusCode:       500,
			body:             []byte(`"error"`),
			expectedHandled:  true,
			expectedStatus:   500, // matched → original status
			handleErrorCalls: 1,
		},
		{
			name: "temp_unscheduled_returns_switch_error",
			provider: &acct.Record{
				ID:       13,
				Type:     capability.ProviderTypeOAuth,
				Platform: capability.PlatformAntigravity,
				Credentials: map[string]any{
					"model_mapping": map[string]any{
						"claude-sonnet-4-5": "claude-sonnet-4-5",
					},
					"temp_unschedulable_enabled": true,
					"temp_unschedulable_rules": []any{
						map[string]any{
							"error_code":       float64(503),
							"keywords":         []any{"overloaded"},
							"duration_minutes": float64(10),
						},
					},
				},
			},
			statusCode:        503,
			body:              []byte(`overloaded`),
			expectedHandled:   true,
			expectedStatus:    503, // temp_unscheduled → original status
			expectedSwitchErr: true,
			handleErrorCalls:  0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &antigravityPolicyStoreFixture{}
			rlSvc := acct.NewHealthService(repo, nil, acct.HealthOptions{})
			svc := newAntigravityPolicyFixture(repo, rlSvc)

			var handleErrorCount int
			p := AntigravityRetryRequest{
				Context:        context.Background(),
				Prefix:         "[test]",
				Provider:       tt.provider,
				RequestedModel: "claude-sonnet-4-5",
				HandleError: func(int, http.Header, []byte) {
					handleErrorCount++
				},
			}

			handled, outStatus, retErr := svc.applyPolicy(p, tt.statusCode, http.Header{}, tt.body)

			require.Equal(t, tt.expectedHandled, handled, "handled mismatch")
			require.Equal(t, tt.expectedStatus, outStatus, "outStatus mismatch")
			require.Equal(t, tt.handleErrorCalls, handleErrorCount, "handleError call count mismatch")

			if tt.expectedSwitchErr {
				var switchErr *antigravity.AntigravityProviderSwitchError
				require.ErrorAs(t, retErr, &switchErr)
				require.Equal(t, tt.provider.ID, switchErr.OriginalProviderID)
				require.Zero(t, repo.tempCalls)
				require.Len(t, repo.modelRateLimitCalls, 1)
				require.Equal(t, "claude-sonnet-4-5", repo.modelRateLimitCalls[0].scope)
			} else {
				require.NoError(t, retErr)
			}
		})
	}
}

// TestApplyErrorPolicy_GeminiRateLimitBypassesCustomSkip submits a Gemini rate
// limit excluded by the configured custom codes. Model handling still records
// both scopes and clears the bound sticky session before fallback.
func TestApplyErrorPolicy_GeminiRateLimitBypassesCustomSkip(t *testing.T) {
	repo := &antigravityPolicyStoreFixture{}
	var cleared []struct {
		groupID     int64  // Group owning the cleared session.
		sessionHash string // Hash identifying the cleared session.
	}
	rlSvc := acct.NewHealthService(repo, nil, acct.HealthOptions{})
	svc := newAntigravityPolicyFixture(repo, rlSvc)

	provider := &acct.Record{
		ID:       31,
		Type:     capability.ProviderTypeAPIKey,
		Platform: capability.PlatformAntigravity,
		Credentials: map[string]any{
			"custom_error_codes_enabled": true,
			"custom_error_codes":         []any{float64(500)},
		},
	}
	body := []byte(`{
		"error": {
			"status": "RESOURCE_EXHAUSTED",
			"details": [
				{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "metadata": {"model": "gemini-3-flash"}, "reason": "RATE_LIMIT_EXCEEDED"},
				{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "15s"}
			]
		}
	}`)
	p := AntigravityRetryRequest{
		Context:    context.Background(),
		Prefix:     "[test]",
		Provider:   provider,
		ModelStore: repo,
		// Record the bound group and session hash when model handling clears
		// affinity, so policy ordering is observed independently of any
		// external cache implementation.
		ClearSticky: func() {
			cleared = append(cleared, struct {
				groupID     int64  // Group owning the cleared session.
				sessionHash string // Hash identifying the cleared session.
			}{42, "gemini:sticky"})
		},
		HandleError: func(int, http.Header, []byte) {
			t.Fatal("model rate limit should be handled before custom error fallback")
		},
	}

	handled, outStatus, retErr := svc.applyPolicy(p, http.StatusTooManyRequests, http.Header{}, body)

	require.True(t, handled)
	require.Equal(t, http.StatusTooManyRequests, outStatus)
	require.NoError(t, retErr)
	require.Len(t, repo.modelRateLimitCalls, 2)
	require.Equal(t, "gemini-3-flash", repo.modelRateLimitCalls[0].modelKey)
	require.Equal(t, "antigravity:gemini", repo.modelRateLimitCalls[1].modelKey)
	require.Len(t, cleared, 1)
	require.Equal(t, int64(42), cleared[0].groupID)
	require.Equal(t, "gemini:sticky", cleared[0].sessionHash)
}

// TestAntigravityRetryLoop_NoURLFallback_UsesConfiguredBaseURL makes the first
// configured endpoint fail while other URLs would succeed. Every outer attempt
// stays on the configured endpoint, and its availability ordering remains
// unchanged.
func TestAntigravityRetryLoop_NoURLFallback_UsesConfiguredBaseURL(t *testing.T) {
	// Clear the forwarding override so endpoint resolution uses this case's
	// configured base list; testing restores the previous environment value
	// after the case completes.

	// Copy the global endpoint slice before replacing it and retain the
	// current availability tracker; these fixtures share process-wide retry
	// inputs and run serially.
	oldBaseURLs := append([]string(nil), antigravity.BaseURLs...)
	oldAvailability := antigravity.DefaultURLAvailability
	// Restore both process-wide inputs when this case returns, including the
	// previous tracker so later tests retain their original availability
	// state.
	defer func() {
		antigravity.BaseURLs = oldBaseURLs
		antigravity.DefaultURLAvailability = oldAvailability
	}()

	base1 := "https://ag-1.test"
	base2 := "https://ag-2.test"
	antigravity.BaseURLs = []string{base1, base2}
	antigravity.DefaultURLAvailability = antigravity.NewURLAvailability(time.Minute)

	upstream := &stubAntigravityUpstream{firstBase: base1, secondBase: base2}
	provider := &acct.Record{
		ID:          1,
		Name:        "acc-1",
		Platform:    capability.PlatformAntigravity,
		Schedulable: true,
		Status:      billing.StatusActive,
		Concurrency: 1,
	}

	var handleErrorCalled bool
	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(AntigravityRetryRequest{
		Prefix:      "[test]",
		Context:     context.Background(),
		Provider:    provider,
		ProxyURL:    "",
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"input":"test"}`),
		Do: func(req *http.Request) (*http.Response, error) {
			return upstream.Do(req, "", provider.ID, provider.Concurrency)
		},
		RequestedModel: "claude-sonnet-4-5",
		HandleError: func(int, http.Header, []byte) {
			handleErrorCalled = true
		},
	})
	result, err := adapter.AntigravityRetryLoop(input)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Resp)
	// The loop returns a caller-owned response reader; close it after
	// assertions and discard close errors because this fixture observes status
	// and callbacks.
	defer func() { _ = result.Resp.Body.Close() }()
	require.Equal(t, http.StatusTooManyRequests, result.Resp.StatusCode)
	require.False(t, handleErrorCalled, "the caller owns final health observation")
	require.Len(t, upstream.calls, 1)
	for _, callURL := range upstream.calls {
		require.True(t, strings.HasPrefix(callURL, base1))
	}

	available := antigravity.DefaultURLAvailability.GetAvailableURLsWithBase(antigravity.BaseURLs)
	require.NotEmpty(t, available)
	require.Equal(t, base1, available[0])
}

// TestAntigravityRetryLoop_PaidTierFallsBackFromDailyToProdOn404AndURLRateLimit
// configures a paid Pro Antigravity provider with [daily, prod] candidate
// endpoints. It verifies 404 Not Found and URL-level 429 on daily advance the
// request to prod within the same retry loop.
func TestAntigravityRetryLoop_PaidTierFallsBackFromDailyToProdOn404AndURLRateLimit(t *testing.T) {
	oldBaseURLs := append([]string(nil), antigravity.BaseURLs...)
	oldAvailability := antigravity.DefaultURLAvailability
	defer func() {
		antigravity.BaseURLs = oldBaseURLs
		antigravity.DefaultURLAvailability = oldAvailability
	}()

	prodURL := "https://ag-prod.test"
	dailyURL := "https://ag-daily.test"
	antigravity.BaseURLs = []string{prodURL, dailyURL}

	provider := &acct.Record{
		ID:          2,
		Name:        "paid-pro",
		Platform:    capability.PlatformAntigravity,
		Type:        capability.ProviderTypeOAuth,
		Schedulable: true,
		Status:      billing.StatusActive,
		Concurrency: 1,
		Credentials: map[string]any{"plan_type": "Pro"},
	}

	// Case 1: 404 on daily falls back to prod.
	antigravity.DefaultURLAvailability = antigravity.NewURLAvailability(time.Minute)
	var calls404 []string
	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(AntigravityRetryRequest{
		Prefix:      "[test-404]",
		Context:     context.Background(),
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"input":"test"}`),
		Do: func(req *http.Request) (*http.Response, error) {
			calls404 = append(calls404, req.URL.String())
			if strings.HasPrefix(req.URL.String(), dailyURL) {
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"error":{"code":404,"message":"model not on daily"}}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
			}, nil
		},
		RequestedModel: "gemini-2.5-pro",
		HandleError:    func(int, http.Header, []byte) {},
	})
	res404, err := adapter.AntigravityRetryLoop(input)
	require.NoError(t, err)
	require.NotNil(t, res404)
	defer func() { _ = res404.Resp.Body.Close() }()
	require.Equal(t, http.StatusOK, res404.Resp.StatusCode)
	require.Len(t, calls404, 2)
	require.True(t, strings.HasPrefix(calls404[0], dailyURL))
	require.True(t, strings.HasPrefix(calls404[1], prodURL))

	// Case 2: URL-level 429 on daily marks daily unavailable and falls back to prod.
	antigravity.DefaultURLAvailability = antigravity.NewURLAvailability(time.Minute)
	var calls429 []string
	adapter429, input429 := svc.Bind(AntigravityRetryRequest{
		Prefix:      "[test-429]",
		Context:     context.Background(),
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"input":"test"}`),
		Do: func(req *http.Request) (*http.Response, error) {
			calls429 = append(calls429, req.URL.String())
			if strings.HasPrefix(req.URL.String(), dailyURL) {
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED"}}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
			}, nil
		},
		RequestedModel: "gemini-2.5-pro",
		HandleError:    func(int, http.Header, []byte) {},
	})
	res429, err := adapter429.AntigravityRetryLoop(input429)
	require.NoError(t, err)
	require.NotNil(t, res429)
	defer func() { _ = res429.Resp.Body.Close() }()
	require.Equal(t, http.StatusOK, res429.Resp.StatusCode)
	require.Len(t, calls429, 2)
	require.True(t, strings.HasPrefix(calls429[0], dailyURL))
	require.True(t, strings.HasPrefix(calls429[1], prodURL))
}

// TestAntigravityRetryLoop_PreCheck_SwitchesWhenRateLimited starts with a
// short active Claude model window. Prechecking switches
// providers with the expected identity and model before any upstream request.
func TestAntigravityRetryLoop_PreCheck_SwitchesWhenRateLimited(t *testing.T) {
	upstream := &recordingOKUpstream{}
	provider := &acct.Record{
		ID:          1,
		Name:        "acc-1",
		Platform:    capability.PlatformAntigravity,
		Schedulable: true,
		Status:      billing.StatusActive,
		Concurrency: 1,
		Extra: map[string]any{
			"model_rate_limits": map[string]any{
				"claude-sonnet-4-5": map[string]any{
					"rate_limit_reset_at": time.Now().Add(2 * time.Second).Format(time.RFC3339),
				},
			},
		},
	}

	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(AntigravityRetryRequest{
		Context:        context.Background(),
		Prefix:         "[test]",
		Provider:       provider,
		AccessToken:    "token",
		Action:         "generateContent",
		Body:           []byte(`{"input":"test"}`),
		RequestedModel: "claude-sonnet-4-5",
		Do: func(req *http.Request) (*http.Response, error) {
			return upstream.Do(req, "", provider.ID, provider.Concurrency)
		},
		HandleError: func(int, http.Header, []byte) {
		},
	})
	result, err := adapter.AntigravityRetryLoop(input)

	require.Nil(t, result)
	var switchErr *antigravity.AntigravityProviderSwitchError
	require.ErrorAs(t, err, &switchErr)
	require.Equal(t, provider.ID, switchErr.OriginalProviderID)
	require.Equal(t, "claude-sonnet-4-5", switchErr.RateLimitedModel)
	require.Equal(t, 0, upstream.calls, "should not call upstream when switching on pre-check")
}

// TestAntigravityRetryLoop_PreCheck_SwitchesWhenRemainingLong starts with a
// longer active Claude model window. The same precheck
// returns a provider switch without sending an upstream request.
func TestAntigravityRetryLoop_PreCheck_SwitchesWhenRemainingLong(t *testing.T) {
	upstream := &recordingOKUpstream{}
	provider := &acct.Record{
		ID:          2,
		Name:        "acc-2",
		Platform:    capability.PlatformAntigravity,
		Schedulable: true,
		Status:      billing.StatusActive,
		Concurrency: 1,
		Extra: map[string]any{
			"model_rate_limits": map[string]any{
				"claude-sonnet-4-5": map[string]any{
					"rate_limit_reset_at": time.Now().Add(11 * time.Second).Format(time.RFC3339),
				},
			},
		},
	}

	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(AntigravityRetryRequest{
		Context:        context.Background(),
		Prefix:         "[test]",
		Provider:       provider,
		AccessToken:    "token",
		Action:         "generateContent",
		Body:           []byte(`{"input":"test"}`),
		RequestedModel: "claude-sonnet-4-5",
		Do: func(req *http.Request) (*http.Response, error) {
			return upstream.Do(req, "", provider.ID, provider.Concurrency)
		},
		HandleError: func(int, http.Header, []byte) {
		},
	})
	result, err := adapter.AntigravityRetryLoop(input)

	require.Nil(t, result)
	var switchErr *antigravity.AntigravityProviderSwitchError
	require.ErrorAs(t, err, &switchErr)
	require.Equal(t, provider.ID, switchErr.OriginalProviderID)
	require.Equal(t, "claude-sonnet-4-5", switchErr.RateLimitedModel)
	require.Equal(t, 0, upstream.calls, "should not call upstream when switching on pre-check")
}

// TestHandleSmartRetry_URLLevelRateLimit submits generic resource exhaustion
// while another URL remains in the attempt input. Handling requests URL
// continuation without a response, provider switch or terminal error.
func TestHandleSmartRetry_URLLevelRateLimit(t *testing.T) {
	provider := &acct.Record{
		ID:       1,
		Name:     "acc-1",
		Type:     capability.ProviderTypeOAuth,
		Platform: capability.PlatformAntigravity,
	}

	respBody := []byte(`{"error":{"message":"Resource has been exhausted"}}`)
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{},
		Body:       io.NopCloser(bytes.NewReader(respBody)),
	}

	params := AntigravityRetryRequest{
		Context:     context.Background(),
		Prefix:      "[test]",
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"input":"test"}`),
		HandleError: func(int, http.Header, []byte) {
		},
	}

	availableURLs := []string{"https://ag-1.test", "https://ag-2.test"}

	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(params)
	result := adapter.HandleSmartRetry(input, resp, respBody, "https://ag-1.test", 0, availableURLs)

	require.NotNil(t, result)
	require.Equal(t, antigravity.SmartRetryActionContinueURL, result.Action)
	require.Nil(t, result.Resp)
	require.Nil(t, result.Err)
	require.Nil(t, result.SwitchError)
}

// TestHandleSmartRetry_LongDelay_ReturnsSwitchError submits a model retry
// delay above the short-retry threshold for one provider. The result
// records the model window and identifies the affected provider and model.
func TestHandleSmartRetry_LongDelay_ReturnsSwitchError(t *testing.T) {
	repo := &antigravityRetryStoreFixture{}
	provider := &acct.Record{
		ID:       1,
		Name:     "acc-1",
		Type:     capability.ProviderTypeOAuth,
		Platform: capability.PlatformAntigravity,
	}

	// A delay above the seven-second threshold requests a provider switch.
	respBody := []byte(`{
		"error": {
			"status": "RESOURCE_EXHAUSTED",
			"details": [
				{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "metadata": {"model": "claude-sonnet-4-5"}, "reason": "RATE_LIMIT_EXCEEDED"},
				{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "15s"}
			]
		}
	}`)
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{},
		Body:       io.NopCloser(bytes.NewReader(respBody)),
	}

	params := AntigravityRetryRequest{
		Context:     context.Background(),
		Prefix:      "[test]",
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"input":"test"}`),
		ModelStore:  repo,
		HandleError: func(int, http.Header, []byte) {
		},
	}

	availableURLs := []string{"https://ag-1.test"}

	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(params)
	result := adapter.HandleSmartRetry(input, resp, respBody, "https://ag-1.test", 0, availableURLs)

	require.NotNil(t, result)
	require.Equal(t, antigravity.SmartRetryActionBreakWithResp, result.Action)
	require.Nil(t, result.Resp, "should not return resp when switchError is set")
	require.Nil(t, result.Err)
	require.NotNil(t, result.SwitchError, "should return switchError for long delay")
	require.Equal(t, provider.ID, result.SwitchError.OriginalProviderID)
	require.Equal(t, "claude-sonnet-4-5", result.SwitchError.RateLimitedModel)

	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, "claude-sonnet-4-5", repo.modelRateLimitCalls[0].modelKey)
}

// TestHandleSmartRetry_NonAntigravityProvider_ContinuesDefaultLogic pairs
// Antigravity-shaped rate-limit details with an Anthropic provider. Platform
// handling declines the response and leaves default retry processing to its
// caller.
func TestHandleSmartRetry_NonAntigravityProvider_ContinuesDefaultLogic(t *testing.T) {
	provider := &acct.Record{
		ID:       4,
		Name:     "acc-4",
		Type:     capability.ProviderTypeAPIKey,
		Platform: capability.PlatformAnthropic,
	}

	// Antigravity model-limit handling does not apply to an Anthropic provider.
	respBody := []byte(`{
		"error": {
			"status": "RESOURCE_EXHAUSTED",
			"details": [
				{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "metadata": {"model": "claude-sonnet-4-5"}, "reason": "RATE_LIMIT_EXCEEDED"},
				{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "15s"}
			]
		}
	}`)
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{},
		Body:       io.NopCloser(bytes.NewReader(respBody)),
	}

	params := AntigravityRetryRequest{
		Context:     context.Background(),
		Prefix:      "[test]",
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"input":"test"}`),
		HandleError: func(int, http.Header, []byte) {
		},
	}

	availableURLs := []string{"https://ag-1.test"}

	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(params)
	result := adapter.HandleSmartRetry(input, resp, respBody, "https://ag-1.test", 0, availableURLs)

	require.NotNil(t, result)
	require.Equal(t, antigravity.SmartRetryActionContinue, result.Action, "non-Antigravity platform provider should continue default logic")
	require.Nil(t, result.Resp)
	require.Nil(t, result.Err)
	require.Nil(t, result.SwitchError)
}

// TestHandleSmartRetry_NonModelRateLimit_ContinuesDefaultLogic submits HTTP
// 429 with RetryInfo but no recognized model-limit or capacity reason.
// Handling continues without returning a response, switch or terminal error.
func TestHandleSmartRetry_NonModelRateLimit_ContinuesDefaultLogic(t *testing.T) {
	provider := &acct.Record{
		ID:       5,
		Name:     "acc-5",
		Type:     capability.ProviderTypeOAuth,
		Platform: capability.PlatformAntigravity,
	}

	// The 429 lacks a model-limit or capacity-exhaustion reason.
	respBody := []byte(`{
		"error": {
			"status": "RESOURCE_EXHAUSTED",
			"details": [
				{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "5s"}
			],
			"message": "Quota exceeded"
		}
	}`)
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{},
		Body:       io.NopCloser(bytes.NewReader(respBody)),
	}

	params := AntigravityRetryRequest{
		Context:     context.Background(),
		Prefix:      "[test]",
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"input":"test"}`),
		HandleError: func(int, http.Header, []byte) {
		},
	}

	availableURLs := []string{"https://ag-1.test"}

	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(params)
	result := adapter.HandleSmartRetry(input, resp, respBody, "https://ag-1.test", 0, availableURLs)

	require.NotNil(t, result)
	require.Equal(t, antigravity.SmartRetryActionContinue, result.Action, "non-model rate limit should continue default logic")
	require.Nil(t, result.Resp)
	require.Nil(t, result.Err)
	require.Nil(t, result.SwitchError)
}

// TestHandleSmartRetry_ExactlyAtThreshold_ReturnsSwitchError supplies the
// seven-second boundary as the parsed model delay. The boundary takes the
// provider-switch path and retains the Gemini model identity.
func TestHandleSmartRetry_ExactlyAtThreshold_ReturnsSwitchError(t *testing.T) {
	repo := &antigravityRetryStoreFixture{}
	provider := &acct.Record{
		ID:       6,
		Name:     "acc-6",
		Type:     capability.ProviderTypeOAuth,
		Platform: capability.PlatformAntigravity,
	}

	// The threshold itself takes the provider-switch path.
	respBody := []byte(`{
		"error": {
			"status": "RESOURCE_EXHAUSTED",
			"details": [
				{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "metadata": {"model": "gemini-pro"}, "reason": "RATE_LIMIT_EXCEEDED"},
				{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "7s"}
			]
		}
	}`)
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{},
		Body:       io.NopCloser(bytes.NewReader(respBody)),
	}

	params := AntigravityRetryRequest{
		Context:     context.Background(),
		Prefix:      "[test]",
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"input":"test"}`),
		ModelStore:  repo,
		HandleError: func(int, http.Header, []byte) {
		},
	}

	availableURLs := []string{"https://ag-1.test"}

	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(params)
	result := adapter.HandleSmartRetry(input, resp, respBody, "https://ag-1.test", 0, availableURLs)

	require.NotNil(t, result)
	require.Equal(t, antigravity.SmartRetryActionBreakWithResp, result.Action)
	require.Nil(t, result.Resp)
	require.NotNil(t, result.SwitchError, "exactly at threshold should return switchError")
	require.Equal(t, "gemini-pro", result.SwitchError.RateLimitedModel)
}

// TestAntigravityRetryLoop_HandleSmartRetry_SwitchError_Propagates sends the
// outer loop a long model rate limit. It returns no
// response and preserves the switch error's provider and model identity.
func TestAntigravityRetryLoop_HandleSmartRetry_SwitchError_Propagates(t *testing.T) {
	respBody := []byte(`{
		"error": {
			"status": "RESOURCE_EXHAUSTED",
			"details": [
				{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "metadata": {"model": "claude-opus-4-6"}, "reason": "RATE_LIMIT_EXCEEDED"},
				{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "30s"}
			]
		}
	}`)
	rateLimitResp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{},
		Body:       io.NopCloser(bytes.NewReader(respBody)),
	}
	upstream := &mockSmartRetryUpstream{
		responses: []*http.Response{rateLimitResp},
		errors:    []error{nil},
	}

	repo := &antigravityRetryStoreFixture{}
	provider := &acct.Record{
		ID:          7,
		Name:        "acc-7",
		Type:        capability.ProviderTypeOAuth,
		Platform:    capability.PlatformAntigravity,
		Schedulable: true,
		Status:      billing.StatusActive,
		Concurrency: 1,
	}

	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(AntigravityRetryRequest{
		Context:     context.Background(),
		Prefix:      "[test]",
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"input":"test"}`),
		Do: func(req *http.Request) (*http.Response, error) {
			return upstream.Do(req, "", provider.ID, provider.Concurrency)
		},
		ModelStore: repo,
		HandleError: func(int, http.Header, []byte) {
		},
	})
	result, err := adapter.AntigravityRetryLoop(input)

	require.Nil(t, result, "should not return result when switchError")
	require.NotNil(t, err, "should return error")

	var switchErr *antigravity.AntigravityProviderSwitchError
	require.ErrorAs(t, err, &switchErr, "error should be AntigravityProviderSwitchError")
	require.Equal(t, provider.ID, switchErr.OriginalProviderID)
	require.Equal(t, "claude-opus-4-6", switchErr.RateLimitedModel)
}

// TestHandleSmartRetry_NoRetryDelay_UsesDefaultRateLimit omits RetryInfo from
// a recognized model rate-limit response. Handling switches the limited
// provider and records its model without asserting an exact default reset
// duration.
func TestHandleSmartRetry_NoRetryDelay_UsesDefaultRateLimit(t *testing.T) {
	repo := &antigravityRetryStoreFixture{}
	provider := &acct.Record{
		ID:       9,
		Name:     "acc-9",
		Type:     capability.ProviderTypeOAuth,
		Platform: capability.PlatformAntigravity,
	}

	// A missing retryDelay uses the default model-limit duration.
	respBody := []byte(`{
		"error": {
			"status": "RESOURCE_EXHAUSTED",
			"details": [
				{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "metadata": {"model": "claude-sonnet-4-5"}, "reason": "RATE_LIMIT_EXCEEDED"}
			],
			"message": "You have exhausted your capacity on this model."
		}
	}`)
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{},
		Body:       io.NopCloser(bytes.NewReader(respBody)),
	}

	params := AntigravityRetryRequest{
		Context:     context.Background(),
		Prefix:      "[test]",
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"input":"test"}`),
		ModelStore:  repo,
		HandleError: func(int, http.Header, []byte) {
		},
	}

	availableURLs := []string{"https://ag-1.test"}

	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(params)
	result := adapter.HandleSmartRetry(input, resp, respBody, "https://ag-1.test", 0, availableURLs)

	require.NotNil(t, result)
	require.Equal(t, antigravity.SmartRetryActionBreakWithResp, result.Action)
	require.Nil(t, result.Resp, "should not return resp when switchError is set")
	require.NotNil(t, result.SwitchError, "should return switchError for no retryDelay")
	require.Equal(t, "claude-sonnet-4-5", result.SwitchError.RateLimitedModel)

	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, "claude-sonnet-4-5", repo.modelRateLimitCalls[0].modelKey)
}

// TestHandleSmartRetry_LongDelay_StickySession_ClearsSession binds a
// sticky-clear callback before submitting a long model delay. The
// provider-switch result follows one deletion using the configured group and
// session hash.
func TestHandleSmartRetry_LongDelay_StickySession_ClearsSession(t *testing.T) {
	repo := &antigravityRetryStoreFixture{}
	cache := &stubSmartRetryCache{}
	provider := &acct.Record{
		ID:       14,
		Name:     "acc-14",
		Type:     capability.ProviderTypeOAuth,
		Platform: capability.PlatformAntigravity,
	}

	respBody := []byte(`{
		"error": {
			"status": "RESOURCE_EXHAUSTED",
			"details": [
				{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "metadata": {"model": "claude-sonnet-4-5"}, "reason": "RATE_LIMIT_EXCEEDED"},
				{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "15s"}
			]
		}
	}`)
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{},
		Body:       io.NopCloser(bytes.NewReader(respBody)),
	}

	params := AntigravityRetryRequest{
		Context:     context.Background(),
		Prefix:      "[test]",
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"input":"test"}`),
		ModelStore:  repo,
		// Bind deletion to group 42 and sticky-hash-long-delay so assertions
		// observe the exact session identity; the fixture always succeeds and
		// its ignored error does not affect retry results.
		ClearSticky: func() { _ = cache.DeleteSessionProviderID(context.Background(), 42, "sticky-hash-long-delay") },
		HandleError: func(int, http.Header, []byte) {
		},
	}

	availableURLs := []string{"https://ag-1.test"}

	svc := newAntigravityRetryFixture()
	adapter, input := svc.Bind(params)
	result := adapter.HandleSmartRetry(input, resp, respBody, "https://ag-1.test", 0, availableURLs)

	require.NotNil(t, result)
	require.Equal(t, antigravity.SmartRetryActionBreakWithResp, result.Action)
	require.NotNil(t, result.SwitchError)

	require.Len(t, cache.deleteCalls, 1, "long delay path should clear sticky session in handleSmartRetry")
	require.Equal(t, int64(42), cache.deleteCalls[0].groupID)
	require.Equal(t, "sticky-hash-long-delay", cache.deleteCalls[0].sessionHash)
}

// Do counts a serial exchange and returns the configured status and body
// without inspecting routing inputs. Each response owns a fresh reader that
// its consumer may read and close.
func (u *epFixedUpstream) Do(req *http.Request, proxyURL string, providerID int64, providerConcurrency int) (*http.Response, error) {
	u.calls++
	return &http.Response{
		StatusCode: u.statusCode,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(u.body)),
	}, nil
}

// DoWithTLS delegates to the same fixed-response transport and counter. The
// supplied TLS profile is ignored because this fixture models response
// handling without opening a connection.
func (u *epFixedUpstream) DoWithTLS(req *http.Request, proxyURL string, providerID int64, providerConcurrency int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, providerID, providerConcurrency)
}

// SetTempUnschedulable counts a provider-wide temporary health write and
// succeeds.
func (r *epProviderRepo) SetTempUnschedulable(_ context.Context, _ int64, _ time.Time, _ string) error {
	r.tempCalls++
	return nil
}

// SetError counts a generic provider error write and succeeds.
func (r *epProviderRepo) SetError(_ context.Context, _ int64, _ string) error {
	r.setErrCalls++
	return nil
}

// saveAndSetBaseURLs installs one deterministic endpoint and a fresh
// availability tracker. Its test cleanup restores the copied endpoint list and
// previous tracker; callers must keep these process-wide mutations serial.
func saveAndSetBaseURLs(t *testing.T) {
	t.Helper()
	// Copy the process-wide endpoints and retain their availability tracker
	// before installing the isolated test endpoint; callers must avoid
	// parallel mutation of these inputs.
	oldBaseURLs := append([]string(nil), antigravity.BaseURLs...)
	oldAvail := antigravity.DefaultURLAvailability
	antigravity.BaseURLs = []string{"https://ep-test.example"}
	antigravity.DefaultURLAvailability = antigravity.NewURLAvailability(time.Minute)
	// Restore the saved endpoint list and tracker after the owning test
	// completes, including cleanup registered by nested nonparallel cases.
	t.Cleanup(func() {
		antigravity.BaseURLs = oldBaseURLs
		antigravity.DefaultURLAvailability = oldAvail
	})
}

// newRetryParams binds a fixed transport, Claude model, request body and error
// callback to the supplied provider. Provider and transport must be non-nil
// when its Do callback executes; callers may replace the background context.
func newRetryParams(provider *acct.Record, upstream *epFixedUpstream, handleError func(int, http.Header, []byte)) AntigravityRetryRequest {
	return AntigravityRetryRequest{
		Context:     context.Background(),
		Prefix:      "[ep-test]",
		Provider:    provider,
		AccessToken: "token",
		Action:      "generateContent",
		Body:        []byte(`{"input":"test"}`),
		Do: func(req *http.Request) (*http.Response, error) {
			return upstream.Do(req, "", provider.ID, provider.Concurrency)
		},
		RequestedModel: "claude-sonnet-4-5",
		HandleError:    handleError,
	}
}

// SetRateLimited counts a generic rate-limit write and retains its provider
// ID.
func (r *epTrackingRepo) SetRateLimited(_ context.Context, id int64, _ time.Time) error {
	r.rateLimitedCalls++
	r.rateLimitedID = id
	return nil
}

// SetError counts a generic error write and retains its provider ID.
func (r *epTrackingRepo) SetError(_ context.Context, id int64, _ string) error {
	r.setErrCalls++
	r.setErrID = id
	return nil
}

// SetTempUnschedulable counts a provider-wide temporary write without
// retaining its parameters.
func (r *epTrackingRepo) SetTempUnschedulable(_ context.Context, _ int64, _ time.Time, _ string) error {
	r.tempCalls++
	return nil
}

// SetModelRateLimit accepts model writes without recording or updating
// provider state.
func (r *epProviderRepo) SetModelRateLimit(context.Context, int64, string, time.Time, ...string) error {
	return nil
}

// SetModelRateLimit succeeds without changing the separately observed
// provider-level counters.
func (r *epTrackingRepo) SetModelRateLimit(context.Context, int64, string, time.Time, ...string) error {
	return nil
}

// SetModelRateLimit appends the requested scope key in call order.
func (s *antigravityFamilyStoreFixture) SetModelRateLimit(_ context.Context, _ int64, key string, _ time.Time, _ ...string) error {
	s.modelRateLimitCalls = append(s.modelRateLimitCalls, struct {
		modelKey string /* Requested model or family key. */
	}{key})
	return nil
}

// SetTempUnschedulable counts provider-wide temporary writes independently of
// model scopes.
func (s *antigravityPolicyStoreFixture) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	s.tempCalls++
	return nil
}

// SetModelRateLimit records the requested key in both scope and modelKey
// observations.
func (s *antigravityPolicyStoreFixture) SetModelRateLimit(_ context.Context, _ int64, key string, _ time.Time, _ ...string) error {
	s.modelRateLimitCalls = append(s.modelRateLimitCalls, struct { /* scope records the health scope; modelKey records the model
		assertion key. Both retain the same argument without normalization, so
		the duplicated observations do not represent independently selected scopes. */
		scope, modelKey string
	}{key, key})
	return nil
}

// UpdateExtra accepts extra-data writes without recording or applying the
// supplied values.
func (s *antigravityPolicyStoreFixture) UpdateExtra(context.Context, int64, map[string]any) error {
	return nil
}

// newAntigravityPolicyFixture wires policy evaluation to the recording model
// store and production scope mapping. Its logging callbacks discard output,
// and it supplies no network transport for request execution.
func newAntigravityPolicyFixture(store *antigravityPolicyStoreFixture, policy *acct.HealthService) *AntigravityRetry {
	return &AntigravityRetry{Policy: policy, Health: &acct.AntigravityHealth{Store: store, ModelKeys: AntigravityModelLimitKeys, Info: func(string, ...any) {}, Logf: func(string, ...any) {}}}
}

// Do records each request URL and returns HTTP 429 for the firstBase prefix.
// Every other URL receives HTTP 200; secondBase does not participate in
// response selection, and each body has a fresh reader.
func (s *stubAntigravityUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	url := req.URL.String()
	s.calls = append(s.calls, url)
	if strings.HasPrefix(url, s.firstBase) {
		return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"Resource has been exhausted"}}`))}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok"))}, nil
}

// Do counts each serial exchange and returns a fresh HTTP 200 response.
// Routing arguments are unused, and the caller consumes and closes the newly
// allocated response body.
func (r *recordingOKUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	r.calls++
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok"))}, nil
}

// DeleteSessionProviderID records the supplied group and session hash and
// always succeeds.
func (c *stubSmartRetryCache) DeleteSessionProviderID(_ context.Context, groupID int64, sessionHash string) error {
	c.deleteCalls = append(c.deleteCalls, deleteSessionCall{groupID: groupID, sessionHash: sessionHash})
	return nil
}

// Do captures the URL, user agent and request bytes before selecting the next
// configured response. Request and URL must be non-nil, error entries must
// cover every selected response slot, and calls must remain serial. A nil
// response returns its paired error; exhausting the list returns an empty
// exchange unless repeatLast selects the final slot.
//
// Response bodies are read once into a byte cache and the original reader is
// closed. Each non-nil result shallow-copies the response and replaces its
// cached body with a fresh reader, while headers and other referenced values
// remain shared. Read and close errors are discarded by this fixture;
// request-body replacement retains the captured bytes without closing the
// previous request reader.
func (m *mockSmartRetryUpstream) Do(req *http.Request, proxyURL string, providerID int64, providerConcurrency int) (*http.Response, error) {
	idx := m.callIdx
	m.calls = append(m.calls, req.URL.String())
	m.userAgents = append(m.userAgents, req.Header.Get("User-Agent"))
	// Capture request bytes and replace the consumed reader for later
	// inspection; read errors retain partial bytes, and this fixture does not
	// close the old request body.
	if req != nil && req.Body != nil {
		body, _ := io.ReadAll(req.Body)
		m.requestBodies = append(m.requestBodies, body)
		req.Body = io.NopCloser(bytes.NewReader(body))
	} else {
		m.requestBodies = append(m.requestBodies, nil)
	}
	m.callIdx++

	// Sequence exhaustion either produces an empty exchange or reuses the
	// final configured response/error pair; every transport call still
	// advances the captured call index.
	respIdx := idx
	if respIdx >= len(m.responses) {
		if !m.repeatLast || len(m.responses) == 0 {
			return nil, nil
		}
		respIdx = len(m.responses) - 1
	}

	resp := m.responses[respIdx]
	respErr := m.errors[respIdx]
	if resp == nil {
		return nil, respErr
	}

	// Grow the cache to the selected response slot before capturing its body;
	// later repeats reuse these bytes rather than rereading a consumed
	// original response reader.
	if respIdx >= len(m.responseBodies) {
		for len(m.responseBodies) <= respIdx {
			m.responseBodies = append(m.responseBodies, nil)
		}
	}
	// Read and close the original response body once, discarding both errors
	// while retaining any captured bytes so retries can rebuild readable
	// response bodies.
	if m.responseBodies[respIdx] == nil && resp.Body != nil {
		bodyBytes, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		m.responseBodies[respIdx] = bodyBytes
	}

	// Shallow-copy the configured response and rebuild only its cached body
	// reader; callers can consume each replay independently while headers and
	// other referenced values remain shared.
	cloned := *resp
	if m.responseBodies[respIdx] != nil {
		cloned.Body = io.NopCloser(bytes.NewReader(m.responseBodies[respIdx]))
	}
	return &cloned, respErr
}

// DoWithTLS uses the same serial response sequence and request capture as Do.
// The TLS profile is ignored because this fixture does not establish a
// transport connection.
func (m *mockSmartRetryUpstream) DoWithTLS(req *http.Request, proxyURL string, providerID int64, providerConcurrency int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	return m.Do(req, proxyURL, providerID, providerConcurrency)
}

// newAntigravityRetryFixture supplies production URL redaction, UTF-8
// truncation, model-scope mapping and paid-tier endpoint resolution. It bounds
// reads at 512 KiB and suppresses health logging; callers inject stores,
// policy and request transport as needed.
func newAntigravityRetryFixture() *AntigravityRetry {
	// Suppress each health logging callback through the same no-op function;
	// this fixture observes persistence and retry decisions without retaining
	// or checking log output.
	noop := func(string, ...any) {}
	return &AntigravityRetry{
		SafeURL: logredact.SafeUpstreamURL, TruncateString: logredact.TruncateUTF8, Health: &acct.AntigravityHealth{ModelKeys: AntigravityModelLimitKeys, Logf: noop, Info: noop, Warn: noop, Error: noop},
		BaseURL: func(v *acct.Record) string {
			return antigravity.ResolveAntigravityForwardBaseURL("", AntigravityPaidTier(v))
		},
		BaseURLs: func(v *acct.Record) []string {
			return antigravity.ResolveAntigravityForwardBaseURLs("", AntigravityPaidTier(v))
		}, BodyLimit: func() int64 { return 512 << 10 },
	}
}

// SetModelRateLimit records provider identity, scope key and reset time in
// call order.
func (s *antigravityRetryStoreFixture) SetModelRateLimit(_ context.Context, id int64, key string, at time.Time, _ ...string) error {
	s.modelRateLimitCalls = append(s.modelRateLimitCalls, struct {
		providerID int64     // Provider receiving the model window.
		modelKey   string    // Requested model or family key.
		resetAt    time.Time // Reset time supplied by the writer.
	}{id, key, at})
	return nil
}

// UpdateExtra appends the supplied map reference without copying or applying
// its entries. Tests use serial writes and must account for later mutation
// when inspecting the retained map.
func (s *antigravityRetryStoreFixture) UpdateExtra(_ context.Context, _ int64, value map[string]any) error {
	s.extraUpdateCalls = append(s.extraUpdateCalls, value)
	return nil
}
