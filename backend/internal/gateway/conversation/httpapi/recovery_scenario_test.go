package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

type registrationLog struct {
	scheduler.SessionLimitCache
	dropped []int64
}

type ruleRepo struct {
	errorpolicy.ErrorPassthroughRepository
}

type recoveryProviders struct {
	selection.Providers
	failure   error
	providers []gatewayprovider.ExecutionProvider
}

type recoverySessions struct {
	registrationLog
	registered []int64
}

func (c *registrationLog) UnregisterSession(_ context.Context, id int64, _ string) error {
	c.dropped = append(c.dropped, id)
	return nil
}

func (ruleRepo) List(context.Context) ([]*errorpolicy.ErrorPassthroughRule, error) {
	return []*errorpolicy.ErrorPassthroughRule{{Name: "Review", Enabled: true, Platforms: []string{"antigravity"}, MatchMode: "any", ErrorCodes: []int{503}, ResponseCode: new(429), CustomMessage: new("custom-review"), SkipSLA: true}}, nil
}

func TestRecoveryMessagesHonorsFailedProviderRule(t *testing.T) {
	svc := errorpolicy.NewErrorPassthroughService(ruleRepo{}, nil)
	if e := svc.StartContext(t.Context()); e != nil {
		t.Fatal(e)
	}
	defer svc.Stop()
	failure := &failover.UpstreamFailoverError{StatusCode: 503, ResponseBody: []byte(`{"error":{"message":"capacity"}}`)}
	if svc.MatchRule("antigravity", 503, failure.ResponseBody) == nil {
		t.Fatal("setup")
	}
	failure.Platform = "antigravity"
	for _, path := range []string{"/v1/messages", "/antigravity/v1/messages"} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, path, nil)
		s := &textSession{bindings: AttemptBindings{Support: &gatewayhttp.AttemptResources{Rules: svc}}, source: protocol.ProtocolAnthropicMessages, c: c, reqLog: zap.NewNop(), streamStarted: new(bool)}
		s.Exhausted(&failover.AttemptFailure{Cause: failure, Policy: failure.RetryFailure()})
		require.Equal(t, 429, rec.Code)
		require.Contains(t, rec.Body.String(), "custom-review")
		require.True(t, c.GetBool(gatewayhttp.OpsSkipSLAPassthroughKey))
	}
}

func (r *recoveryProviders) ListSchedulableByGroupIDAndPlatforms(_ context.Context, _ int64, _ []string) ([]gatewayprovider.ExecutionProvider, error) {
	return r.providers, r.failure
}

func (r *recoveryProviders) GetByID(_ context.Context, id int64) (*gatewayprovider.ExecutionProvider, error) {
	for _, v := range r.providers {
		if v.Record.ID == id {
			return &v, nil
		}
	}
	return nil, errors.New("provider unbound")
}

func (s *recoverySessions) RegisterSession(_ context.Context, id int64, _ string, _ int, _ time.Duration) (bool, error) {
	s.registered = append(s.registered, id)
	return true, nil
}

func TestRecoveryPinnedProviderUnavailable(t *testing.T) {
	for _, mode := range []accessview.GroupSchedulerType{accessview.GroupSchedulerTypeBasic, accessview.GroupSchedulerTypeAdvanced} {
		for _, budget := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/budget-%d", mode, budget), func(t *testing.T) { testProviderDisappearsDuringRetry(t, mode, budget) })
		}
	}
}

func testProviderDisappearsDuringRetry(t *testing.T, mode accessview.GroupSchedulerType, budget int) {
	sessions := &recoverySessions{}
	group := &routing.Group{ID: 91, Hydrated: true, SchedulerType: mode, Status: routing.StatusActive, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}}
	repo := &recoveryProviders{}
	for i := 1; i <= 3; i++ {
		p := gatewayprovider.NewExecutionProvider(&provider.Record{ID: int64(i), Priority: i, Platform: "anthropic", Type: "oauth", Status: provider.StatusActive, Schedulable: true, Concurrency: 2, GroupIDs: []int64{91}, Extra: map[string]any{"max_sessions": 1}, Credentials: map[string]any{"model_whitelist": []string{"*"}}})
		repo.providers = append(repo.providers, *p)
	}
	generic := selection.NewGeneric(selection.GenericDependencies{Sessions: sessions}, selection.DefaultOptions())
	choices := selection.NewCompatible(selection.CompatibleDependencies{Reads: selection.Reads{Providers: repo}, Generic: generic}, selection.DefaultOptions())
	ctx := requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), group), protocol.ProtocolAnthropicMessages)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil)
	var attempts []int64
	rt := testAttemptBindings(AttemptBindings{
		Sessions:  SessionPorts{New: generic.NewSessionAttempts, Track: generic.TrackSessionAttempt},
		Selection: SelectionPorts{SelectText: choices.SelectText},
		Forward: ForwardPorts{Exchange: func(_ context.Context, _ *gin.Context, p *gatewayprovider.ExecutionProvider, _ gatewayexchange.TextExchange) (*gatewayexecution.Observation, error) {
			attempts = append(attempts, p.Record.ID)
			if p.Record.ID == 1 {
				return nil, &failover.UpstreamFailoverError{StatusCode: 502}
			}
			if p.Record.ID == 2 {
				repo.providers = repo.providers[2:]
				return nil, &failover.UpstreamFailoverError{StatusCode: 502, RetryableOnSameProvider: true, SameProviderRetryDelay: time.Millisecond}
			}
			return &gatewayexecution.Observation{ModelIdentity: gatewayexecution.ModelIdentity{Model: "claude-test"}}, nil
		}},
	})
	s := &textSession{bindings: rt, c: c, source: protocol.ProtocolAnthropicMessages, reqLog: zap.NewNop(), streamStarted: new(bool), apiKey: &apikey.APIKey{ID: 1, Group: group, GroupID: &group.ID}, reqModel: "claude-test", forwardModel: "claude-test", sessionHash: "user-session"}
	out, err := conversation.Run(conversation.Options{MaxSwitches: budget}, s)
	if budget == 2 {
		require.NoError(t, err)
		require.Equal(t, []int64{1, 2, 3}, attempts)
		require.Equal(t, int64(3), out.Provider.ID)
		require.Equal(t, 2, s.switchCount)
		require.ElementsMatch(t, []int64{1, 2}, sessions.dropped)
		return
	}
	require.Error(t, err)
	require.Equal(t, []int64{1, 2}, attempts)
	require.Equal(t, 1, s.switchCount)
	require.ElementsMatch(t, sessions.registered, sessions.dropped)
}

func TestRecoveryMessageCapabilityFailure(t *testing.T) {
	for _, proto := range []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolGeminiGenerateContent} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		s := &textSession{bindings: AttemptBindings{}, c: c, source: proto, reqLog: zap.NewNop(), streamStarted: new(bool), apiKey: &apikey.APIKey{ID: 1}, reqModel: "alias", forwardModel: "test"}
		s.SelectionFailure(apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "the selected model route produces only images"), 0, nil)
		t.Logf("%s: response=%d %s", proto, rec.Code, rec.Body.String())
		if rec.Code != 400 {
			t.Error("capability rejection misclassified as capacity")
		}
	}
}

func TestRecoveryRateLimitPermitsIndependentProviderPool(t *testing.T) {
	s := failover.NewFailoverState[*failover.AttemptFailure](10)
	a := failover.Recovery{ProviderID: 1}
	b := failover.Recovery{ProviderID: 2, RetryLimit: 3}
	first := s.Recover(t.Context(), nil, a, &failover.AttemptFailure{Cause: errors.New("quota"), Policy: &failover.FailureInfo{StatusCode: 429, RetryNext: true}})
	second := s.Recover(t.Context(), nil, b, &failover.AttemptFailure{Cause: errors.New("unavailable"), Policy: &failover.FailureInfo{StatusCode: 503, RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryDelay: time.Millisecond}})
	t.Logf("next provider allowed=%v retry after followup allowed=%v switches=%d", first.Action == failover.SwitchProvider, second.Action == failover.RetrySameProvider, s.SwitchCount)
	if first.Action != failover.SwitchProvider || second.Action != failover.RetrySameProvider || second.ProviderID != 2 {
		t.Error("unexpected retry sequence")
	}
}

func TestRecoveryGeminiRedactsSelectionDiagnostics(t *testing.T) {
	group := &routing.Group{ID: 91, Hydrated: true, Status: routing.StatusActive, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}}
	ctx := requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), group), protocol.ProtocolGeminiGenerateContent)
	repo := &recoveryProviders{}
	choices := selection.NewCompatible(selection.CompatibleDependencies{Reads: selection.Reads{Providers: repo}}, selection.DefaultOptions())
	input := selection.TextRequest{GroupID: &group.ID, RequestedModel: "gpt-5", RoutingModel: "gpt-5"}
	_, _, err := choices.SelectText(ctx, input)
	if err != nil {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1beta/models/gpt-5:generateContent", nil)
		s := &textSession{bindings: AttemptBindings{}, c: c, source: protocol.ProtocolGeminiGenerateContent, reqLog: zap.NewNop(), streamStarted: new(bool), apiKey: &apikey.APIKey{ID: 1, GroupID: &group.ID, Group: group}, reqModel: "gpt-5", forwardModel: "gpt-5"}
		s.SelectionFailure(err, 0, nil)
		require.NotContains(t, rec.Body.String(), "OpenAI")
	}
	if err == nil {
		t.Fatal("setup: expected an empty pool")
	}
	repo.failure = fmt.Errorf("could not load rows: internal-store-message")
	_, _, err = choices.SelectText(ctx, input)
	if err == nil {
		t.Fatal("setup: expected store failure")
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1beta/models/gpt-5:generateContent", nil)
	s := &textSession{bindings: AttemptBindings{}, c: c, source: protocol.ProtocolGeminiGenerateContent, reqLog: zap.NewNop(), streamStarted: new(bool), apiKey: &apikey.APIKey{ID: 1, GroupID: &group.ID, Group: group}, reqModel: "gpt-5", forwardModel: "gpt-5"}
	s.SelectionFailure(err, 0, nil)
	t.Logf("repository error client response=%s", rec.Body.String())
	if strings.Contains(rec.Body.String(), "internal-store-message") {
		t.Error("selection error baseline changed")
	}
}

func TestRecoveryMessagesImageOnlyModelRejected(t *testing.T) {
	group := &routing.Group{ID: 91, Hydrated: true, Status: routing.StatusActive, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}}
	ctx := requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), group), protocol.ProtocolAnthropicMessages)
	ctx = routing.WithModelAttributes(ctx, testkit.RuntimeReaders(nil).Attributes)
	repo := &recoveryProviders{}
	p := gatewayprovider.NewExecutionProvider(&provider.Record{ID: 7, Platform: "openai", Type: "apikey", Status: provider.StatusActive, Schedulable: true, Concurrency: 2, GroupIDs: []int64{91}, Credentials: map[string]any{"model_whitelist": []string{"*"}, "upstream_protocols": []any{"openai_responses"}}})
	repo.providers = []gatewayprovider.ExecutionProvider{*p}
	choices := selection.NewCompatible(selection.CompatibleDependencies{Reads: selection.Reads{Providers: repo}}, selection.DefaultOptions())
	input := selection.TextRequest{GroupID: &group.ID, RequestedModel: "gpt-image-1", RoutingModel: "gpt-image-1"}
	_, _, err := choices.SelectText(ctx, input)
	t.Logf("selector err=%v", err)
	if !routing.IsModelAttributeError(err) {
		t.Fatal("setup: no model attribute rejection")
	}
	if err != nil {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil)
		s := &textSession{bindings: AttemptBindings{}, c: c, source: protocol.ProtocolAnthropicMessages, reqLog: zap.NewNop(), streamStarted: new(bool), apiKey: &apikey.APIKey{ID: 1, GroupID: &group.ID, Group: group}, reqModel: "gpt-image-1", forwardModel: "gpt-image-1"}
		s.SelectionFailure(err, 0, nil)
		t.Logf("messages result=%s", rec.Body.String())
		if rec.Code != 400 {
			t.Error("typed error baseline changed")
		}
	}
}

func TestRetryAfterSurvivesSelectionExhaustion(t *testing.T) {
	for _, mode := range []accessview.GroupSchedulerType{accessview.GroupSchedulerTypeBasic, accessview.GroupSchedulerTypeAdvanced} {
		t.Run(string(mode), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				group := &routing.Group{ID: 91, Hydrated: true, SchedulerType: mode, Status: routing.StatusActive, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}}
				p := gatewayprovider.NewExecutionProvider(&provider.Record{ID: 1, Priority: 1, Platform: "anthropic", Type: capability.ProviderTypeAPIKey, Status: provider.StatusActive, Schedulable: true, Concurrency: 2, GroupIDs: []int64{91}, Credentials: map[string]any{"model_whitelist": []string{"*"}, "pool_mode": true, "pool_mode_retry_count": 3}})
				repo := &recoveryProviders{providers: []gatewayprovider.ExecutionProvider{*p}}
				choices := selection.NewCompatible(selection.CompatibleDependencies{Reads: selection.Reads{Providers: repo}}, selection.DefaultOptions())
				ctx := requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), group), protocol.ProtocolAnthropicMessages)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil)
				start := time.Now()
				var calls []time.Duration
				rt := testAttemptBindings(AttemptBindings{Selection: SelectionPorts{SelectText: choices.SelectText}, Forward: ForwardPorts{Exchange: func(_ context.Context, _ *gin.Context, p *gatewayprovider.ExecutionProvider, _ gatewayexchange.TextExchange) (*gatewayexecution.Observation, error) {
					calls = append(calls, time.Since(start))
					if len(calls) == 1 {
						return nil, &failover.UpstreamFailoverError{StatusCode: 503, RetryableOnSameProvider: true, ResponseHeaders: map[string][]string{"Retry-After": {"30"}}}
					}
					return &gatewayexecution.Observation{ModelIdentity: gatewayexecution.ModelIdentity{Model: "claude-test"}}, nil
				}}})
				s := &textSession{bindings: rt, c: c, source: protocol.ProtocolAnthropicMessages, reqLog: zap.NewNop(), streamStarted: new(bool), apiKey: &apikey.APIKey{ID: 1, Group: group, GroupID: &group.ID}, reqModel: "claude-test", forwardModel: "claude-test", sessionHash: "session"}
				_, err := conversation.Run(conversation.Options{MaxSwitches: 2}, s)
				require.Error(t, err)
				require.Equal(t, []time.Duration{0}, calls)
				require.Equal(t, "30", rec.Header().Get("Retry-After"))
				require.Zero(t, time.Since(start))
			})
		})
	}
}
