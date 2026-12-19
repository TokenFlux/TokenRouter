package selection

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/clientmeta"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	schedulercore "github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// guardianAffinityTestContext constructs an HTTP request carrying guardian and
// parent-thread metadata for affinity tests. The HTTP adapter parses the
// headers into request context so selection receives the same validated hashes
// as production.
func guardianAffinityTestContext(t *testing.T, model, subagent, parentHeader, metadata string) context.Context {
	t.Helper()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	c.Request.Header.Set(clientmeta.OpenAISubagentHeader, subagent)
	if parentHeader != "" {
		c.Request.Header.Set(clientmeta.CodexParentThreadIDHeader, parentHeader)
	}
	if metadata != "" {
		c.Request.Header.Set(clientmeta.CodexTurnMetadataHeader, metadata)
	}
	return gatewayhttp.WithOpenAIGuardianParentAffinity(context.Background(), c, nil, model)
}

// TestOpenAIProviderSchedulerGuardianAffinitySelectsParent binds a parent
// session before dispatching a guardian review request. Selection uses the
// parent's provider, and a later child binding attempt leaves the parent
// affinity intact.
func TestOpenAIProviderSchedulerGuardianAffinitySelectsParent(t *testing.T) {
	parentID := "22222222-2222-4222-8222-222222222222"
	parentHash := schedulercore.DeriveSessionHash(parentID)
	groupID := int64(102001)
	providers := []gatewayprovider.ExecutionProvider{
		{Record: providercore.Record{LoadLocation: time.LoadLocation, ID: 39001, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth, Status: billing.StatusActive, Schedulable: true, Concurrency: 1, Priority: 10, GroupIDs: []int64{groupID}, Credentials: map[string]any{"model_whitelist": []string{"*"}, "access_token": "parent", "plan_type": "team"}}},
		{Record: providercore.Record{LoadLocation: time.LoadLocation, ID: 39002, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth, Status: billing.StatusActive, Schedulable: true, Concurrency: 1, Priority: 0, GroupIDs: []int64{groupID}, Credentials: map[string]any{"model_whitelist": []string{"*"}, "access_token": "fallback", "plan_type": "team"}}},
	}
	cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + parentHash: 39001}, deletedSessions: map[string]int{}}
	svc := newCompatibleSelectionForTest(CompatibleDependencies{
		Reads: Reads{Providers: schedulerGroupAwareOpenAIProviderRepo{schedulerTestOpenAIProviderRepo{providers: providers}}},
		Shared: Shared{
			Cache: cache,
			Concurrency: schedulercore.NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{39001: true, 39002: true}}, schedulercore.Diagnostics{
				Logf:  logging.LegacyPrintf,
				Event: logging.Event,
			}),
		},
	}, newSchedulerTestOpenAIWSV2Config())

	ctx := guardianAffinityTestContext(t, clientmeta.CodexAutoReviewModel, "guardian", parentID, "")
	ctx = withAdvancedSchedulerTestGroup(ctx, groupID)
	ctx = requeststate.WithPrefetchedStickySession(ctx, 39002, groupID)

	selection, decision, err := svc.SelectProviderWithScheduler(ctx, &groupID, "", "child-session", clientmeta.CodexAutoReviewModel, nil, egress.OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, int64(39001), selection.Provider.Record.ID)
	require.Equal(t, schedulercore.OpenAIProviderScheduleLayerGuardianParent, decision.Layer)
	require.Zero(t, cache.deletedSessions["openai:"+parentHash])
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}

	// The child carries a preserve-parent hint from validated guardian metadata.
	// Calling the ordinary bind API with the parent hash must respect that hint.
	require.NoError(t, svc.BindStickySession(ctx, &groupID, parentHash, 39002))
	require.Equal(t, int64(39001), cache.sessionBindings["openai:"+parentHash])
}

func TestStickyBindingUsesSingleKey(t *testing.T) {
	for _, hash := range []string{"abcd", schedulercore.GeminiSessionKey("abcd")} {
		cache := &stickyCacheFixture{sessionBindings: map[string]int64{}}
		svc := NewCompatible(CompatibleDependencies{Shared: Shared{Cache: cache}}, DefaultOptions())
		group := int64(22)
		ctx := t.Context()
		require.NoError(t, svc.setStickySessionProviderID(ctx, &group, hash, 9, time.Hour))
		expected := "openai:abcd"
		if hash != "abcd" {
			expected = "gemini:abcd"
		}
		require.Equal(t, map[string]int64{expected: 9}, cache.sessionBindings)
		id, err := svc.getStickySessionProviderID(ctx, &group, hash)
		require.NoError(t, err)
		require.Equal(t, int64(9), id)
		require.NoError(t, svc.refreshStickySessionTTL(ctx, &group, hash, time.Hour))
		require.NoError(t, svc.deleteStickySessionProviderID(ctx, &group, hash))
		require.Empty(t, cache.sessionBindings)
	}
}
