package exchange

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewayhealth "github.com/TokenFlux/TokenRouter/internal/gateway/provider/health"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// textFailureStore records selected provider-health writes for synchronous
// text failure fixtures.
type textFailureStore struct {
	// ProviderStore supplies unimplemented fixture methods; unexpected
	// calls still expose the missing binding while the overrides record selected writes.
	gatewaytestkit.ProviderStore
	// tempUnschedCalls, rateLimitedCalls and updateCalls count selected store
	// calls in the synchronous health fixtures. Tests compare these separate
	// counters to detect which observation branch reached persistence.
	// tempUnschedCalls: temporary cooldown write count.
	// rateLimitedCalls: provider rate-limit write count.
	// updateCalls: metadata update write count.
	tempUnschedCalls, rateLimitedCalls, updateCalls int
	// modelRateLimitProviderID and modelRateLimitKey record the latest
	// SetModelRateLimit call in this serial fixture. The deadline and reason
	// arguments are discarded, so these values identify the observation alone.
	modelRateLimitProviderID int64  // last model-limit provider identifier
	modelRateLimitKey        string // last model-limit scope key
}

// SetTempUnschedulable counts the fixture cooldown write and returns success.
func (s *textFailureStore) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	s.tempUnschedCalls++
	return nil
}

// SetRateLimited counts the fixture provider-rate write and returns success.
func (s *textFailureStore) SetRateLimited(context.Context, int64, time.Time) error {
	s.rateLimitedCalls++
	return nil
}

// SetRateLimitedIfLater delegates to the fixture counter without comparing
// deadlines. The supplied context, provider ID and time reach SetRateLimited,
// which only counts the call and returns nil for assertions.
func (s *textFailureStore) SetRateLimitedIfLater(c context.Context, id int64, t time.Time) error {
	return s.SetRateLimited(c, id, t)
}

// UpdateExtra counts the fixture metadata write and returns success.
func (s *textFailureStore) UpdateExtra(context.Context, int64, map[string]any) error {
	s.updateCalls++
	return nil
}

// SetModelRateLimit records the latest provider identifier and model scope key
// for fixture inspection. Context, deadline and variadic reasons are ignored;
// the synchronous tests serialize this recording with their later assertions.
func (s *textFailureStore) SetModelRateLimit(_ context.Context, id int64, key string, _ time.Time, _ ...string) error {
	s.modelRateLimitProviderID = id
	s.modelRateLimitKey = key
	return nil
}

// textFailureFixture builds text health adapters over the supplied recording
// store. observe optionally installs the shared upstream observer; runtime
// provider and model states remain available to both OpenAI and Grok branches
// for the fixture.
func textFailureFixture(store gatewaytestkit.ProviderStore, observe bool) *OpenAITextExecutor {
	blocks := providercore.NewRuntimeBlockState(time.Now)
	models := providercore.NewModelTransientState(0)
	var health *provideradapter.UpstreamHealth
	if observe {
		health = gatewaytestkit.NewHealthObserver(gatewaytestkit.HealthInput{Store: store, Options: providercore.HealthOptions{Block: blocks.BlockProviderScheduling}})
	}
	grokHealth := &provideradapter.GrokHealth{NormalizeModel: func(value *providercore.Record, model string) string {
		return (gatewayprovider.ModelPolicy{Record: value}).NormalizeOpenAI(model)
	}, Store: store, Health: health, Runtime: blocks, ModelTransient: models}
	return &OpenAITextExecutor{Output: &OpenAIResponseOutput{GrokHealth: grokHealth, Health: &provideradapter.OpenAIResponseHealth{Health: health, Runtime: blocks, ModelTransient: models}}, Grok: &GrokExecutor{Health: grokHealth}}
}

// TestOpenAIRequestBodyLimitFailover_CompatAndWSBridgeKeepProviderFailover
// classifies the fixture provider-proxy HTTP 413. It checks provider scope,
// next-provider action, no same-provider retry and absence of request-scope
// classification in the WS HTTP predicate.
func TestOpenAIRequestBodyLimitFailover_CompatAndWSBridgeKeepProviderFailover(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(nil))

	const upstreamMessage = "request body exceeds this provider's proxy limit"
	upstreamBody := []byte(`{"error":{"message":"` + upstreamMessage + `"}}`)
	resp := &http.Response{
		StatusCode: http.StatusRequestEntityTooLarge,
		Header:     http.Header{"X-Request-Id": []string{"rid-compat-413"}},
	}
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, ID: 163, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}
	svc := textFailureFixture(nil, false)

	gatewayhttp.BindErrorPassthroughService(c, gatewaytestkit.ErrorRules([]*errorpolicy.ErrorPassthroughRule{{
		ID: 1, Enabled: true, MatchMode: errorpolicy.MatchModeAll, Platforms: []string{"openai"},
		Keywords: []string{"proxy limit"}, ErrorCodes: []int{413}, PassthroughCode: true, SkipSLA: true,
	}}))
	failoverErr := svc.httpFailover(
		context.Background(), c, provider, resp, upstreamBody, upstreamMessage, "gpt-5.2",
	)

	require.NotNil(t, failoverErr)
	require.Equal(t, failover.GatewayFailureScopeProvider, failoverErr.Scope)
	require.Equal(t, failover.NextProviderRetry, failoverErr.NextProviderAction)
	require.False(t, failoverErr.RetryableOnSameProvider)
	require.False(t, gatewayhealth.OpenAIWSHTTPBridgeRequestScopedError(
		provider, http.StatusRequestEntityTooLarge, upstreamMessage, upstreamBody,
	))
	events := gatewayhttp.GetOpsUpstreamErrors(c)
	require.Len(t, events, 1)
	require.True(t, events[0].SkipSLA)
	require.False(t, events[0].SkipMonitoring)
	require.Nil(t, events[0].RuleBody)
}

// TestFailoverOpenAIUpstreamHTTPError_NilContextSkipsTempUnschedulablePolicy
// uses a default-nonretryable HTTP 400 with no Gin context. It checks no
// recovery signal and untouched model-limit recorder fields for that
// configured temporary-error rule.
func TestFailoverOpenAIUpstreamHTTPError_NilContextSkipsTempUnschedulablePolicy(t *testing.T) {
	repo := &textFailureStore{}
	svc := textFailureFixture(repo, true)
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, ID: 5099, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey,
			Credentials: map[string]any{
				"temp_unschedulable_enabled": true,
				"temp_unschedulable_rules": []any{map[string]any{
					"error_code":       float64(http.StatusBadRequest),
					"keywords":         []any{"custom temporary outage"},
					"duration_minutes": float64(1),
				}},
			},
		},
	}
	body := []byte(`{"error":{"message":"Custom temporary outage."}}`)
	resp := &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}}

	got := svc.httpFailover(
		context.Background(), nil, provider, resp, body,
		"Custom temporary outage.", "gpt-5.4",
	)

	require.Nil(t, got)
	require.Zero(t, repo.modelRateLimitProviderID)
	require.Empty(t, repo.modelRateLimitKey)
}

// TestGrokContentPolicy403DoesNotMutateOrFailover supplies structured Grok
// content-policy rejection to health and text classification. It checks the
// recorded mutation counters, runtime block and failover predicate remain
// absent in this fixture.
func TestGrokContentPolicy403DoesNotMutateOrFailover(t *testing.T) {
	repo := &textFailureStore{}
	svc := textFailureFixture(repo, false)
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, ID: 4715, Platform: capability.PlatformGrok, Type: capability.ProviderTypeOAuth}}
	body := []byte(`{"error":{"code":"new_sensitive","message":"text is sensitive"}}`)

	gatewayhealth.ApplyGrokExecutionHealth(context.Background(), svc.Grok.Health, provider, http.StatusForbidden, nil, body, "")

	require.Zero(t, repo.tempUnschedCalls)
	require.Zero(t, repo.rateLimitedCalls)
	require.Zero(t, repo.updateCalls)
	require.False(t, svc.Output.Health.Runtime.Blocked(provider.Record.ID, nil))
	require.False(t, gatewayhealth.ShouldFailoverGrokResponse(http.StatusForbidden, body))

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	resp := &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}}
	got := svc.httpFailover(context.Background(), c, provider, resp, body, "text is sensitive", "grok-4.5")
	require.Nil(t, got)
	require.Zero(t, repo.tempUnschedCalls)
}

// TestGrokNonFailoverDoesNotApplyGenericTempUnschedulablePolicy combines a
// Grok policy code with a matching temporary-rule message. It checks no
// recovery signal, no recorded cooldown/rate/metadata calls and no runtime
// block.
func TestGrokNonFailoverDoesNotApplyGenericTempUnschedulablePolicy(t *testing.T) {
	repo := &textFailureStore{}
	svc := textFailureFixture(repo, true)
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, ID: 5099,
			Platform: capability.PlatformGrok,
			Type:     capability.ProviderTypeOAuth,
			Credentials: map[string]any{
				"temp_unschedulable_enabled": true,
				"temp_unschedulable_rules": []any{map[string]any{
					"error_code":       float64(http.StatusForbidden),
					"keywords":         []any{"text is sensitive"},
					"duration_minutes": float64(1),
				}},
			},
		},
	}
	body := []byte(`{"error":{"code":"new_sensitive","message":"text is sensitive"}}`)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	resp := &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}}

	got := svc.httpFailover(
		context.Background(), c, provider, resp, body, "text is sensitive", "",
	)

	require.Nil(t, got)
	require.Zero(t, repo.tempUnschedCalls)
	require.Zero(t, repo.rateLimitedCalls)
	require.Zero(t, repo.updateCalls)
	require.False(t, svc.Output.Health.Runtime.Blocked(provider.Record.ID, nil))
}

// TestFailoverOpenAIUpstreamHTTPErrorUsesOnlyGrokRateLimitPolicy returns Grok
// HTTP 429 with a retry delay. It checks a recovery signal, one rate-limit
// write and no generic temporary-unscheduling call.
func TestFailoverOpenAIUpstreamHTTPErrorUsesOnlyGrokRateLimitPolicy(t *testing.T) {
	repo := &textFailureStore{}
	svc := textFailureFixture(repo, false)
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, ID: 70, Platform: capability.PlatformGrok, Type: capability.ProviderTypeOAuth}}
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Retry-After": []string{"45"}},
	}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	failoverErr := svc.httpFailover(
		context.Background(), c, provider, resp,
		[]byte(`{"error":{"message":"rate limited"}}`), "rate limited", "grok-4.3",
	)

	require.NotNil(t, failoverErr)
	require.Equal(t, 1, repo.rateLimitedCalls)
	require.Zero(t, repo.tempUnschedCalls)
}

// TestOpenAIPoolModeTempRule_StopsSameProviderRetryAndIsolatesBlockToModel
// matches a temporary rule on a known model in pool mode. It checks no
// same-provider retry, model-scoped recording, retained provider status and no
// provider-wide block.
func TestOpenAIPoolModeTempRule_StopsSameProviderRetryAndIsolatesBlockToModel(t *testing.T) {
	repo := &gatewaytestkit.ErrorPolicyStore{}
	gateway := textFailureFixture(repo, true)

	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, ID: 46,
			Platform:    capability.PlatformOpenAI,
			Type:        capability.ProviderTypeAPIKey,
			Status:      billing.StatusActive,
			Schedulable: true,
			Credentials: map[string]any{
				"pool_mode":                    true,
				"pool_mode_retry_status_codes": []any{float64(http.StatusServiceUnavailable)},
				"temp_unschedulable_enabled":   true,
				"temp_unschedulable_rules": []any{
					map[string]any{
						"error_code":       float64(http.StatusServiceUnavailable),
						"keywords":         []any{"unavailable"},
						"duration_minutes": float64(30),
					},
				},
			},
		},
	}
	body := []byte(`{"error":{"message":"Service temporarily unavailable"}}`)
	resp := &http.Response{
		StatusCode: http.StatusServiceUnavailable,
		Header:     http.Header{},
	}

	failoverErr := gateway.httpFailover(
		context.Background(),
		nil,
		provider,
		resp,
		body,
		"Service temporarily unavailable",
		"gpt-5.4",
	)

	require.NotNil(t, failoverErr)
	require.False(t, failoverErr.RetryableOnSameProvider)
	require.True(t, failoverErr.ProviderBlocked)
	require.Zero(t, repo.TempCalls)
	require.Equal(t, 0, repo.SetErrCalls)
	require.Equal(t, billing.StatusActive, provider.Record.Status)
	require.Len(t, repo.ModelRateLimitCalls, 1)
	require.Equal(t, "gpt-5.4", repo.ModelRateLimitCalls[0].Scope)
	require.False(t, gateway.Output.Health.Runtime.Blocked(provider.Record.ID, nil))
	require.False(t, gateway.Output.Health.Runtime.Blocked(provider.Record.ID, nil) || gateway.Output.Health.ModelTransient.IsBlocked(provider.Record.ID, "gpt-5.5", time.Now()))
}
