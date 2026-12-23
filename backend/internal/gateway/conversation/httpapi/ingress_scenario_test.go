package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	httptestkit "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/testkit"
	"github.com/TokenFlux/TokenRouter/internal/gateway/moderationflow"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// ingress_scenario_test.go records real HTTP admission through the session boundary.
type openAITextEntryProbe struct {
	httptestkit.ConcurrencyHooks
	gatewayhttp.ModerationPort
	events      []string
	key         *apikey.APIKey
	call        *textSession
	eligibility error
	canceled    bool
}

type openAITextReadProbe struct {
	io.Reader
	reads int
}

type prefaceBackend struct {
	gatewayhttp.ModerationPort
	key    *apikey.APIKey
	c      *gin.Context
	events []string
	block  bool
}

type geminiPrefaceBackend struct {
	base             *prefaceBackend
	output           *textSession
	bound            int64
	onExecute        func(context.Context, *textSession)
	eligibilityCalls int
	hadLease         bool
}

func (b *openAITextReadProbe) Read(p []byte) (int, error) { b.reads++; return b.Reader.Read(p) }
func (*openAITextReadProbe) Close() error                 { return nil }

func (p *openAITextEntryProbe) ApplyUserPromptReplacementToBody(_ context.Context, body []byte, _ string) []byte {
	return body
}

func (p *openAITextEntryProbe) Check(context.Context, moderation.ContentModerationCheckInput) (*moderation.ContentModerationDecision, error) {
	p.events = append(p.events, "moderate")
	return nil, nil
}

func (p *openAITextEntryProbe) CheckKey(context.Context, *apikey.APIKey, *billing.UserSubscription, string, bool) error {
	p.events = append(p.events, "eligibility")
	return p.eligibility
}

func (p *openAITextEntryProbe) ReleaseUserSlot(context.Context, int64, string) error {
	p.events = append(p.events, "user-release")
	return nil
}

func newOpenAITextEntryProbe(t *testing.T, body string) (*openAITextEntryProbe, *TextHandler, *gin.Context, *httptest.ResponseRecorder, *openAITextReadProbe) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reader := &openAITextReadProbe{Reader: strings.NewReader(body)}
	c.Request.Body = reader
	c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 7, Concurrency: 2})
	p := &openAITextEntryProbe{key: &apikey.APIKey{ID: 9, UserID: 7}}
	c.Set(string(keyhttp.ContextKeyAPIKey), p.key)
	p.AcquireUserSlotFn = func(context.Context, int64, int, string) (bool, error) {
		p.events = append(p.events, "user-slot")
		if p.canceled {
			return false, context.Canceled
		}
		return true, nil
	}
	blocks := session.NewCyberBlocks(nil, func(context.Context) (bool, time.Duration) {
		p.events = append(p.events, "cyber-check")
		return false, 0
	}, nil)
	h := NewTextHandler(TextOptions{MaxBodyBytes: 1 << 20, MaxSwitches: 2}, TextBindings{
		Dependencies: gatewayhttp.OpenAIDependencies{Handler: true, Gateway: true, Keys: true, Funding: true, Concurrency: true},
		Resources:    &gatewayhttp.OpenAIHTTPResources{Concurrency: gatewayhttp.NewConcurrencyHelper(scheduler.NewConcurrencyService(p), gatewayhttp.SSEPingFormatNone, 0)},
		Funding:      p,
		Moderation:   p,
		Cyber:        gatewayhttp.NewBoundCyberHandler(blocks, p, moderationflow.Runtime{}),
		PlanRoute: func(context.Context, *apikey.APIKey, string) routing.RoutePlan {
			p.events = append(p.events, "plan")
			return routing.RoutePlan{}
		},
	}, p, AttemptBindings{})
	h.run = func(s *textSession) {
		p.events = append(p.events, "execution")
		p.call = s
	}
	return p, h, c, w, reader
}

func assertOpenAITextEventBefore(t *testing.T, events []string, a, b string) {
	t.Helper()
	ai, bi := -1, -1
	for i, e := range events {
		if e == a {
			ai = i
		}
		if e == b {
			bi = i
		}
	}
	require.GreaterOrEqual(t, ai, 0, events)
	require.Greater(t, bi, ai, events)
}

func (p *prefaceBackend) ApplyUserPromptReplacementToBody(_ context.Context, b []byte, format string) []byte {
	if p.c != nil {
		if model := gatewayhttp.GetOpsModel(p.c); model != "" {
			p.events = append(p.events, "request:"+model)
		}
		if _, ok := p.c.Get("ops_request_type"); ok {
			p.events = append(p.events, "endpoint")
		}
	}
	p.events = append(p.events, "prompt:"+format)
	return b
}

func (p *prefaceBackend) Check(_ context.Context, in moderation.ContentModerationCheckInput) (*moderation.ContentModerationDecision, error) {
	p.events = append(p.events, "moderate:"+in.Protocol)
	return &moderation.Decision{Blocked: p.block, Message: "blocked"}, nil
}

func (p *prefaceBackend) Plan(_ context.Context, k *apikey.APIKey, m string) routing.RoutePlan {
	p.events = append(p.events, "plan")
	return routing.Plan(routing.PlanInput{RequestedModel: m, GroupID: k.GroupID, GroupMapping: routing.GroupMappingResult{Mapped: true, MappedModel: "mapped-model"}})
}

func (p *geminiPrefaceBackend) CheckKey(ctx context.Context, _ *apikey.APIKey, _ *billing.UserSubscription, _ string, _ bool) error {
	p.eligibilityCalls++
	p.hadLease = scheduler.RequestLease(ctx) != nil
	if gatewayhttp.BoundErrorPassthroughService(p.base.c) != nil {
		p.base.events = append(p.base.events, "errors")
	}
	p.base.events = append(p.base.events, "eligibility")
	return nil
}

func (p *geminiPrefaceBackend) serve(c *gin.Context, concurrency *gatewayhttp.ConcurrencyHelper) {
	p.base.c = c
	c.Set(string(keyhttp.ContextKeyAPIKey), p.base.key)
	h := NewTextHandler(TextOptions{}, TextBindings{
		Funding: p, Moderation: p.base, PlanRoute: p.base.Plan, Errors: &errorpolicy.ErrorPassthroughService{},
	}, p.base, AttemptBindings{})
	h.Gemini = GeminiServices{
		ValidateModel: func(string) bool { return true },
		Lookup:        func(context.Context, *int64, string) (int64, error) { return p.bound, nil },
		Concurrency:   concurrency,
	}
	h.run = func(s *textSession) {
		p.output = s
		if _, ok := requeststate.PrefetchedStickyProviderIDFromContext(s.Context()); ok {
			p.base.events = append(p.base.events, "prefetch")
		}
		p.base.events = append(p.base.events, "execution")
		if p.onExecute != nil {
			p.onExecute(s.Context(), s)
		}
	}
	h.GeminiV1BetaModels(c)
}

func prefaceContext(body string) (*gin.Context, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/test", strings.NewReader(body))
	c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 42, Concurrency: 0})
	return c, w
}

func prefaceKey() *apikey.APIKey {
	id := int64(7)
	return &apikey.APIKey{ID: 9, GroupID: &id, Group: &routing.Group{ID: id, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolGeminiGenerateContent}}}
}

func prefaceConcurrency() *gatewayhttp.ConcurrencyHelper {
	return gatewayhttp.NewConcurrencyHelper(scheduler.NewConcurrencyService(nil), gatewayhttp.SSEPingFormatNone, 0)
}
