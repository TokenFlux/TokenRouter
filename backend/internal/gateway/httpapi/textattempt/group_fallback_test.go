package textattempt

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	openaiwire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
)

// Group fallback replaces request routing after a recoverable prompt-size
// failure. The fixtures inspect the destination's mapping and sticky identity,
// the retained forced platform, and output/cancellation guards that prevent a
// second authorization path from starting after recovery is no longer
// available.

// TestGroupFallbackRebuildsPlanAndKeepsForcedPlatform switches from one group
// to an authorized mapped destination. It checks rebuilt input, destination
// sticky prefetch, retained forced platform, unchanged original key group, and
// a single resolution attempt.
func TestGroupFallbackRebuildsPlanAndKeepsForcedPlatform(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx := requeststate.WithClientProtocol(context.Background(), protocol.ProtocolAnthropicMessages)
	ctx = apikey.WithForcePlatform(ctx, "antigravity")
	ctx = requeststate.WithPrefetchedStickySession(ctx, 12, 1)
	c.Request = httptest.NewRequest(http.MethodPost, "/antigravity/v1/messages", nil).WithContext(ctx)
	targetID := int64(2)
	original := &apikey.APIKey{ID: 10, GroupID: new(int64(1)), Group: &routing.Group{ID: 1, FallbackGroupIDOnInvalidRequest: &targetID}}
	target := apikey.CopyAPIKey(original)
	target.GroupID = &targetID
	target.Group = &routing.Group{ID: 2, ReasoningEffortMappings: []routing.ReasoningEffortMapping{{From: "high", To: "low", Model: "target-model"}}, Status: routing.StatusActive, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}}
	resolveCount := 0
	runtime := New(Bindings{
		Forward: ForwardPorts{
			ReplaceModelInBody: openaiwire.ReplaceModelInBody,
		},
		Fallback: GroupFallbackPorts{
			Resolve: func(ctx context.Context, key *apikey.APIKey, id int64, source protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
				resolveCount++
				require.Same(t, original, key)
				require.Equal(t, targetID, id)
				require.Equal(t, protocol.ProtocolAnthropicMessages, source)
				return target, nil, nil
			},
			Plan: func(ctx context.Context, key *apikey.APIKey, requested string) routing.RoutePlan {
				require.Equal(t, "public-model", requested)
				return routing.Plan(routing.PlanInput{Group: key.Group, RequestedModel: requested, ClientProtocol: protocol.ProtocolAnthropicMessages, GroupMapping: routing.GroupMappingResult{MappedModel: "target-model", Mapped: true}})
			},
		},
		Sessions: SessionPorts{StickyProviderID: func(ctx context.Context, groupID *int64, _ string) int64 {
			require.Equal(t, targetID, *groupID)
			oldGroup, _ := requeststate.PrefetchedStickyGroupIDFromContext(ctx)
			require.Zero(t, oldGroup)
			return 23
		}},
	})
	started := false
	bridge := &textSession{bindings: runtime.bindings, c: c, apiKey: original, reqModel: "public-model", body: []byte(`{"model":"public-model","output_config":{"effort":"high"}}`), forwardBody: []byte(`{"model":"old-model","output_config":{"effort":"medium"}}`), streamStarted: &started}
	handled, retry := bridge.TryGroupFallback(&antigravity.PromptTooLongError{})
	require.True(t, handled)
	require.True(t, retry)
	require.Equal(t, "target-model", gjson.GetBytes(bridge.forwardBody, "model").String())
	require.Equal(t, "low", gjson.GetBytes(bridge.forwardBody, "output_config.effort").String())
	require.Equal(t, "low", requeststate.RoutingReasoningEffortFromContext(bridge.Context()))
	require.Equal(t, "high", *requeststate.RequestedReasoningEffortFromContext(bridge.Context()))
	require.Equal(t, int64(1), *original.GroupID)
	require.Same(t, target, bridge.apiKey)
	forced, _ := apikey.ForcePlatformFromContext(bridge.Context())
	require.Equal(t, "antigravity", forced)
	sticky, _ := requeststate.PrefetchedStickyProviderIDFromContext(bridge.Context())
	require.Equal(t, int64(23), sticky)
	handled, retry = bridge.TryGroupFallback(&antigravity.PromptTooLongError{})
	require.False(t, handled)
	require.False(t, retry)
	require.Equal(t, 1, resolveCount)
}

// TestGroupFallbackStopsAfterOutputOrCancellation supplies committed headers, a
// started stream, and a cancelled request. It checks each condition returns
// unhandled without requiring fallback authorization or planning callbacks.
func TestGroupFallbackStopsAfterOutputOrCancellation(t *testing.T) {
	for _, scenario := range []string{"output", "stream", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(ctx)
			started := scenario == "stream"
			if scenario == "output" {
				c.Writer.WriteHeaderNow()
			}
			if scenario == "cancelled" {
				cancel()
			}
			targetID := int64(2)
			bridge := &textSession{c: c, apiKey: &apikey.APIKey{Group: &routing.Group{ID: 1, FallbackGroupIDOnInvalidRequest: &targetID}}, streamStarted: &started}
			handled, retry := bridge.TryGroupFallback(&antigravity.PromptTooLongError{})
			require.False(t, handled)
			require.False(t, retry)
		})
	}
}

// TestGroupFallbackDeniesPersistent refuses a destination with stricter reasoning
// permission. The original key stays bound and no retry is scheduled or billed.
func TestGroupFallbackDeniesPersistent(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx := requeststate.WithClientProtocol(t.Context(), protocol.ProtocolOpenAIResponses)
	ctx = requeststate.WithResponsesFeatures(ctx, openaiwire.ResponsesFeatures{Persistent: true})
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", nil)
	targetID := int64(2)
	original := &apikey.APIKey{Group: &routing.Group{ID: 1, FallbackGroupIDOnInvalidRequest: &targetID}}
	target := &apikey.APIKey{GroupID: &targetID, Group: &routing.Group{
		ID: targetID, Status: routing.StatusActive, OpenAIPersistentDisabled: true,
		AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses},
	}}
	runtime := New(Bindings{Fallback: GroupFallbackPorts{
		Resolve: func(context.Context, *apikey.APIKey, int64, protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
			return target, nil, nil
		},
		Plan: func(context.Context, *apikey.APIKey, string) routing.RoutePlan {
			t.Fatal("denied fallback was planned")
			return routing.RoutePlan{}
		},
	}})
	bridge := &textSession{bindings: runtime.bindings, c: c, apiKey: original, streamStarted: new(false)}
	handled, retry := bridge.TryGroupFallback(&antigravity.PromptTooLongError{})
	require.True(t, handled)
	require.False(t, retry)
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Same(t, original, bridge.apiKey)
}

// A resolver may replace group and funding, never the authenticated key.
func TestFallbackRejectsForeignKey(t *testing.T) {
	b, original, response := newFallbackMessageBridge(t, Bindings{Fallback: GroupFallbackPorts{
		Resolve: func(_ context.Context, key *apikey.APIKey, id int64, _ protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
			next := authorizedMessageFallback(key, id)
			next.ID++
			return next, nil, nil
		},
	}})
	handled, retry := b.TryGroupFallback(&antigravity.PromptTooLongError{StatusCode: 400})
	require.True(t, handled)
	require.False(t, retry)
	require.Equal(t, http.StatusForbidden, response.Code)
	require.Equal(t, original.ID, b.apiKey.ID)
	require.Equal(t, *original.GroupID, *b.apiKey.GroupID)
}

// Rebuilding the destination must preserve the owner of an HTTP continuation.
func TestFallbackDoesNotMoveContinuation(t *testing.T) {
	b, _, _ := newFallbackMessageBridge(t, Bindings{Fallback: GroupFallbackPorts{
		Resolve: func(context.Context, *apikey.APIKey, int64, protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
			t.Fatal("provider-bound response cannot be replayed under another group")
			return nil, nil, nil
		},
	}})
	b.source = protocol.ProtocolOpenAIResponses
	b.previousResponseID = "resp_private"
	handled, retry := b.TryGroupFallback(&antigravity.PromptTooLongError{})
	require.False(t, handled)
	require.False(t, retry)
}
