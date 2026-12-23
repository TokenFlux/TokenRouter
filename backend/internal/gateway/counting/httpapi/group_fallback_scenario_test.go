package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

type clientFallbackFunding struct {
	t     *testing.T // current test assertions
	calls int        // funding check count
	// subscription is the expected selected object. CheckKey compares its pointer
	// with the supplied subscription, including nil when the scenario uses balance funding.
	subscription *billing.UserSubscription
}

// group_fallback_scenario_test.go checks count_tokens.go and count_tokens_ports.go.

// TestCountTokensResolvesClientGroupBeforeFundingAndPlanning substitutes a target
// group for an unrecognized Messages client at token counting. Funding and the
// final route must use the target, while the supplied source key stays unchanged.
func TestCountTokensResolvesClientGroupBeforeFundingAndPlanning(t *testing.T) {
	sourceID, targetID := int64(10), int64(20)
	source := &apikey.APIKey{ID: 7, GroupID: &sourceID, Group: &routing.Group{ID: sourceID, Status: "active", ClaudeCodeOnly: true, FallbackGroupID: &targetID}}
	fixture := &countHTTPContract{t: t, group: targetID}
	funds := &clientFallbackFunding{t: t}
	ports := CountHTTPPorts{
		Executor: fixture, Funding: funds,
		ClientGroupFallback: func(ctx context.Context, key *apikey.APIKey, p protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
			require.False(t, requeststate.IsClaudeCodeClient(ctx))
			require.Equal(t, protocol.ProtocolAnthropicMessages, p)
			resolved := apikey.CopyAPIKey(key)
			resolved.GroupID = &targetID
			resolved.Group = &routing.Group{ID: targetID, Status: "active", AllowedProtocols: []protocol.ProtocolID{p}}
			return resolved, nil, nil
		},
	}
	c, response := prefaceContext(`{"model":"client-model","messages":[{"role":"user","content":"hello"}]}`)
	c.Set(string(keyhttp.ContextKeyAPIKey), source)
	NewCountTokensHandler(1024, 2, ports, fixture).CountTokens(c)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, 1, funds.calls)
	require.Equal(t, 2, fixture.attempts)
	plan, ok := requeststate.RoutePlanFromContext(c.Request.Context())
	require.True(t, ok)
	require.Equal(t, targetID, plan.GroupID())
	require.Equal(t, sourceID, *source.GroupID)
}

func (f *clientFallbackFunding) CheckKey(_ context.Context, key *apikey.APIKey, sub *billing.UserSubscription, _ string, _ bool) error {
	require.Equal(f.t, int64(20), *key.GroupID)
	require.Same(f.t, f.subscription, sub)
	f.calls++
	return nil
}
