package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/billing/testkit"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	opscore "github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	openaiwire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// gemini_test.go verifies native Gemini admission observation and
// provider-aware pricing before forwarding. The timing scenarios exercise actual
// scheduler waiting and HTTP collection, while pricing fixtures distinguish local
// rejection from an executed attempt and verify provider resource cleanup.

// nativeGeminiPricingFixture counts forwarding, slot release, and scheduling feedback.
type nativeGeminiPricingFixture struct {
	executor *gatewayexchange.UnifiedTextExecutor
	bridge   *textSession               // retained native attempt adapter
	response *httptest.ResponseRecorder // captured Google HTTP output
	forwards int                        // platform forwarding call count
	releases int                        // provider cleanup call count
	reports  int                        // scheduler feedback call count
}

// TestNativeGeminiForwardRejectsMissingPricing spans generation actions and
// Gemini or Antigravity credential kinds. Missing prices must stop before
// forwarding and feedback, release the slot, and report local Google pricing
// denial.
func TestNativeGeminiForwardRejectsMissingPricing(t *testing.T) {
	for _, target := range []struct {
		// platform identifies the provider family; kind identifies its credential type.
		platform, kind string
	}{
		{capability.PlatformGemini, "apikey"},
		{capability.PlatformGemini, "oauth"},
		{capability.PlatformGemini, "service_account"},
		{capability.PlatformAntigravity, "oauth"},
	} {
		for _, action := range []string{"generateContent", "streamGenerateContent"} {
			t.Run(target.platform+"/"+target.kind+"/"+action, func(t *testing.T) {
				fixture := newNativeGeminiPricingFixture(t, target.platform, action)
				fixture.bridge.provider.Record.Type = target.kind
				outcome := fixture.bridge.Forward()
				require.ErrorIs(t, outcome.Err, admission.ErrModelPricingRejected)
				require.True(t, outcome.Stop)
				require.False(t, outcome.Completion != conversation.NoCompletion)
				require.Nil(t, outcome.Failure)
				require.Zero(t, fixture.forwards)
				require.Zero(t, fixture.reports)
				require.Equal(t, 1, fixture.releases)
				require.Equal(t, http.StatusBadRequest, fixture.response.Code)
				require.JSONEq(t, `{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"`+admission.ModelPricingUnavailableMessage+`"}}`, fixture.response.Body.String())
				require.True(t, fixture.bridge.c.GetBool(gatewayhttp.OpsClientBusinessLimitedKey))
			})
		}
	}
}

// TestNativeGeminiForwardRejectsEstimatedCost protects the native branch
// which runs pricing separately from converted Gemini requests.
func TestNativeGeminiForwardRejectsEstimatedCost(t *testing.T) {
	for _, action := range []string{"generateContent", "streamGenerateContent"} {
		fixture := newNativeGeminiPricingFixture(t, capability.PlatformGemini, action, pricing.ModelPricingEntry{
			Models: []string{"unpriced-gemini-model"}, BillingMode: pricing.BillingModePerRequest, PerRequestPrice: new(12.5),
		})
		settings := billing.NewCostGuardSettingsRuntime(nil, nil)
		settings.Publish(billing.APICostGuardSettings{Enabled: true, EstimateMultiplier: 1, MaxRequestCost: 10, BalanceUnitName: "Credits"})
		fixture.executor.CostGuard = admission.NewAPICostGuard(nil, settings)
		out := fixture.bridge.Forward()
		require.ErrorIs(t, out.Err, billing.ErrRequestCostLimitExceeded)
		require.True(t, out.Stop)
		require.Zero(t, fixture.forwards)
		require.Zero(t, fixture.reports)
		require.Equal(t, 1, fixture.releases)
		require.Equal(t, http.StatusBadRequest, fixture.response.Code)
		require.Contains(t, fixture.response.Body.String(), "request_cost_limit_exceeded")
		require.Contains(t, fixture.response.Body.String(), "Estimated request cost (12.50 Credits) exceeds the per-request limit (10.00 Credits).")
		require.Contains(t, fixture.response.Body.String(), "No charges were incurred.")
	}
}

// TestNativeGeminiAcquireAdmissionTiming exercises selected slots, waiting and
// rejection through native Gemini acquisition. Both native route prefixes must
// retain the first admission endpoint across provider retries.
func TestNativeGeminiAcquireAdmissionTiming(t *testing.T) {
	for _, path := range []string{
		"/v1beta/models/gemini-test:generateContent",
		"/antigravity/v1beta/models/gemini-test:streamGenerateContent",
	} {
		t.Run(path, func(t *testing.T) {
			testProviderAdmissionTiming(t, path, func(base textSession) admissionTimingAttempt {
				base.source = protocol.ProtocolGeminiGenerateContent
				base.geminiConcurrency = base.bindings.Support.Concurrency
				bridge := &base
				return admissionTimingAttempt{acquire: bridge.Acquire, release: &bridge.providerReleaseFunc}
			})
		})
	}
}

// TestNativeGeminiForwardPricingModels combines explicit cards and requested,
// mapped or upstream billing sources on both platforms. It protects forwarding
// and feedback only for an admitted priced model, while every attempt releases
// capacity.
func TestNativeGeminiForwardPricingModels(t *testing.T) {
	input, zero, multiplier := 2e-6, 0.0, 2.0
	for _, platform := range []string{capability.PlatformGemini, capability.PlatformAntigravity} {
		for _, tc := range []struct {
			// name labels the price scenario; requested is the client name; mapped is
			// the group route; upstream is the provider target; source chooses the
			// billing model origin.
			name, requested, mapped, upstream, source string
			card                                      *pricing.ModelPricingEntry // optional explicit price card
			missing                                   bool                       // expected price admission failure
		}{
			{name: "catalog", mapped: "gemini-2.5-flash"},
			{name: "manual", card: &pricing.ModelPricingEntry{InputPrice: &input}},
			{name: "free", card: &pricing.ModelPricingEntry{InputPrice: &zero, OutputPrice: &zero}},
			{name: "interval", card: &pricing.ModelPricingEntry{Intervals: []pricing.PricingInterval{{InputPrice: &input}}}},
			{name: "image_card", card: &pricing.ModelPricingEntry{BillingMode: pricing.BillingModeImage, PerRequestPrice: &input}},
			{name: "multiplier_missing", card: &pricing.ModelPricingEntry{FastMultiplier: &multiplier}, missing: true},
			{name: "group_mapping", mapped: "gemini-2.5-flash", source: routing.BillingModelSourceGroupMapped},
			{name: "provider_mapping", upstream: "gemini-2.5-flash", source: routing.BillingModelSourceUpstream},
			{name: "requested_missing", mapped: "gemini-2.5-flash", source: routing.BillingModelSourceRequested, missing: true},
			{name: "requested_priced", requested: "gemini-2.5-flash", source: routing.BillingModelSourceRequested},
			{name: "upstream_missing", mapped: "gemini-2.5-flash", upstream: "private-gemini-model", source: routing.BillingModelSourceUpstream, missing: true},
		} {
			t.Run(platform+"/"+tc.name, func(t *testing.T) {
				var cards []pricing.ModelPricingEntry
				if tc.card != nil {
					card := *tc.card
					card.Models = []string{"unpriced-gemini-model"}
					cards = append(cards, card)
				}
				fixture := newNativeGeminiPricingFixture(t, platform, "generateContent", cards...)
				bridge := fixture.bridge
				if tc.requested != "" {
					bridge.reqModel = tc.requested
				}
				if tc.mapped != "" {
					bridge.forwardModel = tc.mapped
				}
				if tc.upstream != "" {
					bridge.provider.Record.Credentials = map[string]any{"model_mapping": map[string]any{bridge.forwardModel: tc.upstream}}
				}
				mapping := routing.GroupMappingResult{Mapped: bridge.reqModel != bridge.forwardModel, MappedModel: bridge.forwardModel, BillingModelSource: tc.source}
				plan := routing.Plan(routing.PlanInput{GroupID: bridge.apiKey.GroupID, RequestedModel: bridge.reqModel, GroupMapping: mapping})
				bridge.c.Request = bridge.c.Request.WithContext(requeststate.WithRoutePlan(bridge.Context(), plan))
				outcome := bridge.Forward()
				require.Equal(t, 1, fixture.releases)
				if tc.missing {
					require.ErrorIs(t, outcome.Err, admission.ErrModelPricingRejected)
					require.True(t, outcome.Stop)
					require.Zero(t, fixture.forwards)
					require.Zero(t, fixture.reports)
					return
				}
				require.NoError(t, outcome.Err)
				bridge.Success()
				require.False(t, outcome.Stop)
				require.Equal(t, 1, fixture.forwards)
				require.Equal(t, 1, fixture.reports)
			})
		}
	}
}

// TestNativeGeminiForwardPricingScope supplies countTokens, an unsupported
// action and an image generation model. The text pricing preflight leaves those
// cases to their platform or media rules and returns provider ownership.
func TestNativeGeminiForwardPricingScope(t *testing.T) {
	for _, tc := range []struct {
		// action names the Google method; model names the requested native model.
		action, model string
	}{
		{"countTokens", "unpriced-gemini-model"},
		{"unsupportedAction", "unpriced-gemini-model"},
		{"generateContent", "gpt-image-1"},
	} {
		t.Run(tc.action+"/"+tc.model, func(t *testing.T) {
			fixture := newNativeGeminiPricingFixture(t, capability.PlatformGemini, tc.action)
			fixture.bridge.forwardModel = tc.model
			outcome := fixture.bridge.Forward()
			if tc.action == "generateContent" {
				require.ErrorIs(t, outcome.Err, admission.ErrModelPricingRejected)
				require.Zero(t, fixture.forwards)
				return
			}
			require.NoError(t, outcome.Err)
			require.False(t, outcome.Stop)
			require.Equal(t, 1, fixture.forwards)
			require.Equal(t, 1, fixture.releases)
		})
	}
}

// TestNativeGeminiForwardRechecksProviderPricing first admits a provider
// mapping to a priced model, then replaces the provider. The new unpriced
// mapping must stop before another forward or feedback while releasing the
// second attempt.
func TestNativeGeminiForwardRechecksProviderPricing(t *testing.T) {
	fixture := newNativeGeminiPricingFixture(t, capability.PlatformGemini, "generateContent")
	bridge := fixture.bridge
	plan := routing.Plan(routing.PlanInput{GroupID: bridge.apiKey.GroupID, RequestedModel: bridge.reqModel, GroupMapping: routing.GroupMappingResult{MappedModel: bridge.forwardModel, BillingModelSource: routing.BillingModelSourceUpstream}})
	bridge.c.Request = bridge.c.Request.WithContext(requeststate.WithRoutePlan(bridge.Context(), plan))
	bridge.provider.Record.Credentials = map[string]any{"model_mapping": map[string]any{bridge.forwardModel: "gemini-2.5-flash"}}
	require.NoError(t, bridge.Forward().Err)
	bridge.Success()
	bridge.providerReleaseFunc = func() { fixture.releases++ }
	bridge.switchCount = 1
	bridge.provider = gatewayprovider.NewExecutionProvider(&provider.Record{ID: 2, Platform: capability.PlatformGemini, Type: "apikey"})
	outcome := bridge.Forward()
	require.ErrorIs(t, outcome.Err, admission.ErrModelPricingRejected)
	require.True(t, outcome.Stop)
	require.Equal(t, 1, fixture.forwards)
	require.Equal(t, 1, fixture.reports)
	require.Equal(t, 2, fixture.releases)
}

// TestNativeGeminiForwardRouteErrorReleasesSlot selects unsupported Antigravity
// API Key routing. It requires a safe server route-preparation error with the
// original route cause, no forward or feedback, and returned provider
// ownership.
func TestNativeGeminiForwardRouteErrorReleasesSlot(t *testing.T) {
	fixture := newNativeGeminiPricingFixture(t, capability.PlatformAntigravity, "generateContent")
	bridge := fixture.bridge
	bridge.provider.Record.Type = "apikey"
	plan := routing.Plan(routing.PlanInput{GroupID: bridge.apiKey.GroupID, RequestedModel: bridge.reqModel})
	bridge.c.Request = bridge.c.Request.WithContext(requeststate.WithRoutePlan(bridge.Context(), plan))
	outcome := bridge.Forward()
	require.Error(t, outcome.Err)
	require.NotErrorIs(t, outcome.Err, admission.ErrModelPricingRejected)
	require.True(t, outcome.Stop)
	require.Zero(t, fixture.forwards)
	require.Zero(t, fixture.reports)
	require.Equal(t, 1, fixture.releases)
	require.Equal(t, http.StatusInternalServerError, fixture.response.Code)
	require.Contains(t, fixture.response.Body.String(), "Failed to prepare provider route")
	require.False(t, bridge.c.GetBool(gatewayhttp.OpsClientBusinessLimitedKey))
}

// TestNativeGeminiAttemptBridge_ClientDisconnectMarks499AndSkipsSchedulePenalty
// cancels the client request while native Gemini or Antigravity forwarding is
// in flight. Forward must skip negative scheduling feedback, and OtherFailure
// must mark unwritten responses with 499 instead of writing a 502 error body.
func TestNativeGeminiAttemptBridge_ClientDisconnectMarks499AndSkipsSchedulePenalty(t *testing.T) {
	for _, platform := range []string{capability.PlatformGemini, capability.PlatformAntigravity} {
		t.Run(platform, func(t *testing.T) {
			fixture := newNativeGeminiPricingFixture(t, platform, "generateContent")
			bridge := fixture.bridge
			bridge.forwardModel = "gemini-2.5-flash"
			bridge.reqModel = "gemini-2.5-flash"
			ctx, cancel := context.WithCancel(bridge.c.Request.Context())
			bridge.c.Request = bridge.c.Request.WithContext(ctx)
			bridge.bindings.Forward.ForwardGeminiNative = func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, string, string, bool, []byte) (*gatewayexecution.NativeResult, error) {
				cancel()
				return nil, context.Canceled
			}
			bridge.bindings.Forward.ForwardAntigravityGemini = func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, string, string, bool, []byte, ...conversation.GeminiSessionOption) (*gatewayexecution.NativeResult, error) {
				cancel()
				return nil, context.Canceled
			}

			outcome := bridge.Forward()
			require.ErrorIs(t, outcome.Err, context.Canceled)
			require.Zero(t, fixture.reports)
			require.Equal(t, 1, fixture.releases)

			bridge.OtherFailure(outcome.Err)
			require.Equal(t, gatewayhttp.StatusClientClosedRequest, bridge.c.Writer.Status())
			require.Empty(t, fixture.response.Body.String())
		})

		t.Run(platform+"_success_with_late_cancel_still_reports", func(t *testing.T) {
			fixture := newNativeGeminiPricingFixture(t, platform, "generateContent")
			bridge := fixture.bridge
			bridge.forwardModel = "gemini-2.5-flash"
			bridge.reqModel = "gemini-2.5-flash"
			ctx, cancel := context.WithCancel(bridge.c.Request.Context())
			bridge.c.Request = bridge.c.Request.WithContext(ctx)
			bridge.bindings.Forward.ForwardGeminiNative = func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, string, string, bool, []byte) (*gatewayexecution.NativeResult, error) {
				cancel()
				return &gatewayexecution.NativeResult{Model: bridge.forwardModel}, nil
			}
			bridge.bindings.Forward.ForwardAntigravityGemini = func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, string, string, bool, []byte, ...conversation.GeminiSessionOption) (*gatewayexecution.NativeResult, error) {
				cancel()
				return &gatewayexecution.NativeResult{Model: bridge.forwardModel}, nil
			}

			outcome := bridge.Forward()
			require.NoError(t, outcome.Err)
			bridge.Success()
			require.Equal(t, 1, fixture.reports)
			require.Equal(t, 1, fixture.releases)
		})
	}
}

// newNativeGeminiPricingFixture constructs native attempt state with fixed
// catalogue pricing and optional group cards. Platform callbacks count
// forwarding and enforce the expected platform; the fixture retains a response
// recorder plus independent release and scheduling-feedback counts.
func newNativeGeminiPricingFixture(t *testing.T, platform, action string, cards ...pricing.ModelPricingEntry) *nativeGeminiPricingFixture {
	t.Helper()
	fixture := &nativeGeminiPricingFixture{response: httptest.NewRecorder()}
	c, _ := gin.CreateTestContext(fixture.response)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/unpriced-gemini-model:"+action, nil)
	c.Request = c.Request.WithContext(requeststate.WithClientProtocol(c.Request.Context(), protocol.ProtocolGeminiGenerateContent))
	calculator := testkit.Calculator(nil, map[string]*pricing.ModelPricing{
		"gemini-2.5-flash": {InputPricePerToken: 2e-6, OutputPricePerToken: 12e-6},
	})
	forwardCall := func() (*gatewayexecution.NativeResult, error) {
		fixture.forwards++
		return &gatewayexecution.NativeResult{Model: fixture.bridge.forwardModel}, nil
	}
	fixture.executor = &gatewayexchange.UnifiedTextExecutor{Pricing: &admission.ModelPricing{Resolver: testkit.ResolverWithCards(t, calculator, cards)}}
	runtime := testAttemptBindings(AttemptBindings{
		Forward: ForwardPorts{
			Exchange: fixture.executor.Exchange,
			ForwardGeminiNative: func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, string, string, bool, []byte) (*gatewayexecution.NativeResult, error) {
				require.Equal(t, capability.PlatformGemini, platform)
				return forwardCall()
			},
			ForwardAntigravityGemini: func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, string, string, bool, []byte, ...conversation.GeminiSessionOption) (*gatewayexecution.NativeResult, error) {
				require.Equal(t, capability.PlatformAntigravity, platform)
				return forwardCall()
			},
		},
		Selection: SelectionPorts{ReportSelection: func(*gatewayprovider.SelectionResult, int64, string, bool, *int) {
			fixture.reports++
		}},
	})
	fixture.bridge = &textSession{
		source:              protocol.ProtocolGeminiGenerateContent,
		bindings:            runtime,
		c:                   c,
		apiKey:              &apikey.APIKey{GroupID: testkit.GroupID()},
		reqModel:            "unpriced-gemini-model",
		body:                []byte(`{"contents":[{"parts":[{"text":"hello"}]}]}`),
		provider:            gatewayprovider.NewExecutionProvider(&provider.Record{ID: 1, Platform: platform, Type: "apikey"}),
		providerReleaseFunc: func() { fixture.releases++ },
		reqLog:              zap.NewNop(),
		forwardModel:        "unpriced-gemini-model",
		action:              action,
		reqStream:           action == "streamGenerateContent",
	}
	c.Set("gateway_effective_key", fixture.bridge.apiKey)
	if platform == capability.PlatformAntigravity {
		fixture.bridge.provider.Record.Type = "oauth"
	}
	return fixture
}

// TestNativeGeminiConsecutive429SelectionExhaustedReturns429AndUpstreamOpsAttribution
// reproduces the incident sequence where the sole supporting Antigravity
// provider returns HTTP 429 three times under same-provider retry and then
// becomes unschedulable. The client must receive 429 RESOURCE_EXHAUSTED rather
// than 403 PERMISSION_DENIED, and Ops classification must attribute the failure
// to upstream provider errors without business-limited exclusion.
func TestNativeGeminiConsecutive429SelectionExhaustedReturns429AndUpstreamOpsAttribution(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		groupID := int64(59)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-hydrogen:streamGenerateContent", nil)
		c.Request = c.Request.WithContext(requeststate.WithClientProtocol(c.Request.Context(), protocol.ProtocolGeminiGenerateContent))

		antigravityProvider := gatewayprovider.NewExecutionProvider(&provider.Record{
			ID:       3752,
			Platform: capability.PlatformAntigravity,
			Type:     "oauth",
			Extra:    map[string]any{"pool_mode": true, "pool_mode_retry_count": 3},
		})
		selectCalls := 0
		forwardCalls := 0
		runtime := testAttemptBindings(AttemptBindings{
			Selection: SelectionPorts{
				SelectText: func(_ context.Context, in selection.TextRequest) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
					selectCalls++
					if selectCalls >= 2 && selectCalls <= 4 {
						require.Equal(t, antigravityProvider.Record.ID, in.RetryProviderID)
					} else {
						require.Zero(t, in.RetryProviderID)
					}
					if selectCalls == 5 {
						require.Contains(t, in.Excluded, antigravityProvider.Record.ID)
					}
					if selectCalls <= 3 {
						return &gatewayprovider.SelectionResult{Provider: antigravityProvider, Acquired: true, ReleaseFunc: func() {}}, scheduler.PlatformDecision{}, nil
					}
					return nil, scheduler.PlatformDecision{}, scheduler.ErrNoAvailableProviders
				},
				ReportSelection:                        func(*gatewayprovider.SelectionResult, int64, string, bool, *int) {},
				RecordOpenAIProviderSwitchForSelection: func(*gatewayprovider.SelectionResult) {},
				TempUnschedule:                         func(context.Context, int64, *failover.UpstreamFailoverError) {},
			},
			Forward: ForwardPorts{
				Exchange: (&gatewayexchange.UnifiedTextExecutor{}).Exchange,
				ForwardAntigravityGemini: func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, string, string, bool, []byte, ...conversation.GeminiSessionOption) (*gatewayexecution.NativeResult, error) {
					forwardCalls++
					body := []byte(`{"error":{"code":429,"message":"Upstream rate limit exceeded, please retry later","status":"RESOURCE_EXHAUSTED"}}`)
					gatewayhttp.AppendOpsUpstreamError(c, opscore.OpsUpstreamErrorEvent{
						Platform:           capability.PlatformAntigravity,
						ProviderID:         3752,
						UpstreamStatusCode: http.StatusTooManyRequests,
						Message:            "Upstream rate limit exceeded, please retry later",
						Kind:               "failover",
					})
					return nil, &failover.UpstreamFailoverError{
						StatusCode:              http.StatusTooManyRequests,
						ResponseBody:            body,
						RetryableOnSameProvider: true,
						SameProviderRetryDelay:  time.Millisecond,
						Platform:                capability.PlatformAntigravity,
					}
				},
			},
		})
		streamStarted := false
		bridge := &textSession{
			source:        protocol.ProtocolGeminiGenerateContent,
			bindings:      runtime,
			c:             c,
			apiKey:        &apikey.APIKey{GroupID: &groupID},
			reqModel:      "gemini-4-hydrogen",
			body:          []byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`),
			streamStarted: &streamStarted,
			reqLog:        zap.NewNop(),
			forwardModel:  "gemini-4-hydrogen",
			action:        "streamGenerateContent",
			reqStream:     true,
		}

		_, runErr := conversation.Run(conversation.Options{MaxSwitches: 3}, bridge)
		require.ErrorIs(t, runErr, scheduler.ErrNoAvailableProviders)

		require.Equal(t, 3, forwardCalls)
		require.Equal(t, 5, selectCalls)
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.Contains(t, rec.Body.String(), `"status":"RESOURCE_EXHAUSTED"`)
		require.NotContains(t, rec.Body.String(), "does not support the requested model")
		require.False(t, gatewayhttp.HasOpsClientBusinessLimited(c))

		parsed := opscore.ParseOpsErrorResponse(rec.Body.Bytes())
		phase, isBusinessLimited, owner, source := opscore.ClassifyRequestError(opscore.ErrorClassificationInput{
			Type:                  opscore.NormalizeErrorType(parsed.ErrorType, parsed.Code, parsed.Message),
			Message:               parsed.Message,
			Code:                  parsed.Code,
			Status:                rec.Code,
			ClientBusinessLimited: gatewayhttp.HasOpsClientBusinessLimited(c),
			UpstreamError:         len(gatewayhttp.GetOpsUpstreamErrors(c)) > 0,
		})
		require.Equal(t, "upstream", phase)
		require.Equal(t, "provider", owner)
		require.Equal(t, "upstream_http", source)
		require.False(t, isBusinessLimited)
	})
}

// TestNativeGeminiFirstSelectionFailureUsesRequestPlatformScope verifies that
// initial selection diagnosis on /v1beta forwards the bridge's platform filter
// (empty for cross-platform groups) instead of hardcoding gemini, while genuine
// GroupModelUnsupportedError responses still emit 403 PERMISSION_DENIED.
func TestNativeGeminiFirstSelectionFailureUsesRequestPlatformScope(t *testing.T) {
	groupID := int64(59)
	var observedPlatform string
	runtime := testAttemptBindings(AttemptBindings{
		Diagnoser: routing.ModelAvailabilityDiagnoserFunc(func(_ context.Context, _ *int64, _ string, platform string) routing.ModelAvailabilityDiagnosis {
			observedPlatform = platform
			return routing.ModelAvailabilityDiagnosis{HasProvidersInPool: true, HasModelSupport: true}
		}),
	})

	t.Run("cross platform group diagnoses with empty platform and returns 503", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-hydrogen:generateContent", nil)
		bridge := &textSession{
			source:   protocol.ProtocolGeminiGenerateContent,
			bindings: runtime,
			c:        c,
			apiKey:   &apikey.APIKey{GroupID: &groupID},
			reqModel: "gemini-4-hydrogen",
			reqLog:   zap.NewNop(),
		}
		bridge.SelectionFailure(scheduler.ErrNoAvailableProviders, 0, nil)
		require.Empty(t, observedPlatform)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	})

	t.Run("genuine unsupported model retains 403 permission denied", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/unknown-model:generateContent", nil)
		bridge := &textSession{
			source:   protocol.ProtocolGeminiGenerateContent,
			bindings: runtime,
			c:        c,
			apiKey:   &apikey.APIKey{GroupID: &groupID},
			reqModel: "unknown-model",
			reqLog:   zap.NewNop(),
		}
		bridge.SelectionFailure(&routing.GroupModelUnsupportedError{
			RequestedModel:  "unknown-model",
			AvailableModels: []string{"gemini-4-neon"},
		}, 0, nil)
		require.Equal(t, http.StatusForbidden, rec.Code)
		require.Contains(t, rec.Body.String(), `"status":"PERMISSION_DENIED"`)
		require.True(t, gatewayhttp.HasOpsClientBusinessLimited(c))
	})
}

// TestNativeGeminiAttemptBridge_MixedGroupFailoverPreservesImmutableBodyAndUnpacksReplay
// fails over from an OpenAI Responses candidate to a native Gemini candidate in
// one mixed group while carrying an OpenAI trc1 thoughtSignature and a 64-bit
// integer argument. Select must keep b.body untouched so the OpenAI attempt
// receives both the trc1 carrier and exact integer literal, while the native
// Gemini fallback strips the foreign trc1 carrier on its local attempt copy.
func TestNativeGeminiAttemptBridge_MixedGroupFailoverPreservesImmutableBodyAndUnpacksReplay(t *testing.T) {
	oaCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme: ir.SchemeOpenAI,
		Data:   "gAAAA_mixed_group_openai_ciphertext",
	})
	require.NoError(t, err)

	origBody := []byte(`{"contents":[{"role":"user","parts":[{"text":"ping"}]},{"role":"model","parts":[{"thought":true,"text":"","thoughtSignature":"` + oaCarrier + `"},{"functionCall":{"id":"call_1","name":"lookup","args":{"seq":9007199254740993}}}]},{"role":"user","parts":[{"functionResponse":{"id":"call_1","name":"lookup","response":{"ok":true}}}]}]}`)

	groupID := int64(77)
	openAIProv := gatewayprovider.NewExecutionProvider(&provider.Record{
		ID:       101,
		Platform: capability.PlatformOpenAI,
		Type:     "apikey",
	})
	geminiProv := gatewayprovider.NewExecutionProvider(&provider.Record{
		ID:       202,
		Platform: capability.PlatformGemini,
		Type:     "apikey",
	})

	var gotConvertedBody []byte
	var gotNativeBody []byte
	selectIdx := 0
	calculator := testkit.Calculator(nil, map[string]*pricing.ModelPricing{
		"gemini-2.5-pro": {InputPricePerToken: 2e-6, OutputPricePerToken: 12e-6},
	})

	native := &gatewayexchange.UnifiedTextExecutor{Pricing: &admission.ModelPricing{Resolver: testkit.ResolverWithCards(t, calculator, nil)}}
	runtime := testAttemptBindings(AttemptBindings{
		Selection: SelectionPorts{
			SelectText: func(context.Context, selection.TextRequest) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
				selectIdx++
				if selectIdx == 1 {
					return &gatewayprovider.SelectionResult{Provider: openAIProv, Acquired: true, ReleaseFunc: func() {}}, scheduler.PlatformDecision{}, nil
				}
				return &gatewayprovider.SelectionResult{Provider: geminiProv, Acquired: true, ReleaseFunc: func() {}}, scheduler.PlatformDecision{}, nil
			},
			ReportSelection:                        func(*gatewayprovider.SelectionResult, int64, string, bool, *int) {},
			RecordOpenAIProviderSwitchForSelection: func(*gatewayprovider.SelectionResult) {},
			TempUnschedule:                         func(context.Context, int64, *failover.UpstreamFailoverError) {},
		},
		Forward: ForwardPorts{
			Exchange: func(ctx context.Context, c *gin.Context, target *gatewayprovider.ExecutionProvider, in gatewayexchange.TextExchange) (*gatewayexecution.Observation, error) {
				if in.NativeGemini != nil {
					return native.Exchange(ctx, c, target, in)
				}
				body := in.Body
				gotConvertedBody = append([]byte(nil), body...)
				return nil, &failover.UpstreamFailoverError{
					StatusCode:   http.StatusServiceUnavailable,
					ResponseBody: []byte(`{"error":{"message":"overloaded"}}`),
					Platform:     capability.PlatformOpenAI,
				}
			},
			ForwardGeminiNative: func(_ context.Context, c *gin.Context, _ *gatewayprovider.ExecutionProvider, model string, _ string, _ bool, body []byte) (*gatewayexecution.NativeResult, error) {
				gotNativeBody = append([]byte(nil), body...)
				c.JSON(http.StatusOK, gin.H{"candidates": []any{}})
				return &gatewayexecution.NativeResult{Model: model}, nil
			},
		},
	})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:generateContent", nil)
	plan := routing.Plan(routing.PlanInput{
		GroupID:        &groupID,
		RequestedModel: "gemini-2.5-pro",
		GroupMapping:   routing.GroupMappingResult{MappedModel: "gemini-2.5-pro"},
	})
	ctx := requeststate.WithClientProtocol(c.Request.Context(), protocol.ProtocolGeminiGenerateContent)
	ctx = requeststate.WithRoutePlan(ctx, plan)
	c.Request = c.Request.WithContext(ctx)

	streamStarted := false
	bridge := &textSession{
		source:        protocol.ProtocolGeminiGenerateContent,
		bindings:      runtime,
		c:             c,
		apiKey:        &apikey.APIKey{GroupID: &groupID},
		reqModel:      "gemini-2.5-pro",
		sessionHash:   "gemini:session-mixed",
		body:          append([]byte(nil), origBody...),
		streamStarted: &streamStarted,
		reqLog:        zap.NewNop(),
		forwardModel:  "gemini-2.5-pro",
		action:        "generateContent",
	}

	_, runErr := conversation.Run(conversation.Options{MaxSwitches: 2}, bridge)
	require.NoError(t, runErr)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, origBody, bridge.body, "bridge.body must remain byte-for-byte immutable across mixed-group failover")
	require.Equal(t, origBody, gotConvertedBody, "converted OpenAI attempt must receive intact trc1 carrier and 64-bit integer")
	require.NotContains(t, string(gotNativeBody), "gAAAA_mixed_group_openai_ciphertext", "native Gemini fallback must strip foreign OpenAI trc1 carrier")
	require.Contains(t, string(gotNativeBody), "9007199254740993", "native Gemini fallback must preserve exact 64-bit integer arguments")
}

// TestNativeGeminiAttemptBridge_ConvertedGenerateAndCountTokens exercises
// converted generateContent and countTokens execution through
// textSession. Generation attempts must dispatch
// Exchange with a billable result, while converted countTokens
// must dispatch ForwardConvertedGeminiCountTokens without submitting billing records.
func TestNativeGeminiAttemptBridge_ConvertedGenerateAndCountTokens(t *testing.T) {
	groupID := int64(88)
	anthropicProv := gatewayprovider.NewExecutionProvider(&provider.Record{
		ID:       303,
		Platform: capability.PlatformAnthropic,
		Type:     "apikey",
	})

	t.Run("converted_generateContent_retains_openai_result", func(t *testing.T) {
		var calledConverted bool
		pool := completion.NewUsageRecordWorkerPoolWithOptions(completion.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 8})
		defer func() { require.NoError(t, pool.StopContext(context.Background())) }()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:generateContent", nil)
		plan := routing.Plan(routing.PlanInput{
			GroupID:        &groupID,
			RequestedModel: "gemini-2.5-pro",
			GroupMapping:   routing.GroupMappingResult{MappedModel: "claude-sonnet-4-5", Mapped: true},
		})
		ctx := requeststate.WithClientProtocol(c.Request.Context(), protocol.ProtocolGeminiGenerateContent)
		ctx = requeststate.WithRoutePlan(ctx, plan)
		c.Request = c.Request.WithContext(ctx)

		runtime := testAttemptBindings(AttemptBindings{
			Recorder: &completion.Recorder{},
			Forward: ForwardPorts{
				Exchange: func(_ context.Context, c *gin.Context, target *gatewayprovider.ExecutionProvider, in gatewayexchange.TextExchange) (*gatewayexecution.Observation, error) {
					clientModel, mappedModel, stream := in.ClientModel, in.MappedModel, in.Stream
					calledConverted = true
					require.Equal(t, protocol.ProtocolAnthropicMessages, target.Route.Protocol())
					require.Equal(t, "gemini-2.5-pro", clientModel)
					require.Equal(t, "claude-sonnet-4-5", mappedModel)
					require.False(t, stream)
					c.JSON(http.StatusOK, gin.H{"candidates": []any{}})
					return &gatewayexecution.Observation{
						ModelIdentity: gatewayexecution.ModelIdentity{Model: mappedModel, UpstreamModel: mappedModel},
						Usage:         openaiwire.ForwardUsage{InputTokens: 12, OutputTokens: 5},
					}, nil
				},
			},
			Selection: SelectionPorts{
				ReportSelection: func(*gatewayprovider.SelectionResult, int64, string, bool, *int) {},
			},
		})
		runtime.Support.Submission = gatewayhttp.NewCompletionSubmission(pool, true)

		bridge := &textSession{
			source:       protocol.ProtocolGeminiGenerateContent,
			bindings:     runtime,
			c:            c,
			apiKey:       &apikey.APIKey{ID: 9, GroupID: &groupID},
			reqModel:     "gemini-2.5-pro",
			body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
			provider:     anthropicProv,
			reqLog:       zap.NewNop(),
			forwardModel: "claude-sonnet-4-5",
			action:       "generateContent",
		}

		out := bridge.Forward()
		require.NoError(t, out.Err)
		require.True(t, calledConverted)
		require.True(t, out.Completion != conversation.NoCompletion)
		require.True(t, out.Attempt.Served)

		bridge.Complete()
		require.Equal(t, uint64(1), pool.Stats().SubmittedTasks)
	})

	t.Run("converted_countTokens_skips_billing_result", func(t *testing.T) {
		var calledCount bool
		pool := completion.NewUsageRecordWorkerPoolWithOptions(completion.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 8})
		defer func() { require.NoError(t, pool.StopContext(context.Background())) }()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:countTokens", nil)
		plan := routing.Plan(routing.PlanInput{
			GroupID:        &groupID,
			RequestedModel: "gemini-2.5-pro",
			GroupMapping:   routing.GroupMappingResult{MappedModel: "claude-sonnet-4-5", Mapped: true},
		})
		ctx := requeststate.WithClientProtocol(c.Request.Context(), protocol.ProtocolGeminiGenerateContent)
		ctx = requeststate.WithRoutePlan(ctx, plan)
		c.Request = c.Request.WithContext(ctx)

		runtime := testAttemptBindings(AttemptBindings{
			Recorder: &completion.Recorder{},
			Forward: ForwardPorts{
				ForwardGeminiCountTokens: func(_ context.Context, c *gin.Context, target *gatewayprovider.ExecutionProvider, _ []byte, clientModel, mappedModel string) error {
					calledCount = true
					require.Equal(t, protocol.ProtocolAnthropicMessages, target.Route.Protocol())
					require.Equal(t, "gemini-2.5-pro", clientModel)
					require.Equal(t, "claude-sonnet-4-5", mappedModel)
					c.JSON(http.StatusOK, gin.H{"totalTokens": 27})
					return nil
				},
			},
			Selection: SelectionPorts{
				ReportSelection: func(*gatewayprovider.SelectionResult, int64, string, bool, *int) {},
			},
		})
		runtime.Support.Submission = gatewayhttp.NewCompletionSubmission(pool, true)

		bridge := &textSession{
			source:       protocol.ProtocolGeminiGenerateContent,
			bindings:     runtime,
			c:            c,
			apiKey:       &apikey.APIKey{ID: 9, GroupID: &groupID},
			reqModel:     "gemini-2.5-pro",
			body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"count me"}]}]}`),
			provider:     anthropicProv,
			reqLog:       zap.NewNop(),
			forwardModel: "claude-sonnet-4-5",
			action:       "countTokens",
		}

		out := bridge.Forward()
		require.NoError(t, out.Err)
		require.True(t, calledCount)
		require.False(t, out.Completion != conversation.NoCompletion)
		require.JSONEq(t, `{"totalTokens":27}`, rec.Body.String())

		bridge.Complete()
		require.Zero(t, pool.Stats().SubmittedTasks)
	})

	t.Run("heartbeat_committed_sse_emits_terminal_google_error_and_cli_cache_key_stays_bounded", func(t *testing.T) {
		var observedCacheKey string
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse", nil)
		c.Request = c.Request.WithContext(requeststate.WithClientProtocol(c.Request.Context(), protocol.ProtocolGeminiGenerateContent))

		// Simulate queue waiting keepalive committing HTTP 200 SSE headers before converted setup fails.
		c.Header("Content-Type", "text/event-stream")
		c.Status(http.StatusOK)
		_, _ = c.Writer.Write([]byte("\n\n"))
		c.Writer.Flush()
		require.True(t, gatewayhttp.CommittedSSE(c))

		cliHash := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		cliBody := []byte(`{"contents":[{"role":"user","parts":[{"text":"path /.gemini/tmp/` + cliHash + `/note.txt"}]}]}`)

		runtime := testAttemptBindings(AttemptBindings{
			Forward: ForwardPorts{
				Exchange: func(_ context.Context, _ *gin.Context, _ *gatewayprovider.ExecutionProvider, in gatewayexchange.TextExchange) (*gatewayexecution.Observation, error) {
					cacheKey := in.CacheKey
					observedCacheKey = cacheKey
					return nil, errors.New("pre-send setup failed")
				},
			},
			Selection: SelectionPorts{
				ReportSelection: func(*gatewayprovider.SelectionResult, int64, string, bool, *int) {},
			},
		})
		bridge := &textSession{
			source:       protocol.ProtocolGeminiGenerateContent,
			bindings:     runtime,
			c:            c,
			apiKey:       &apikey.APIKey{ID: 42, GroupID: &groupID},
			reqModel:     "gemini-2.5-pro",
			sessionHash:  "gemini:" + cliHash,
			body:         cliBody,
			provider:     anthropicProv,
			reqLog:       zap.NewNop(),
			forwardModel: "claude-sonnet-4-5",
			action:       "streamGenerateContent",
			reqStream:    true,
		}

		out := bridge.Forward()
		require.Error(t, out.Err)
		require.NotEmpty(t, observedCacheKey)
		require.LessOrEqual(t, len(observedCacheKey), 64, "converted prompt_cache_key must never exceed OpenAI 64-char limit")
		require.NotContains(t, observedCacheKey, cliHash, "raw CLI session hash must be tenant-isolated")

		bridge.OtherFailure(out.Err)
		require.Contains(t, rec.Body.String(), "data: {")
		require.Contains(t, rec.Body.String(), `"Upstream request failed"`)
	})

	t.Run("cleanNativeSignatures_latches_across_same_provider_retry_and_antigravity_claude_strips_bare_signatures", func(t *testing.T) {
		agClaudeProv := gatewayprovider.NewExecutionProvider(&provider.Record{
			ID:       404,
			Platform: capability.PlatformAntigravity,
			Type:     "oauth",
		})
		runtime := testAttemptBindings(AttemptBindings{
			Selection: SelectionPorts{
				SelectText: func(context.Context, selection.TextRequest) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
					return &gatewayprovider.SelectionResult{Provider: agClaudeProv}, scheduler.PlatformDecision{}, nil
				},
			},
		})
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/claude-sonnet-4-5:generateContent", nil)

		bareBody := []byte(`{"generationConfig":{"thinkingConfig":{"thinkingBudget":1024}},"contents":[{"role":"model","parts":[{"text":"plan","thought":true,"thoughtSignature":"bare_gem_sig"},{"functionCall":{"name":"fn","args":{}},"thoughtSignature":"bare_call_sig"}]}]}`)
		bridge := &textSession{
			source:      protocol.ProtocolGeminiGenerateContent,
			bindings:    runtime,
			c:           c,
			apiKey:      &apikey.APIKey{ID: 55, GroupID: &groupID},
			reqModel:    "claude-sonnet-4-5",
			sessionHash: "gemini:sticky_1",
			body:        bareBody, forwardBody: bareBody,
			reqLog:         zap.NewNop(),
			forwardModel:   "claude-sonnet-4-5",
			action:         "generateContent",
			signatureState: requeststate.GeminiSignatureState{BoundProviderID: 101},
		}

		// First selection switches from provider 101 -> 404; second selection retries same provider 404.
		_, err := bridge.Select(nil, 0)
		require.NoError(t, err)
		require.True(t, bridge.cleanNativeSignatures)
		_, err = bridge.Select(nil, 0)
		require.NoError(t, err)
		require.True(t, bridge.cleanNativeSignatures, "same-provider retry must retain bare-signature cleanup latch")

		prepared, err := bridge.prepareNativeAttemptBody(c.Request.Context(), agClaudeProv)
		require.NoError(t, err)
		require.NotContains(t, string(prepared), "bare_gem_sig")
		require.NotContains(t, string(prepared), "bare_call_sig")
		require.NotContains(t, string(prepared), "skip_thought_signature_validator")
		require.NotContains(t, string(prepared), "thinkingConfig")
	})
}

// Identical token observations remain visible after either kind of interruption,
// while only a converted Gemini request submits partial usage.
func TestGeminiInterruptedUsageEligibility(t *testing.T) {
	for _, native := range []bool{false, true} {
		fixture := newNativeGeminiPricingFixture(t, capability.PlatformGemini, "streamGenerateContent")
		b := fixture.bridge
		b.forwardModel = "gemini-2.5-flash"
		b.reqModel = b.forwardModel
		interrupted := errors.New("interrupted")
		usage := &gatewayexecution.NativeResult{Model: b.reqModel, Stream: true}
		usage.Usage.InputTokens = 7
		if native {
			b.bindings.Forward.ForwardGeminiNative = func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, string, string, bool, []byte) (*gatewayexecution.NativeResult, error) {
				return usage, interrupted
			}
		} else {
			b.provider = gatewayprovider.NewExecutionProvider(&provider.Record{ID: 3, Platform: capability.PlatformAnthropic, Type: "apikey"})
			b.bindings.Forward.Exchange = func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, gatewayexchange.TextExchange) (*gatewayexecution.Observation, error) {
				return gatewayexchange.NativeTextResult(usage, "/v1/messages"), interrupted
			}
		}
		out := b.Forward()
		require.ErrorIs(t, out.Err, interrupted)
		require.Equal(t, 7, out.Attempt.Usage.Tokens.InputTokens)
		require.True(t, out.Attempt.HasReceipt())
		require.Equal(t, !native, out.Completion != conversation.NoCompletion)
		require.Equal(t, 1, fixture.releases)
		require.Nil(t, out.Failure)
	}
}

// TestTextSession_GeminiCountTokensSelectOnlySkipsSlotsAndSessions confirms
// that Gemini :countTokens sessions do not allocate session tracking, pass
// scheduler.WithSelectOnly into SelectText, bypass provider-slot acquisition in
// Acquire, and skip schedule reporting in Success.
func TestTextSession_GeminiCountTokensSelectOnlySkipsSlotsAndSessions(t *testing.T) {
	fixture := newNativeGeminiPricingFixture(t, capability.PlatformGemini, "countTokens")
	b := fixture.bridge
	b.providerReleaseFunc = nil

	var newSessionCalls, selectCalls int
	var gotSelectOnly bool
	released := false
	b.bindings.Sessions.New = func() *scheduler.SessionAttempts {
		newSessionCalls++
		return &scheduler.SessionAttempts{}
	}
	b.bindings.Selection.SelectText = func(ctx context.Context, _ selection.TextRequest) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
		selectCalls++
		gotSelectOnly = scheduler.IsSelectOnly(ctx)
		return &gatewayprovider.SelectionResult{
			Provider:    b.provider,
			Acquired:    false,
			ReleaseFunc: func() { released = true },
		}, scheduler.PlatformDecision{}, nil
	}

	b.Begin()
	require.Zero(t, newSessionCalls)
	require.Nil(t, b.sessionAttempts)

	_, err := b.Select(nil, 0)
	require.NoError(t, err)
	require.Equal(t, 1, selectCalls)
	require.True(t, gotSelectOnly)

	// Even with a nil ConcurrencyHelper and Acquired: false, Acquire must succeed
	// without entering provider-slot acquisition and must retain ReleaseFunc.
	require.True(t, b.Acquire())
	b.Success()
	require.Zero(t, fixture.reports)
	b.Release()
	require.True(t, released)
}
