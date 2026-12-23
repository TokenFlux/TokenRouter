package exchange

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// ctxCheckingResponseCache stores session provider and owner bindings in a
// synchronized map while rejecting writes and reads whose context is canceled.
type ctxCheckingResponseCache struct {
	comboCacheAndStore // base no-op GatewayCache methods
	// mu serializes concurrent access to values across writer and reader state
	// stores sharing this fixture cache during continuation tests.
	mu     sync.Mutex       // map access mutex
	values map[string]int64 // stored provider/owner IDs by cache key
}

// TestOpenAIGatewayService_BindHTTPResponseProvider stores one response
// provider and HTTP owner in the fixture state store. It checks affinity,
// same-user access across keys, different-user denial and denial of an unknown
// response.
func TestOpenAIGatewayService_BindHTTPResponseProvider(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	groupID := int64(4201)
	c.Set("api_key", &apikey.APIKey{ID: 501, GroupID: &groupID})
	gatewayhttp.SetHTTPResponseOwner(c, 601, 501)

	svc := newResponsesFixture(responsesFixtureInputs{})
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, ID: 37001, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}
	svc.Output.BindResponseProvider(context.Background(), c, provider, "resp_http_001")

	got, err := svc.Lineage.Store.GetResponseProvider(context.Background(), groupID, "resp_http_001")
	require.NoError(t, err)
	require.Equal(t, provider.Record.ID, got)

	owned, err := session.ValidateHTTPResponseOwner(context.Background(), func() session.HTTPResponseOwnerReader { return svc.Lineage.Store }, groupID, "resp_http_001", 601, 501)
	require.NoError(t, err)
	require.True(t, owned)

	owned, err = session.ValidateHTTPResponseOwner(context.Background(), func() session.HTTPResponseOwnerReader { return svc.Lineage.Store }, groupID, "resp_http_001", 601, 502)
	require.NoError(t, err)
	require.True(t, owned, "API keys owned by the same downstream user remain interoperable")

	owned, err = session.ValidateHTTPResponseOwner(context.Background(), func() session.HTTPResponseOwnerReader { return svc.Lineage.Store }, groupID, "resp_http_001", 602, 501)
	require.NoError(t, err)
	require.False(t, owned)

	owned, err = session.ValidateHTTPResponseOwner(context.Background(), func() session.HTTPResponseOwnerReader { return svc.Lineage.Store }, groupID, "resp_unknown", 601, 501)
	require.NoError(t, err)
	require.False(t, owned)
}

// GetSessionProviderID reads the stored value when ctx remains active.
func (c *ctxCheckingResponseCache) GetSessionProviderID(ctx context.Context, groupID int64, key string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if v, ok := c.values[key]; ok && groupID >= 0 {
		return v, nil
	}
	return 0, nil
}

// SetSessionProviderID writes providerID when ctx remains active and returns
// ctx.Err() when the caller's request context has already been canceled.
func (c *ctxCheckingResponseCache) SetSessionProviderID(ctx context.Context, _ int64, key string, providerID int64, _ time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values[key] = providerID
	return nil
}

// TestOpenAIGatewayService_BindHTTPResponseProvider_CanceledContextStillPersists
// reproduces a client disconnect canceling the request context before response
// metadata persistence runs. Shared cache writes still persist both provider
// affinity and HTTP owner records for cross-instance continuation lookups.
func TestOpenAIGatewayService_BindHTTPResponseProvider_CanceledContextStillPersists(t *testing.T) {
	sharedCache := &ctxCheckingResponseCache{values: make(map[string]int64)}
	readerStore := session.NewOpenAIWSStateStore(sharedCache)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	groupID := int64(4202)
	c.Set("api_key", &apikey.APIKey{ID: 511, GroupID: &groupID})
	gatewayhttp.SetHTTPResponseOwner(c, 611, 511)

	svc := newResponsesFixture(responsesFixtureInputs{cache: sharedCache})
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           37002,
			Platform:     capability.PlatformOpenAI,
			Type:         capability.ProviderTypeAPIKey,
		},
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	svc.Output.BindResponseProvider(canceledCtx, c, provider, "resp_http_canceled_001")

	gotProvider, err := readerStore.GetResponseProvider(context.Background(), groupID, "resp_http_canceled_001")
	require.NoError(t, err)
	require.Equal(t, provider.Record.ID, gotProvider)

	owned, err := session.ValidateHTTPResponseOwner(
		context.Background(),
		func() session.HTTPResponseOwnerReader { return readerStore },
		groupID,
		"resp_http_canceled_001",
		611,
		511,
	)
	require.NoError(t, err)
	require.True(t, owned)
}
