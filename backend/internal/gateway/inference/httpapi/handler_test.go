package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// handler_test.go drives both JSON routes across a provider switch and
// observes the resulting usage and settlement through real completion code.

// TestInferenceRetryAndCompletion verifies how often the admitted model is
// mapped, which payload is billed and when each held slot is released.
func TestInferenceRetryAndCompletion(t *testing.T) {
	const body = `{"model":"alias","id":"session","input":"hello"}`
	const mapped = `{"model":"gpt-4o","id":"session","input":"hello"}`
	for _, tc := range []struct {
		path       string
		rewrites   int
		capability provider.OpenAIEndpointCapability
	}{
		{"/v1/embeddings", 2, provider.OpenAIEndpointCapabilityEmbeddings},
		{"/v1/alpha/search", 1, provider.OpenAIEndpointCapabilityAlphaSearch},
	} {
		t.Run(tc.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(body))
			groupID := int64(2)
			key := &apikey.APIKey{ID: 11, UserID: 8, User: &identity.User{ID: 8, Balance: 10}, GroupID: &groupID, Group: &routing.Group{ID: groupID, RateMultiplier: 1}}
			c.Set(string(keyhttp.ContextKeyAPIKey), key)
			c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 8, Concurrency: 1})
			logs := &testkit.UsageLogStore{Inserted: true}
			funds := &testkit.SettlementStore{}
			h := &Handler{}
			h.Dependencies = gatewayhttp.OpenAIDependencies{Handler: true, Gateway: true, Keys: true, Funding: true, Concurrency: true}
			h.MaxSwitches = 1
			h.Common.Support = &attemptsupport.Support{Submission: gatewayhttp.NewCompletionSubmission(nil, true)}
			h.Common.Recorder = testkit.NewRecording(logs, funds, nil, false).Core(nil)
			var events []string
			h.AcquireUser = func(*gin.Context, int64, int, bool, *bool, *zap.Logger) (func(), bool) {
				events = append(events, "user")
				return func() { events = append(events, "release user") }, true
			}
			h.CheckFunding = func(context.Context, *apikey.APIKey, *billing.UserSubscription, string, bool) error {
				events = append(events, "funding")
				return nil
			}
			h.PlanRoute = func(_ context.Context, _ *apikey.APIKey, model string) routing.RoutePlan {
				require.Equal(t, "alias", model)
				return routing.Plan(routing.PlanInput{RequestedModel: model, GroupMapping: routing.GroupMappingResult{Mapped: true, MappedModel: "gpt-4o"}})
			}
			h.Common.Selection.SelectProviderWithSchedulerForCapability = func(_ context.Context, _ *int64, _, _, model string, excluded map[int64]struct{}, _ egress.OpenAIUpstreamTransport, capability provider.OpenAIEndpointCapability, _, _ bool, _ ...string) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
				require.Equal(t, "alias", model)
				require.Equal(t, tc.capability, capability)
				id := int64(len(excluded) + 1)
				target := gatewayprovider.NewExecutionProvider(&provider.Record{ID: id, Platform: "openai", Type: "apikey"})
				return &gatewayprovider.SelectionResult{Provider: target, Acquired: true, ReleaseFunc: func() { events = append(events, "release") }}, scheduler.PlatformDecision{}, nil
			}
			h.Common.Selection.ReportSelection = func(_ *gatewayprovider.SelectionResult, _ int64, _ string, ok bool, _ *int) {
				events = append(events, "feedback")
			}
			switches, rewrites := 0, 0
			h.Common.Selection.RecordSwitch = func() { switches++ }
			h.Common.Selection.RecordOpenAIProviderSwitchForSelection = func(*gatewayprovider.SelectionResult) { switches++ }
			h.Common.Forward.ReplaceModelInBody = func(src []byte, model string) []byte {
				require.Equal(t, body, string(src))
				require.Equal(t, "gpt-4o", model)
				rewrites++
				return []byte(mapped)
			}
			h.Common.Forward.MatchOpenAITLSFingerprintRouterForRequest = func(*gin.Context, *gatewayprovider.ExecutionProvider) egress.TLSFingerprintRouterMatchResult {
				return egress.TLSFingerprintRouterMatchResult{}
			}
			h.Common.Forward.EnforceOpenAIClientPolicyForRequest = func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, []byte, egress.TLSFingerprintRouterMatchResult) error {
				return nil
			}
			forward := func(target *gatewayprovider.ExecutionProvider, raw []byte) (*execution.Observation, error) {
				events = append(events, "forward")
				require.Equal(t, mapped, string(raw))
				if target.Record.ID == 1 {
					return nil, &failover.UpstreamFailoverError{StatusCode: 503}
				}
				result := &execution.Observation{RequestID: "upstream", ModelIdentity: execution.ModelIdentity{Model: "gpt-4o", UpstreamModel: "gpt-4o"}}
				result.Usage.InputTokens = 17
				return result, nil
			}
			h.ForwardEmbeddings = func(_ context.Context, _ *gin.Context, target *gatewayprovider.ExecutionProvider, body []byte, _ string) (*execution.Observation, error) {
				return forward(target, body)
			}
			h.ForwardAlphaSearch = func(_ context.Context, _ *gin.Context, target *gatewayprovider.ExecutionProvider, body []byte, _ ...egress.TLSFingerprintRouterMatchResult) (*execution.Observation, error) {
				return forward(target, body)
			}
			if tc.path == "/v1/embeddings" {
				h.Embeddings(c)
			} else {
				h.AlphaSearch(c)
			}
			require.Equal(t, 1, switches)
			require.Equal(t, tc.rewrites, rewrites)
			require.Equal(t, []string{"user", "funding", "forward", "release", "feedback", "forward", "release", "feedback", "release user"}, events)
			require.Equal(t, 1, logs.Calls)
			require.Equal(t, 17, logs.LastLog.InputTokens)
			require.Equal(t, 1, funds.Calls)
			if tc.path == "/v1/alpha/search" {
				require.Equal(t, billing.HashUsageRequestPayload([]byte(body)), funds.LastCmd.RequestPayloadHash)
			}
		})
	}
}
