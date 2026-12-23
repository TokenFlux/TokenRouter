package exchange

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
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// TestRouteGuardClientFallbackCoversNonMessageProtocols resolves a restricted group
// at shared route guards across media, WS, and auxiliary entries.
// Each allowed case must invoke the resolver and expose the target effective key
// after the guard returns successfully.
func TestRouteGuardClientFallbackCoversNonMessageProtocols(t *testing.T) {
	for _, spec := range []struct {
		method, path string // method: request verb; path: guarded endpoint
	}{
		{"POST", "/v1/web_search"}, {"POST", "/v1/x_search"}, {"POST", "/v1/images/generations"}, {"POST", "/v1/videos"}, {"POST", "/v1/tts"}, {"GET", "/v1/realtime"}, {"GET", "/v1/responses"}, {"POST", "/v1/systemone"}, {"POST", "/v1/embeddings"}, {"POST", "/v1/alpha/search"}, {"POST", "/v1/responses/input_tokens"},
	} {
		t.Run(spec.method+spec.path, func(t *testing.T) {
			source := gatewayhttp.ExtendedRouteProtocol(spec.method, spec.path)
			if spec.path == "/v1/responses/input_tokens" {
				source = protocol.ProtocolOpenAIResponses
			}
			require.NotEmpty(t, source)
			c, response := prefaceContext("")
			c.Request.Method = spec.method
			c.Request.URL.Path = spec.path
			id, targetID := int64(10), int64(20)
			key := &apikey.APIKey{GroupID: &id, Group: &routing.Group{ID: id, Status: "active", ClaudeCodeOnly: true, FallbackGroupID: &targetID, AllowedProtocols: []protocol.ProtocolID{source}}}
			c.Set(string(keyhttp.ContextKeyAPIKey), key)
			resolved := false
			guards := gatewayhttp.NewRouteGuards(gatewayhttp.RouteMiddleware{
				Access: func(*gin.Context) gatewayhttp.RouteAccess {
					return gatewayhttp.RouteAccess{HasGroup: true, AllowedProtocols: []protocol.ProtocolID{source}}
				}, InstallClientProtocol: func(*gin.Context, protocol.ProtocolID) {}, ObserveBusinessLimit: func(*gin.Context, string) {},
				ClientGroupFallback: func(_ context.Context, key *apikey.APIKey, actual protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
					require.Equal(t, source, actual)
					resolved = true
					out := apikey.CopyAPIKey(key)
					out.GroupID = &targetID
					out.Group = &routing.Group{ID: targetID, Status: "active", AllowedProtocols: []protocol.ProtocolID{source}}
					return out, nil, nil
				},
			})
			if spec.path == "/v1/responses/input_tokens" {
				require.True(t, guards.EnforceGroupClientProtocol(c, source, gatewayhttp.GroupClientProtocolErrorOpenAI))
			} else {
				guards.RequireExtendedProtocol(c)
			}
			require.True(t, resolved)
			require.Equal(t, 200, response.Code)
			effective, ok := gatewayhttp.EffectiveAPIKey(c)
			require.True(t, ok)
			require.Equal(t, targetID, *effective.GroupID)
		})
	}
}

// TestRouteGuardClientFallbackRejectsBeforeHandler makes target authorization fail
// at an image route guard. The guard must return false and abort with forbidden,
// while its existing API-key view remains installed after the rejection.
func TestRouteGuardClientFallbackRejectsBeforeHandler(t *testing.T) {
	c, response := prefaceContext("")
	c.Request.Method, c.Request.URL.Path = "POST", "/v1/images/generations"
	source := protocol.ProtocolImagesGenerations
	key := &apikey.APIKey{Group: &routing.Group{ID: 10, ClaudeCodeOnly: true}}
	c.Set(string(keyhttp.ContextKeyAPIKey), key)
	guards := gatewayhttp.NewRouteGuards(gatewayhttp.RouteMiddleware{
		Access: func(*gin.Context) gatewayhttp.RouteAccess {
			return gatewayhttp.RouteAccess{HasGroup: true, AllowedProtocols: []protocol.ProtocolID{source}}
		}, InstallClientProtocol: func(*gin.Context, protocol.ProtocolID) {},
		ClientGroupFallback: func(context.Context, *apikey.APIKey, protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
			return nil, nil, apikey.ErrGroupNotAllowed
		},
	})
	require.False(t, guards.EnforceGroupClientProtocol(c, source, gatewayhttp.GroupClientProtocolErrorOpenAI))
	require.True(t, c.IsAborted())
	require.Equal(t, http.StatusForbidden, response.Code)
	effective, _ := keyhttp.GetAPIKeyFromContext(c)
	require.Same(t, key, effective)
}
