package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	openaiprotocol "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// client_group_fallback_scenario_test.go verifies client-group fallback across text and
// extended-protocol routes while preserving authenticated actor identity and
// forced platform restrictions. Client-group resolution changes the key,
// subscription, and route that later HTTP phases consume.

// clientFallbackExecutor records execution input after the handler finishes group resolution.
type clientFallbackExecutor struct {
	// request holds the value from the latest Execute call. Tests inspect its
	// group and funding fields after the synchronous handler invocation has returned.
	request *textSession
	calls   int // execution invocation count
}

// clientFallbackFunding checks that funding admission receives the resolved target group.
type clientFallbackFunding struct {
	t     *testing.T // current test assertions
	calls int        // funding check count
	// subscription is the expected selected object. CheckKey compares its pointer
	// with the supplied subscription, including nil when the scenario uses balance funding.
	subscription *billing.UserSubscription
}

func (e *clientFallbackExecutor) capture(s *textSession) {
	e.request, e.calls = s, e.calls+1
}

// CheckKey verifies the target group and expected subscription before allowing admission.
// Tests supply a key with GroupID and expect group 20; the counter proves
// that the handler performs its final funding check after group resolution.
func (f *clientFallbackFunding) CheckKey(_ context.Context, key *apikey.APIKey, sub *billing.UserSubscription, _ string, _ bool) error {
	require.Equal(f.t, int64(20), *key.GroupID)
	require.Same(f.t, f.subscription, sub)
	f.calls++
	return nil
}

// TestClientGroupFallbackPrecedesPoliciesAndExecution checks HTTP adapter
// ordering with resolver, funding, and execution fixtures.
// Each entry must plan and execute against the target group and selected
// subscription, while the source key, authenticated actor, and forced-platform
// setting remain available with their asserted identities.
func TestClientGroupFallbackPrecedesPoliciesAndExecution(t *testing.T) {
	cases := []struct {
		name   string              // HTTP entry scenario
		source protocol.ProtocolID // inbound client protocol
	}{
		{"messages", protocol.ProtocolAnthropicMessages},
		{"responses", protocol.ProtocolOpenAIResponses},
		{"chat", protocol.ProtocolOpenAIChatCompletions},
		{"forced_messages", protocol.ProtocolAnthropicMessages},
		{"gemini", protocol.ProtocolGeminiGenerateContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, response := prefaceContext(`{"model":"client-model","messages":[{"role":"user","content":"hi"}],"input":"hi","contents":[]}`)
			targetID, sourceID := int64(20), int64(10)
			key := &apikey.APIKey{ID: 9, UserID: 42, User: &identity.User{ID: 42}, GroupID: &sourceID, Group: &routing.Group{ID: sourceID, Status: "active", ClaudeCodeOnly: true, AllowedProtocols: []protocol.ProtocolID{tc.source}, FallbackGroupID: &targetID}}
			target := apikey.CopyAPIKey(key)
			target.GroupID = &targetID
			target.Group = &routing.Group{ID: targetID, Status: "active", AllowedProtocols: []protocol.ProtocolID{tc.source}}
			sub := &billing.UserSubscription{ID: 77}
			c.Set(string(keyhttp.ContextKeyAPIKey), key)
			c.Set(gatewayhttp.ContextKeySubscription, &billing.UserSubscription{ID: 11})
			ctx := requeststate.WithClientProtocol(c.Request.Context(), tc.source)
			ctx = requeststate.WithGroup(ctx, key.Group)
			ctx = apikey.WithAccessSnapshot(ctx, apikey.AccessSnapshot{KeyID: key.ID, OwnerUserID: 42, PayerUserID: 42, ActorUserID: 43})
			ctx = apikey.WithRuntimeAPIKey(ctx, key)
			ctx = apikey.WithForcePlatform(ctx, "antigravity")
			c.Request = c.Request.WithContext(ctx)
			resolved, planned := false, false
			resolver := func(ctx context.Context, current *apikey.APIKey, source protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
				require.False(t, requeststate.IsClaudeCodeClient(ctx))
				require.Equal(t, tc.source, source)
				require.Equal(t, sourceID, *current.GroupID)
				resolved = true
				return target, sub, nil
			}
			planner := func(ctx context.Context, current *apikey.APIKey, model string) routing.RoutePlan {
				require.True(t, resolved)
				require.Equal(t, targetID, *current.GroupID)
				group, ok := requeststate.GroupFromContext(ctx)
				require.True(t, ok)
				require.Equal(t, targetID, group.ID)
				planned = true
				return routing.Plan(routing.PlanInput{Group: current.Group, ClientProtocol: tc.source, RequestedModel: model, GroupMapping: routing.GroupMappingResult{Mapped: true, MappedModel: "target-model"}})
			}
			funds := &clientFallbackFunding{t: t, subscription: sub}
			executor := &clientFallbackExecutor{}
			prompt := &prefaceBackend{}
			concurrency := prefaceConcurrency()
			openai := TextBindings{ClientGroupFallback: resolver, PlanRoute: planner, Funding: funds, ReplaceModel: openaiprotocol.ReplaceModelInBody, Resources: &gatewayhttp.OpenAIHTTPResources{Concurrency: concurrency}, Dependencies: gatewayhttp.OpenAIDependencies{Handler: true, Gateway: true, Keys: true, Funding: true, Concurrency: true}}
			handler := NewTextHandler(TextOptions{}, openai, prompt, AttemptBindings{})
			handler.run = executor.capture
			switch tc.name {
			case "messages":
				handler.Messages(c)
			case "responses":
				handler.Responses(c)
			case "chat":
				handler.ChatCompletions(c)
			case "forced_messages":
				handler.Messages(c)
			case "gemini":
				c.Params = gin.Params{{Key: "modelAction", Value: "/client-model:generateContent"}}

				handler.Gemini = GeminiServices{ValidateModel: func(string) bool { return true }, Lookup: func(context.Context, *int64, string) (int64, error) { return 0, nil }, Concurrency: concurrency}
				handler.GeminiV1BetaModels(c)
			}
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			require.True(t, resolved)
			require.True(t, planned)
			require.Equal(t, 1, executor.calls)
			require.Equal(t, targetID, *executor.request.apiKey.GroupID)
			require.Same(t, sub, executor.request.subscription)
			route, ok := requeststate.RoutePlanFromContext(executor.request.Context())
			require.True(t, ok)
			require.Equal(t, targetID, route.GroupID())
			require.Equal(t, 1, funds.calls)
			require.Equal(t, sourceID, *key.GroupID)
			platform, forced := apikey.ForcePlatformFromContext(c.Request.Context())
			require.True(t, forced)
			require.Equal(t, "antigravity", platform)
			access, ok := apikey.AccessSnapshotFromContext(c.Request.Context())
			require.True(t, ok)
			require.Equal(t, targetID, *access.KeyView().GroupID)
			require.Equal(t, int64(43), access.ActorUserID)
		})
	}
}

// TestClientGroupFallbackFailureKeepsOriginalRequestSnapshot supplies a funding
// denial from the group resolver before planning. Each entry must return
// forbidden, leave its source group in context, and avoid planning or executing a request.
func TestClientGroupFallbackFailureKeepsOriginalRequestSnapshot(t *testing.T) {
	for _, source := range []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions} {
		p, h, c, response, _ := newOpenAITextEntryProbe(t, `{"model":"client-model","messages":[],"input":"hi"}`)
		groupID, targetID := int64(10), int64(20)
		p.key.GroupID = &groupID
		p.key.Group = &routing.Group{ID: groupID, Status: "active", ClaudeCodeOnly: true, FallbackGroupID: &targetID}
		h.bindings.ClientGroupFallback = func(context.Context, *apikey.APIKey, protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
			return nil, nil, billing.ErrPreferredSubscriptionGroup
		}
		c.Request = c.Request.WithContext(requeststate.WithGroup(c.Request.Context(), p.key.Group))
		switch source {
		case protocol.ProtocolAnthropicMessages:
			h.Messages(c)
		case protocol.ProtocolOpenAIResponses:
			h.Responses(c)
		default:
			h.ChatCompletions(c)
		}
		require.Equal(t, http.StatusForbidden, response.Code)
		require.NotContains(t, p.events, "plan")
		require.Nil(t, p.call)
		group, _ := requeststate.GroupFromContext(c.Request.Context())
		require.Equal(t, groupID, group.ID)
	}
}

// TestClientGroupFallbackKeepsDetectedClaudeInOriginalGroup marks a Messages client
// as recognized Claude Code. Resolution must return the same key and skip
// the configured resolver because that client can use its existing restricted group.
func TestClientGroupFallbackKeepsDetectedClaudeInOriginalGroup(t *testing.T) {
	c, _ := prefaceContext("")
	key := &apikey.APIKey{Group: &routing.Group{ID: 10, ClaudeCodeOnly: true}}
	c.Request = c.Request.WithContext(requeststate.SetClaudeCodeClient(c.Request.Context(), true))
	backend := TextBindings{ClientGroupFallback: func(context.Context, *apikey.APIKey, protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
		t.Fatal("已识别 Claude Code 不应回退")
		return nil, nil, nil
	}}
	resolved, err := gatewayhttp.ResolveClientGroupForRequest(c, backend.ClientGroupFallback, key, protocol.ProtocolAnthropicMessages)
	require.NoError(t, err)
	require.Same(t, key, resolved)
}

// TestClientGroupFallbackRoutesDisallowedSurfaceToMatchingRestrictedTarget
// sends a Claude Code Desktop Messages request to a CLI-only group whose
// fallback points to a Desktop-only group. Ingress group resolution must
// invoke the fallback resolver and accept the restricted target group because
// its surface allowlist admits Desktop traffic.
func TestClientGroupFallbackRoutesDisallowedSurfaceToMatchingRestrictedTarget(t *testing.T) {
	sourceID, targetID := int64(10), int64(20)
	c, _ := prefaceContext("")
	c.Request = c.Request.WithContext(
		requeststate.SetClaudeCodeClientType(c.Request.Context(), protocol.ClaudeCodeClientDesktop),
	)

	key := &apikey.APIKey{
		ID:      77,
		GroupID: &sourceID,
		Group: &routing.Group{
			ID:                       sourceID,
			Status:                   routing.StatusActive,
			ClaudeCodeOnly:           true,
			ClaudeCodeAllowedClients: []protocol.ClaudeCodeClientType{protocol.ClaudeCodeClientCLI},
			FallbackGroupID:          &targetID,
			AllowedProtocols:         []protocol.ProtocolID{protocol.ProtocolAnthropicMessages},
		},
	}

	backend := TextBindings{
		ClientGroupFallback: func(_ context.Context, current *apikey.APIKey, source protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
			resolved := apikey.CopyAPIKey(current)
			resolved.GroupID = &targetID
			resolved.Group = &routing.Group{
				ID:                       targetID,
				Status:                   routing.StatusActive,
				ClaudeCodeOnly:           true,
				ClaudeCodeAllowedClients: []protocol.ClaudeCodeClientType{protocol.ClaudeCodeClientDesktop},
				AllowedProtocols:         []protocol.ProtocolID{source},
			}
			return resolved, nil, nil
		},
	}

	resolved, err := gatewayhttp.ResolveClientGroupForRequest(c, backend.ClientGroupFallback, key, protocol.ProtocolAnthropicMessages)
	require.NoError(t, err)
	require.NotNil(t, resolved)
	require.Equal(t, targetID, resolved.Group.ID)
}

// Standard and forced Messages routes pass the same explicit session to
// isolation and selection. The forced platform must survive admission.
func TestMessagesPlatformRestrictionPreservesSessionIdentity(t *testing.T) {
	const metadata = "c72554f2-1234-5678-abcd-123456789abc"
	for _, explicit := range []string{"", "explicit-1"} {
		var first *textSession
		for _, forced := range []bool{false, true} {
			c, rec := prefaceContext(`{"model":"client-model","messages":[{"role":"user","content":"hi"}],"metadata":{"user_id":"user_d61f76d0aabbccdd00112233445566778899aabbccddeeff0011223344556677_account__session_c72554f2-1234-5678-abcd-123456789abc"}}`)
			key := prefaceKey()
			key.GroupID = new(int64(20))
			key.Group = &routing.Group{ID: 20, Status: routing.StatusActive, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}}
			c.Set(string(keyhttp.ContextKeyAPIKey), key)
			c.Request.URL.Path = "/v1/messages"
			if explicit != "" {
				c.Request.Header.Set("session-id", explicit)
			}
			ctx := requeststate.WithGroup(c.Request.Context(), key.Group)
			ctx = requeststate.WithClientProtocol(ctx, protocol.ProtocolAnthropicMessages)
			if forced {
				c.Request.URL.Path = "/antigravity/v1/messages"
				ctx = apikey.WithForcePlatform(ctx, "antigravity")
				c.Set(string(keyhttp.ContextKeyForcePlatform), "antigravity")
			}
			c.Request = c.Request.WithContext(ctx)
			executor := &clientFallbackExecutor{}
			funds := &clientFallbackFunding{t: t}
			bindings := TextBindings{
				Funding: funds, Resources: &gatewayhttp.OpenAIHTTPResources{Concurrency: prefaceConcurrency()},
				Dependencies: gatewayhttp.OpenAIDependencies{Handler: true, Gateway: true, Keys: true, Funding: true, Concurrency: true},
				PlanRoute: func(_ context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
					return routing.Plan(routing.PlanInput{Group: key.Group, RequestedModel: model, ClientProtocol: protocol.ProtocolAnthropicMessages})
				},
			}
			handler := NewTextHandler(TextOptions{}, bindings, &prefaceBackend{}, AttemptBindings{})
			handler.run = executor.capture
			handler.Messages(c)
			require.Equal(t, 200, rec.Code, rec.Body.String())
			require.Equal(t, 1, executor.calls)
			require.Equal(t, 1, funds.calls)
			got := executor.request
			require.Equal(t, protocol.ProtocolAnthropicMessages, got.source)
			require.NotEmpty(t, got.sessionHash)
			if explicit == "" {
				require.Equal(t, metadata, requeststate.ExecutionHintsFromContext(got.Context()).SessionIsolationHash)
			} else {
				require.NotEmpty(t, requeststate.ExecutionHintsFromContext(got.Context()).SessionIsolationHash)
				require.NotEqual(t, metadata, requeststate.ExecutionHintsFromContext(got.Context()).SessionIsolationHash)
			}
			if !forced {
				first = got
				require.Empty(t, got.requestPlatform)
				continue
			}
			require.Equal(t, "antigravity", got.requestPlatform)
			require.Equal(t, first.sessionHash, got.sessionHash)
			require.Equal(t, first.promptCacheKey, got.promptCacheKey)
			require.Equal(t, requeststate.ExecutionHintsFromContext(first.Context()).SessionIsolationHash, requeststate.ExecutionHintsFromContext(got.Context()).SessionIsolationHash)
			require.Equal(t, requeststate.ExecutionHintsFromContext(first.Context()).SessionIsolationSource, requeststate.ExecutionHintsFromContext(got.Context()).SessionIsolationSource)
		}
	}
}
