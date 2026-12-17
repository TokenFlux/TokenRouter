package textattempt

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
)

// Group fallback must preserve admitted caller and platform restrictions while
// replacing only authorized target-group funding and routing state. These
// fixtures start with an old sticky provider and explicit metadata isolation,
// then verify target-group lookup, context snapshots and effective HTTP Key
// pointers after a prompt-too-long response.
//
// Replay is rejected after cancellation, output, prior fallback or invalid
// authorization, and an absent resolver presents the mapped original error.
// A provider switch before fallback belongs to the original group. The
// destination retains the request switch budget and session lookup. A failed
// new-group sticky lookup must leave old hints cleared rather than restore the
// prior provider association.

// newFallbackMessageBridge opens and begins a Messages fixture with old-group
// sticky state and explicit isolation metadata. It installs session tracking
// and default route planning when absent; callers supply fallback policy
// callbacks and keep the returned bridge serial.
func newFallbackMessageBridge(t *testing.T, bindings Bindings) (*textSession, *apikey.APIKey, *httptest.ResponseRecorder) {
	t.Helper()
	targetID, groupID := int64(20), int64(10)
	key := &apikey.APIKey{ID: 30, UserID: 40, GroupID: &groupID, User: &identity.User{ID: 40}, Group: &routing.Group{ID: groupID, Status: "active", AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}, FallbackGroupIDOnInvalidRequest: &targetID}}
	ctx := requeststate.WithGroup(context.Background(), key.Group)
	ctx = requeststate.WithSessionIsolation(ctx, session.SessionIsolationSourceGateway, "c72554f2-1234-5678-abcd-123456789abc")
	ctx = requeststate.WithClientProtocol(ctx, protocol.ProtocolAnthropicMessages)
	ctx = apikey.WithForcePlatform(ctx, "antigravity")
	// Start with an old-group binding so successful fallback must explicitly
	// clear it before target-group cache lookup can install any replacement hint.
	ctx = requeststate.WithPrefetchedStickySession(ctx, 100, groupID)
	ctx = apikey.WithAccessSnapshot(ctx, apikey.AccessSnapshot{KeyID: key.ID, OwnerUserID: key.UserID, ActorUserID: 50, PayerUserID: key.User.ID})
	ctx = apikey.WithRuntimeAPIKey(ctx, key)
	ctx = apikey.WithFastModePolicy(ctx, "off")
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/antigravity/v1/messages", nil)
	started := false
	bindings.Sessions.New = func() *scheduler.SessionAttempts { return scheduler.NewSessionAttempts(nil, scheduler.Diagnostics{}) }
	bindings.Selection.SingleProviderGroup = func(context.Context, *int64) bool {
		return false
	}
	if bindings.Fallback.Plan == nil {
		bindings.Fallback.Plan = func(_ context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
			return routing.Plan(routing.PlanInput{Group: key.Group, RequestedModel: model, ClientProtocol: protocol.ProtocolAnthropicMessages, GroupMapping: routing.GroupMappingResult{Mapped: true, MappedModel: "target-model"}})
		}
	}
	sink := &gatewayhttp.TextOutput{ResponseSink: gatewayhttp.ResponseSink{Writer: c.Writer}, HTTP: c, Log: zap.NewNop(), StreamStarted: &started}
	ports, err := New(bindings).Open(ctx, execution.Request{
		Body: []byte(`{"model":"client-model","messages":[{"role":"user","content":"test"}],"output_config":{"effort":"high"}}`), Model: "client-model", SessionHash: "sticky-hash", UserID: 40, Funding: execution.FundingState{Key: key},
		Text: execution.TextState{Protocol: protocol.ProtocolAnthropicMessages},
	}, sink)
	require.NoError(t, err)
	bridge, ok := ports.(*textSession)
	require.True(t, ok)
	bridge.provider = gatewaycapture.NewExecutionProvider(&provider.Record{ID: 100, Platform: "antigravity", Type: "oauth"})
	return bridge, key, recorder
}

// authorizedMessageFallback returns a Key copy bound to an active target group
// permitting Messages. It replaces Group and GroupID while retaining the
// copied caller/funding identity; callers use it as the resolver’s authorized
// fixture result.
func authorizedMessageFallback(key *apikey.APIKey, id int64) *apikey.APIKey {
	resolved := apikey.CopyAPIKey(key)
	resolved.GroupID = &id
	resolved.Group = &routing.Group{ID: id, MaxReasoningEffort: "low", Status: "active", AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}}
	return resolved
}

// TestMessageGroupFallbackPreservesBoundaryAndRefreshesSnapshots authorizes a
// new group with subscription and sticky binding. Fallback must retain
// caller, platform, and isolation policy, replace effective funding/routing
// views consistently and leave the original Key’s group unchanged.
func TestMessageGroupFallbackPreservesBoundaryAndRefreshesSnapshots(t *testing.T) {
	resolveCalls, stickyCalls := 0, 0
	sub := &billing.UserSubscription{ID: 90}
	bridge, original, _ := newFallbackMessageBridge(t, Bindings{
		Fallback: GroupFallbackPorts{Resolve: func(ctx context.Context, key *apikey.APIKey, id int64, source protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
			resolveCalls++
			require.Equal(t, int64(10), *key.GroupID)
			require.Equal(t, protocol.ProtocolAnthropicMessages, source)
			platform, forced := apikey.ForcePlatformFromContext(ctx)
			require.True(t, forced)
			require.Equal(t, "antigravity", platform)
			hints := requeststate.ExecutionHintsFromContext(ctx)
			require.Equal(t, session.SessionIsolationSourceGateway, hints.SessionIsolationSource)
			require.Equal(t, "c72554f2-1234-5678-abcd-123456789abc", hints.SessionIsolationHash)
			return authorizedMessageFallback(key, id), sub, nil
		}},
		Sessions: SessionPorts{StickyProviderID: func(ctx context.Context, groupID *int64, hash string) int64 {
			stickyCalls++
			require.Equal(t, int64(20), *groupID)
			require.Equal(t, "sticky-hash", hash)
			require.Zero(t, requeststate.ExecutionHintsFromContext(ctx).PrefetchedStickyProviderID.Value)
			return 200
		}},
	})
	require.True(t, replayInGroup(bridge, &antigravity.PromptTooLongError{StatusCode: 400}, false))
	require.Equal(t, 1, resolveCalls)
	require.Equal(t, 1, stickyCalls)
	require.Equal(t, int64(10), *original.GroupID)
	require.Equal(t, int64(20), *bridge.apiKey.GroupID)
	require.Same(t, sub, bridge.subscription)
	current, ok := gatewayhttp.SubscriptionFromContext(bridge.c)
	require.True(t, ok)
	require.Same(t, sub, current)
	funds, ok := gatewayhttp.GetAPIKeyBillingContext(bridge.c)
	require.True(t, ok)
	require.Same(t, sub, funds.Subscription)
	require.Contains(t, string(bridge.forwardBody), `"effort":"low"`)
	require.Equal(t, "low", requeststate.RoutingReasoningEffortFromContext(bridge.Context()))
	platform, forced := apikey.ForcePlatformFromContext(bridge.Context())
	require.True(t, forced)
	require.Equal(t, "antigravity", platform)
	require.Equal(t, "sticky-hash", bridge.sessionHash)
	require.Equal(t, int64(200), requeststate.ExecutionHintsFromContext(bridge.Context()).PrefetchedStickyProviderID.Value)
	hints := requeststate.ExecutionHintsFromContext(bridge.Context())
	require.Equal(t, int64(20), hints.PrefetchedStickyGroupID.Value)
	require.Equal(t, int64(200), hints.PrefetchedStickyProviderID.Value)
	plan, ok := requeststate.RoutePlanFromContext(bridge.Context())
	require.True(t, ok)
	require.Equal(t, int64(20), plan.GroupID())
	require.Equal(t, "target-model", bridge.groupMapping.MappedModel)
	access, ok := apikey.AccessSnapshotFromContext(bridge.Context())
	require.True(t, ok)
	require.Equal(t, int64(20), *access.KeyView().GroupID)
	require.Equal(t, int64(40), access.OwnerUserID)
	require.Equal(t, int64(50), access.ActorUserID)
	require.Equal(t, "off", access.FastModePolicy())
	effective, _ := bridge.c.Get("gateway_effective_key")
	authKey, _ := bridge.c.Get(string(keyhttp.ContextKeyAPIKey))
	require.Same(t, bridge.apiKey, effective)
	require.Same(t, bridge.apiKey, authKey)
}

// TestMessageGroupFallbackStopsBeforeReplay varies cancellation, output,
// stream state, prior use, invalid target and unrelated failures. Each case
// must reject replay before resolver invocation and retain the admitted group.
func TestMessageGroupFallbackStopsBeforeReplay(t *testing.T) {
	for _, name := range []string{"cancelled", "written", "stream_started", "already_used", "self_target", "missing_target", "unrelated_error"} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			bridge, _, _ := newFallbackMessageBridge(t, Bindings{Fallback: GroupFallbackPorts{Resolve: func(context.Context, *apikey.APIKey, int64, protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
				calls++
				return nil, nil, nil
			}}})
			var cause error = &antigravity.PromptTooLongError{StatusCode: 400}
			switch name {
			case "cancelled":
				ctx, cancel := context.WithCancel(bridge.Context())
				cancel()
				bridge.c.Request = bridge.c.Request.WithContext(ctx)
			case "written":
				_, _ = bridge.c.Writer.Write([]byte("partial"))
			case "stream_started":
				*bridge.streamStarted = true
			case "self_target":
				bridge.apiKey.Group.FallbackGroupIDOnInvalidRequest = bridge.apiKey.GroupID
			case "missing_target":
				bridge.apiKey.Group.FallbackGroupIDOnInvalidRequest = nil
			case "unrelated_error":
				cause = errors.New("other")
			}
			require.False(t, replayInGroup(bridge, cause, name == "already_used"))
			require.Zero(t, calls)
			require.Equal(t, int64(10), *bridge.apiKey.GroupID)
		})
	}
}

// TestMessageGroupFallbackRejectsAuthorizationAndFundingErrors returns group,
// subscription, isolation and RPM failures from target resolution. Fallback
// must present their mapped status/message and applicable retry guidance while
// retaining original group funding.
func TestMessageGroupFallbackRejectsAuthorizationAndFundingErrors(t *testing.T) {
	for _, denied := range []error{apikey.ErrGroupNotAllowed, billing.ErrPreferredSubscriptionGroup, session.ErrSessionIsolationConflict, scheduler.ErrGroupRPMExceeded} {
		t.Run(denied.Error(), func(t *testing.T) {
			bridge, _, recorder := newFallbackMessageBridge(t, Bindings{Fallback: GroupFallbackPorts{Resolve: func(context.Context, *apikey.APIKey, int64, protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
				return nil, nil, denied
			}}})
			require.False(t, replayInGroup(bridge, &antigravity.PromptTooLongError{StatusCode: 400}, false))
			status, _, message, _ := gatewayhttp.BillingErrorDetails(denied)
			require.Equal(t, status, recorder.Code)
			require.Contains(t, recorder.Body.String(), message)
			require.Equal(t, int64(10), *bridge.apiKey.GroupID)
			if errors.Is(denied, scheduler.ErrGroupRPMExceeded) {
				require.NotEmpty(t, recorder.Header().Get("Retry-After"))
			}
		})
	}
}

// TestMessageGroupFallbackRequiresAuthorizedResolverAndTargetProtocol first
// omits the resolver, then returns a target permitting only Responses. The
// mapped error or HTTP 403 must end replay without replacing the original
// Messages group.
func TestMessageGroupFallbackRequiresAuthorizedResolverAndTargetProtocol(t *testing.T) {
	mapped := 0
	bridge, _, _ := newFallbackMessageBridge(t, Bindings{Forward: ForwardPorts{WriteMappedClaudeError: func(*gin.Context, *gatewaycapture.ExecutionProvider, int, string, []byte) error {
		mapped++
		return nil
	}}})
	require.False(t, replayInGroup(bridge, &antigravity.PromptTooLongError{StatusCode: 400}, false))
	require.Equal(t, 1, mapped)
	bridge, _, recorder := newFallbackMessageBridge(t, Bindings{Fallback: GroupFallbackPorts{Resolve: func(_ context.Context, key *apikey.APIKey, id int64, _ protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
		resolved := authorizedMessageFallback(key, id)
		resolved.Group.AllowedProtocols = []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}
		return resolved, nil, nil
	}}})
	require.False(t, replayInGroup(bridge, &antigravity.PromptTooLongError{StatusCode: 400}, false))
	require.Equal(t, http.StatusForbidden, recorder.Code)
	require.Equal(t, int64(10), *bridge.apiKey.GroupID)
}

// TestMessageGroupFallbackPreservesSwitchCount retries a switched provider's
// prompt in a new group. The new attempt must succeed without carrying the
// original group's switch count into its request context.
func TestMessageGroupFallbackPreservesSwitchCount(t *testing.T) {
	forwards := 0
	bridge, _, _ := newFallbackMessageBridge(t, Bindings{
		Fallback: GroupFallbackPorts{Resolve: func(_ context.Context, key *apikey.APIKey, id int64, _ protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
			return authorizedMessageFallback(key, id), nil, nil
		}},
		Forward: ForwardPorts{
			Exchange: func(ctx context.Context, _ *gin.Context, _ *gatewaycapture.ExecutionProvider, _ gatewayhttp.TextExchange) (*forwardcore.OpenAIResult, error) {
				forwards++
				switches, present := requeststate.ProviderSwitchCountFromContext(ctx)
				if forwards == 1 {
					require.True(t, present)
					require.Equal(t, 1, switches)
					return nil, &antigravity.PromptTooLongError{StatusCode: 400}
				}
				require.True(t, present)
				require.Equal(t, 1, switches)
				return &forwardcore.OpenAIResult{Model: "target-model"}, nil
			},
		},
	})
	bridge.provider = gatewaycapture.NewExecutionProvider(&provider.Record{ID: 100, Platform: "antigravity", Type: "oauth"})
	bridge.switchCount = 1
	first := bridge.Forward()
	require.Error(t, first.Err)
	require.True(t, replayInGroup(bridge, first.Err, false))
	second := bridge.Forward()
	require.NoError(t, second.Err)
	require.Equal(t, 2, forwards)
}

// TestMessageGroupFallbackClearsStickyWhenTargetHasNoBinding fails sticky
// lookup after successful target authorization. Fallback must still succeed
// while clearing the bound provider ID and prefetch hints instead of retaining
// the old group’s association.
func TestMessageGroupFallbackClearsStickyWhenTargetHasNoBinding(t *testing.T) {
	bridge, _, _ := newFallbackMessageBridge(t, Bindings{
		Fallback: GroupFallbackPorts{Resolve: func(_ context.Context, key *apikey.APIKey, id int64, _ protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
			return authorizedMessageFallback(key, id), nil, nil
		}},
		Sessions: SessionPorts{StickyProviderID: func(context.Context, *int64, string) int64 {
			return 0
		}},
	})
	require.True(t, replayInGroup(bridge, &antigravity.PromptTooLongError{StatusCode: 400}, false))
	require.Zero(t, requeststate.ExecutionHintsFromContext(bridge.Context()).PrefetchedStickyProviderID.Value)
	require.Zero(t, requeststate.ExecutionHintsFromContext(bridge.Context()).PrefetchedStickyProviderID.Value)
}

func replayInGroup(b *textSession, cause error, used bool) bool {
	b.groupFallbackUsed = used
	_, retry := b.TryGroupFallback(cause)
	return retry
}
