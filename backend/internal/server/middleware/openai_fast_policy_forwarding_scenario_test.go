package middleware

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/apikey/testkit"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/clientmeta"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/credentials"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	gatewaytransport "github.com/TokenFlux/TokenRouter/internal/gateway/provider/transport"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	settingscore "github.com/TokenFlux/TokenRouter/internal/settings"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// Group-scoped Fast policy needs the authenticated key's hydrated group to
// reach outbound request preparation. The scenario crosses
// gateway/httpapi/authorization.go, gateway/httpapi/openai_responses_execution.go,
// and gateway/provider/execution_fast_policy.go, then inspects two captured
// upstream JSON bodies for the allowed group's tier and the force-off group's
// stripped request.

// openAIFastPolicyForwardingAPIKeyRepo serves exact credential lookup and
// accepts diagnostic touches for the forwarding scenario.
type openAIFastPolicyForwardingAPIKeyRepo struct {
	// APIKeyRepository supplies the remaining method shape. This fixture leaves it
	// nil, so calling an operation not overridden here panics through that
	// embedded interface.
	apikey.APIKeyRepository
	// apiKeys retains credential-indexed fixture pointers. Lookup copies the outer
	// record while user, group, and other references remain shared and read-only
	// during requests.
	apiKeys map[string]*apikey.APIKey
}

// openAIFastPolicyForwardingSettingRepo returns empty defaults for runtime
// reader lookups.
type openAIFastPolicyForwardingSettingRepo struct {
	// Repository supplies unoverridden operations through its embedded interface.
	settingscore.Repository
}

// openAIFastPolicyForwardingHTTPUpstream delegates forwarding to the local test
// server's ordinary HTTP client.
type openAIFastPolicyForwardingHTTPUpstream struct {
	// client remains usable while the scenario forwards requests. It owns HTTP
	// transport behavior; callers close returned response bodies after their
	// execution consumer finishes.
	client *http.Client
}

// TestAPIKeyAuthForwardsGroupScopedOpenAIFastPolicyToUpstream authenticates
// two keys bound to groups with follow_request and force_off OpenAI Fast
// policies. Captured outbound JSON retains priority for the allowed group and
// strips service_tier for the force-off group.
func TestAPIKeyAuthForwardsGroupScopedOpenAIFastPolicyToUpstream(t *testing.T) {
	upstreamBodies := make(chan []byte, 2)
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read request body", http.StatusInternalServerError)
			return
		}
		upstreamBodies <- body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_test","object":"response","model":"gpt-5","status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`))
	}))
	defer upstreamServer.Close()

	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true

	settingService := gatewaytestkit.RuntimeReaders(&openAIFastPolicyForwardingSettingRepo{})

	responses := session.NewOpenAIWSStateStore(nil, gatewaytransport.LogOpenAIWSModeInfo)
	transient := providercore.NewModelTransientState(0)
	circuit := egress.NewProxyStreamCircuit(egress.DefaultProxyStreamCircuitSettings())
	blocks := providercore.NewRuntimeBlockState(time.Now)
	choices := selection.NewCompatible(selection.CompatibleDependencies{Responses: responses, ModelTransient: transient, ProxyCircuit: circuit, RuntimeBlocks: blocks}, selection.Options{})
	output := &gatewayexchange.OpenAIResponseOutput{Options: gatewayexchange.OpenAIResponseOptions{Configured: true, ReadLimit: config.DefaultUpstreamResponseReadMaxBytes}, Health: &provideradapter.OpenAIResponseHealth{Runtime: blocks, ModelTransient: transient}, Corrector: openai.NewCodexToolCorrector(), ProxyCircuit: circuit, Responses: responses, ResponseTTL: choices.OpenAIHTTPResponseStickyTTL, Headers: responseHeaderFilterForTest(cfg)}
	transport := &openAIFastPolicyForwardingHTTPUpstream{client: upstreamServer.Client()}
	requests := &gatewayexchange.OpenAIRequests{Options: gatewayexchange.OpenAIRequestOptions{URLPolicy: egress.OperatorURLPolicy{AllowInsecureHTTP: true}}, Transport: transport, Readers: settingService, Credentials: &providercore.OpenAIExecutionCredentials{}, Identity: credentials.NewExecutionAgentIdentity(&providercore.OpenAITaskCoordinator{}, nil, nil, nil), ClientPolicy: &provideradapter.OpenAIProbePolicy{Available: true, DefaultBrowserUserAgent: clientmeta.CodexBrowserUserAgent}}
	text := &gatewayexchange.OpenAITextExecutor{Requests: requests, Output: output, FastPolicy: &modelinput.ExecutionFastPolicy{}, CodexUsage: &provideradapter.CodexUsageObserver{}, ResponseTTL: choices.OpenAIHTTPResponseStickyTTL, Compact: &gatewayexchange.CompactExecutor{}}
	executor := &gatewayexchange.OpenAIResponsesExecutor{Requests: requests, Output: output, Text: text, Lineage: &gatewayexchange.OpenAIEncryptedLineage{Store: responses, TTL: choices.SessionStickyTTL}, ImageBridge: &modelinput.ResponseImagePolicy{}}

	allowedGroupID := int64(101)
	allowedGroup := &routing.Group{
		ID:               allowedGroupID,
		Name:             "openai-allowed",
		Status:           billing.StatusActive,
		Hydrated:         true,
		OpenAIFastPolicy: routing.GroupOpenAIFastPolicyFollowRequest,
	}
	forceOffGroupID := int64(102)
	forceOffGroup := &routing.Group{
		ID:               forceOffGroupID,
		Name:             "openai-force-off",
		Status:           billing.StatusActive,
		Hydrated:         true,
		OpenAIFastPolicy: routing.GroupOpenAIFastPolicyForceOff,
	}
	apiKeys := map[string]*apikey.APIKey{
		"key-user-42": newOpenAIFastPolicyForwardingAPIKey(1, "key-user-42", 42, allowedGroupID, allowedGroup),
		"key-user-43": newOpenAIFastPolicyForwardingAPIKey(2, "key-user-43", 43, forceOffGroupID, forceOffGroup),
	}
	apiKeyService := testkit.NewService(&openAIFastPolicyForwardingAPIKeyRepo{apiKeys: apiKeys}, nil, nil, nil, nil, nil, cfg)
	apiKeyService.Start()
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, ID: 900,
			Name:        "openai-upstream",
			Platform:    capability.PlatformOpenAI,
			Type:        capability.ProviderTypeAPIKey,
			Status:      billing.StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Credentials: map[string]any{
				"api_key":  "sk-test",
				"base_url": upstreamServer.URL,
			},
			Extra: map[string]any{"use_responses_api": true},
		},
	}

	router := gin.New()
	router.Use(gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeyService, nil, cfg)))
	router.POST("/v1/responses", func(c *gin.Context) {
		body, readErr := io.ReadAll(c.Request.Body)
		if readErr != nil {
			c.Status(http.StatusBadRequest)
			return
		}
		gatewayhttp.SetOpenAIClientTransport(c, gatewayhttp.OpenAIClientTransportHTTP)
		if _, forwardErr := executor.Forward(c.Request.Context(), c, provider, body); forwardErr != nil {
			c.Status(http.StatusBadGateway)
			return
		}
		c.Status(http.StatusOK)
	})

	send := func(apiKey string) {
		request := httptest.NewRequest(
			http.MethodPost,
			"/v1/responses",
			bytes.NewBufferString(`{"model":"gpt-5","stream":false,"service_tier":"priority","input":"hi"}`),
		)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("x-api-key", apiKey)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		require.Equal(t, http.StatusOK, response.Code)
	}

	send("key-user-42")
	send("key-user-43")

	allowedGroupBody := <-upstreamBodies
	forceOffGroupBody := <-upstreamBodies
	require.Equal(t, protocolopenai.ServiceTierPriority, gjson.GetBytes(allowedGroupBody, "service_tier").String())
	require.False(t, gjson.GetBytes(forceOffGroupBody, "service_tier").Exists())
}

// newOpenAIFastPolicyForwardingAPIKey returns an active key and active user
// with positive fixture funding. It retains the supplied group pointer for
// read-only group policy evaluation during forwarding.
func newOpenAIFastPolicyForwardingAPIKey(id int64, key string, userID, groupID int64, group *routing.Group) *apikey.APIKey {
	return &apikey.APIKey{
		ID:      id,
		UserID:  userID,
		Key:     key,
		Status:  billing.StatusActive,
		GroupID: &groupID,
		User: &identity.User{
			ID:          userID,
			Role:        identity.RoleUser,
			Status:      billing.StatusActive,
			Balance:     10,
			Concurrency: 1,
		},
		Group: group,
	}
}

// GetByKeyForAuth returns a shallow outer copy of an exact credential match, or
// ErrAPIKeyNotFound. Nested user, group, and other references stay shared, so
// the scenario keeps mapped fixture data unchanged during authentication.
func (r *openAIFastPolicyForwardingAPIKeyRepo) GetByKeyForAuth(_ context.Context, key string) (*apikey.APIKey, error) {
	apiKey, ok := r.apiKeys[key]
	if !ok {
		return nil, billing.ErrAPIKeyNotFound
	}
	clone := *apiKey
	return &clone, nil
}

// UpdateLastUsed accepts authentication's diagnostic touch and leaves fixture
// key timestamps unchanged.
func (r *openAIFastPolicyForwardingAPIKeyRepo) UpdateLastUsed(context.Context, int64, time.Time) error {
	return nil
}

// GetValue reports every key absent so runtime readers fall back to defaults.
func (r *openAIFastPolicyForwardingSettingRepo) GetValue(context.Context, string) (string, error) {
	return "", settingscore.ErrSettingNotFound
}

// Do performs the request through the configured local HTTP client and returns
// its response or transport error. Proxy, provider ID, and concurrency
// parameters are ignored here; the execution consumer owns reading and closing
// the response body.
func (u *openAIFastPolicyForwardingHTTPUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	// #nosec G704 -- The target is a local httptest.Server.
	return u.client.Do(req)
}

// DoWithTLS delegates to the fixture's ordinary Do path and ignores the
// fingerprint profile. It accepts production transport parameters for the
// interface, while the configured HTTP client determines this local request's
// actual transport.
func (u *openAIFastPolicyForwardingHTTPUpstream) DoWithTLS(req *http.Request, proxyURL string, providerID int64, providerConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, providerID, providerConcurrency)
}

// responseHeaderFilterForTest compiles the supplied configuration's
// response-header policy for the forwarding executor. Nil configuration returns
// nil; otherwise enablement, extra allowed fields, and forced removals are
// delegated to the egress compiler.
func responseHeaderFilterForTest(cfg *config.Config) *egress.CompiledHeaderFilter {
	if cfg == nil {
		return nil
	}
	return egress.CompileHeaderFilter(egress.ResponseHeaderOptions{Enabled: cfg.Gateway.ResponseHeaders.Enabled, AdditionalAllowed: cfg.Gateway.ResponseHeaders.AdditionalAllowed, ForceRemove: cfg.Gateway.ResponseHeaders.ForceRemove})
}
