package textattempt

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/googleforward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/text"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog/testkit"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
)

type reviewSessions struct {
	scheduler.SessionLimitCache
	dropped []int64
}

func (c *reviewSessions) UnregisterSession(_ context.Context, id int64, _ string) error {
	c.dropped = append(c.dropped, id)
	return nil
}

type ruleRepo struct {
	errorpolicy.ErrorPassthroughRepository
}

func (ruleRepo) List(context.Context) ([]*errorpolicy.ErrorPassthroughRule, error) {
	return []*errorpolicy.ErrorPassthroughRule{{Name: "Review", Enabled: true, Platforms: []string{"antigravity"}, MatchMode: "any", ErrorCodes: []int{503}, ResponseCode: new(429), CustomMessage: new("custom-review"), SkipSLA: true}}, nil
}
func TestRecoveryAgRule(t *testing.T) {
	svc := errorpolicy.NewErrorPassthroughService(ruleRepo{}, nil)
	if e := svc.StartContext(t.Context()); e != nil {
		t.Fatal(e)
	}
	defer svc.Stop()
	failure := &forward.UpstreamFailoverError{StatusCode: 503, ResponseBody: []byte(`{"error":{"message":"capacity"}}`)}
	if svc.MatchRule("antigravity", 503, failure.ResponseBody) == nil {
		t.Fatal("setup")
	}
	for _, current := range []bool{false, true} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/antigravity/v1/messages", nil)
		gatewayhttp.BindErrorPassthroughService(c, svc)
		if current {
			s := &textSession{bindings: Bindings{Support: &attemptsupport.Support{Rules: svc}}, provider: gatewayprovider.NewExecutionProvider(&provider.Record{ID: 3, Platform: "antigravity", Type: "oauth"}), source: protocol.ProtocolAnthropicMessages, requestPlatform: "antigravity", c: c, reqLog: zap.NewNop(), streamStarted: new(bool)}
			s.Exhausted(&text.AttemptFailure{Cause: failure, Policy: failure.RetryFailure()})
		} else {
			gatewayhttp.MessagesErrorOutput{Rules: svc}.Exhausted(c, failure, "antigravity", false)
		}
		t.Logf("current=%v status=%d skipSLA=%t body=%s", current, rec.Code, c.GetBool(gatewayhttp.OpsSkipSLAPassthroughKey), rec.Body.String())
		if (rec.Code == 429 && c.GetBool(gatewayhttp.OpsSkipSLAPassthroughKey)) == current {
			t.Error("unexpected rule baseline")
		}
	}
}

type reviewRepo struct {
	selection.Providers
	failure   error
	providers []gatewayprovider.ExecutionProvider
}

func (r *reviewRepo) ListSchedulableByGroupIDAndPlatforms(_ context.Context, _ int64, _ []string) ([]gatewayprovider.ExecutionProvider, error) {
	return r.providers, r.failure
}
func (r *reviewRepo) GetByID(_ context.Context, id int64) (*gatewayprovider.ExecutionProvider, error) {
	for _, v := range r.providers {
		if v.Record.ID == id {
			return &v, nil
		}
	}
	return nil, errors.New("provider unbound")
}

type reviewLiveSessions struct {
	reviewSessions
	registered []int64
}

func (s *reviewLiveSessions) RegisterSession(_ context.Context, id int64, _ string, _ int, _ time.Duration) (bool, error) {
	s.registered = append(s.registered, id)
	return true, nil
}
func TestRecoveryRealSelection(t *testing.T) {
	sessions := &reviewLiveSessions{}
	group := &routing.Group{ID: 91, Hydrated: true, Status: routing.StatusActive, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}}
	repo := &reviewRepo{}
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
	rt := New(Bindings{Sessions: SessionPorts{New: generic.NewSessionAttempts, Track: generic.TrackSessionAttempt},
		Selection: SelectionPorts{SelectText: choices.SelectText},
		Forward: ForwardPorts{Exchange: func(_ context.Context, _ *gin.Context, p *gatewayprovider.ExecutionProvider, _ gatewayhttp.TextExchange) (*forward.OpenAIResult, error) {
			attempts = append(attempts, p.Record.ID)
			if p.Record.ID == 1 {
				return nil, &forward.UpstreamFailoverError{StatusCode: 502}
			}
			if p.Record.ID == 2 {
				repo.providers = repo.providers[2:]
				return nil, &forward.UpstreamFailoverError{StatusCode: 502, RetryableOnSameProvider: true, SameProviderRetryDelay: time.Millisecond}
			}
			return &forward.OpenAIResult{Model: "claude-test"}, nil
		}}})
	s := &textSession{bindings: rt.bindings, c: c, source: protocol.ProtocolAnthropicMessages, reqLog: zap.NewNop(), streamStarted: new(bool), apiKey: &apikey.APIKey{ID: 1, Group: group, GroupID: &group.ID}, reqModel: "claude-test", forwardModel: "claude-test", sessionHash: "user-session"}
	out, err := text.Run(text.Options{MaxSwitches: 1}, s)
	t.Logf("max=1 provider sequence=%v switches=%d servedBy=%d registered=%v sessionsUnregistered=%v err=%v", attempts, s.switchCount, out.Provider.ID, sessions.registered, sessions.dropped, err)
	if out.Provider.ID != 3 || s.switchCount != 1 || len(sessions.dropped) != 1 {
		t.Fatal("reselection baseline changed")
	}
}
func TestRecoveryMessageCapabilityFailure(t *testing.T) {
	for _, proto := range []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolGeminiGenerateContent} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		s := &textSession{bindings: New(Bindings{}).bindings, c: c, source: proto, reqLog: zap.NewNop(), streamStarted: new(bool), apiKey: &apikey.APIKey{ID: 1}, reqModel: "alias", forwardModel: "test"}
		s.SelectionFailure(apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "the selected model route produces only images"), 0, nil)
		t.Logf("%s: response=%d %s", proto, rec.Code, rec.Body.String())
		if (rec.Code == 400) == (proto == protocol.ProtocolAnthropicMessages) {
			t.Error("capability rejection misclassified as capacity")
		}
	}
}
func TestRecoveryGrokBudget(t *testing.T) {
	s := failover.NewFailoverState[*text.AttemptFailure](10)
	a := failover.Recovery{ProviderID: 1, OAuth: failover.OAuth429Provider{Grok: true}}
	b := failover.Recovery{ProviderID: 2, RetryLimit: 3}
	first := s.Recover(t.Context(), nil, a, &text.AttemptFailure{Cause: errors.New("quota"), Policy: &failover.FailureInfo{StatusCode: 429, RetryNext: true}})
	second := s.Recover(t.Context(), nil, b, &text.AttemptFailure{Cause: errors.New("unavailable"), Policy: &failover.FailureInfo{StatusCode: 503, RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryDelay: time.Millisecond}})
	t.Logf("next provider allowed=%v retry after followup allowed=%v switches=%d", first == failover.FailoverContinue, second == failover.FailoverContinue, s.SwitchCount)
	if first != failover.FailoverContinue || second != failover.FailoverContinue {
		t.Error("unexpected retry sequence")
	}
}
func TestRecoveryGeminiRealSelection(t *testing.T) {
	group := &routing.Group{ID: 91, Hydrated: true, Status: routing.StatusActive, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}}
	ctx := requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), group), protocol.ProtocolGeminiGenerateContent)
	repo := &reviewRepo{}
	choices := selection.NewCompatible(selection.CompatibleDependencies{Reads: selection.Reads{Providers: repo}}, selection.DefaultOptions())
	input := selection.TextRequest{GroupID: &group.ID, RequestedModel: "gpt-5", RoutingModel: "gpt-5"}
	_, _, err := choices.SelectText(ctx, input)
	if err != nil {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1beta/models/gpt-5:generateContent", nil)
		s := &textSession{bindings: New(Bindings{}).bindings, c: c, source: protocol.ProtocolGeminiGenerateContent, reqLog: zap.NewNop(), streamStarted: new(bool), apiKey: &apikey.APIKey{ID: 1, GroupID: &group.ID, Group: group}, reqModel: "gpt-5", forwardModel: "gpt-5"}
		s.SelectionFailure(err, 0, nil)
		t.Logf("empty pool client response=%s", rec.Body.String())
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
	s := &textSession{bindings: New(Bindings{}).bindings, c: c, source: protocol.ProtocolGeminiGenerateContent, reqLog: zap.NewNop(), streamStarted: new(bool), apiKey: &apikey.APIKey{ID: 1, GroupID: &group.ID, Group: group}, reqModel: "gpt-5", forwardModel: "gpt-5"}
	s.SelectionFailure(err, 0, nil)
	t.Logf("repository error client response=%s", rec.Body.String())
	if !strings.Contains(rec.Body.String(), "internal-store-message") {
		t.Error("selection error baseline changed")
	}
}

func TestRecoveryMessagesRealSelection(t *testing.T) {
	group := &routing.Group{ID: 91, Hydrated: true, Status: routing.StatusActive, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}}
	ctx := requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), group), protocol.ProtocolAnthropicMessages)
	ctx = routing.WithModelAttributes(ctx, &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}})
	repo := &reviewRepo{}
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
		s := &textSession{bindings: New(Bindings{}).bindings, c: c, source: protocol.ProtocolAnthropicMessages, reqLog: zap.NewNop(), streamStarted: new(bool), apiKey: &apikey.APIKey{ID: 1, GroupID: &group.ID, Group: group}, reqModel: "gpt-image-1", forwardModel: "gpt-image-1"}
		s.SelectionFailure(err, 0, nil)
		t.Logf("messages result=%s", rec.Body.String())
		if rec.Code != 503 {
			t.Error("typed error baseline changed")
		}
	}
}

func TestRecoverySecondPromptTooLong(t *testing.T) {
	for _, allow := range []bool{false, true} {
		var calls, mapped int
		bindings := Bindings{
			Selection: SelectionPorts{SelectText: func(_ context.Context, in selection.TextRequest) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
				target := gatewayprovider.NewExecutionProvider(&provider.Record{ID: *in.GroupID, Platform: "antigravity", Type: "oauth"})
				return &gatewayprovider.SelectionResult{Provider: target, Acquired: true, ReleaseFunc: func() {}}, scheduler.PlatformDecision{}, nil
			}},
			Forward: ForwardPorts{
				Exchange: func(_ context.Context, _ *gin.Context, p *gatewayprovider.ExecutionProvider, _ gatewayhttp.TextExchange) (*forward.OpenAIResult, error) {
					calls++
					return nil, &antigravity.PromptTooLongError{StatusCode: 400, Body: []byte(`{"error":{"message":"prompt is too long"}}`)}
				},
				WriteMappedClaudeError: func(c *gin.Context, p *gatewayprovider.ExecutionProvider, status int, id string, body []byte) error {
					mapped++
					return gatewayhttp.NewGoogleBoundary(c, googleforward.Options{}, true).MappedClaudeError(p, status, id, body)
				}},
		}
		if allow {
			bindings.Fallback.Resolve = func(_ context.Context, key *apikey.APIKey, id int64, _ protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
				return authorizedMessageFallback(key, id), nil, nil
			}
		}
		b, _, rec := newFallbackMessageBridge(t, bindings)
		_, err := text.Run(text.Options{MaxSwitches: 1}, b)
		t.Logf("fallback=%v attempts=%v mapped=%v err=%v response=%v %s", allow, calls, mapped, err, rec.Code, rec.Body.String())
		if (rec.Code == 400 && mapped == 1) == allow {
			t.Error("unexpected prompt response")
		}
	}
}
