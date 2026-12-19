package app

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/apikey/testkit"
	"github.com/TokenFlux/TokenRouter/internal/config"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// gateway_opencode_continuation_scenario_test.go exercises public Responses
// and Responses input_tokens admission, openai_response_metadata.go,
// selection.go, continuation selection, and transform.go. Two HTTP
// turns use the production response-owner and provider-affinity store so
// follow-up requests prove both authorization and upstream reference retention.

// contextSensitiveGatewayCache wraps protocolLabGatewayCache so session and
// owner reads/writes fail with ctx.Err() whenever the caller passes a canceled
// or expired context, matching go-redis cancellation semantics.
type contextSensitiveGatewayCache struct {
	*protocolLabGatewayCache // synchronized in-memory backing cache
}

// TestOpenCodePublicResponsesContinuation creates response lineage on its first
// public request. The second turn retains the upstream identifier only for an
// owned, eligible provider binding, in both basic and advanced scheduler modes.
func TestOpenCodePublicResponsesContinuation(t *testing.T) {
	for _, mode := range []accessview.GroupSchedulerType{accessview.GroupSchedulerTypeBasic, accessview.GroupSchedulerTypeAdvanced} {
		for _, scenario := range []string{"owned", "unknown", "foreign owner", "unavailable provider", "missing affinity", "converted chat", "converted messages", "converted gemini"} {
			t.Run(string(mode)+"/"+scenario, func(t *testing.T) {
				observed := make(chan openCodeHTTPExchange, 2)
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, err := io.ReadAll(r.Body)
					if err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					// Record copied request evidence before returning so each completed public
					// call can inspect its upstream payload without racing the server goroutine.
					observed <- openCodeHTTPExchange{path: r.URL.Path, headers: r.Header.Clone(), body: body}
					id := "resp_first"
					if gjson.GetBytes(body, "previous_response_id").String() != "" {
						id = "resp_second"
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"id":%q,"object":"response","status":"completed","model":"accepted-model","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"continued"}]}],"usage":{"input_tokens":10,"output_tokens":3,"total_tokens":13}}`, id)
				}))
				t.Cleanup(upstream.Close)
				groupID := int64(42)
				group := &routing.Group{ID: groupID, Hydrated: true, Name: "OpenCode", Status: "active", RateMultiplier: 1, SchedulerType: mode, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}, ProtocolFallbacks: map[protocol.ProtocolID][]protocol.ProtocolID{protocol.ProtocolOpenAIResponses: {protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolAnthropicMessages, protocol.ProtocolGeminiGenerateContent}}}
				cfg := &config.Config{}
				cfg.Billing.FallbackRateMultiplier = 1
				cfg.Security.URLAllowlist.AllowInsecureHTTP = true
				cfg.Gateway.Failover.MaxProviderSwitches = 2
				record := &provider.Record{
					ID: 31, Name: "OpenCode", Platform: capability.PlatformOpenCode,
					Type: capability.ProviderTypeAPIKey, Status: "active", Schedulable: true,
					Priority: 1, Concurrency: 1, GroupIDs: []int64{groupID},
					Credentials: map[string]any{
						"api_key": "upstream-secret", "base_url": upstream.URL,
						"upstream_protocols":               []string{string(protocol.ProtocolOpenAIResponses)},
						"model_mapping":                    map[string]any{"gpt-5.4": "accepted-model"},
						provider.OpenCodeModelProtocolsKey: map[string]any{"payg": map[string]any{"accepted-model": string(protocol.ProtocolOpenAIResponses)}},
					},
				}
				providers := &mixedHTTPProviders{values: []gatewayprovider.ExecutionProvider{*gatewayprovider.NewExecutionProvider(record)}}
				transport := &mixedHTTPTransport{}
				source, choices, credentials := newOpenAIExecutionAndSelectionFixture(providers, nil, cfg, nil, nil, nil, transport, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
				logs := &gatewaytestkit.UsageLogStore{Inserted: true}
				funds := &gatewaytestkit.SettlementStore{}
				recording := gatewaytestkit.NewRecording(logs, funds, nil, false)
				recording.Options.DefaultMultiplier = 1
				source.Recorder = recording.Core(nil)
				user := &identity.User{ID: 7, Balance: 100, Status: "active"}
				keys := testkit.NewService(&openCodeHTTPKeys{key: &apikey.APIKey{ID: 8, Key: "client-secret", Status: "active", UserID: user.ID, User: user, GroupID: &groupID, Group: group, BillingMode: "balance"}}, nil, nil, nil, nil, nil, cfg)
				t.Cleanup(keys.Stop)
				eligibility := newBillingEligibilityFixture(cfg)
				t.Cleanup(eligibility.Stop)
				resources := provideOpenAIHTTPResources(scheduler.NewConcurrencyService(nil), cfg)
				endpoints := newGatewayHTTPEndpoints(gatewayHTTPFixtureInput{Source: source, Credentials: credentials, Choices: choices, Config: cfg, Funding: newFundingAdmissionFixture(eligibility, cfg), Keys: keys, Concurrency: resources.Concurrency, MaxSwitches: 2})
				auth := provideAPIKeyAuth(keys, nil, cfg)
				guards := gatewayhttp.NewRouteGuards(legacyRouteMiddleware(auth, keys, nil, nil, cfg))
				router := gin.New()
				router.POST("/v1/responses", gin.HandlerFunc(auth), guards.RequireGroupClientProtocol(protocol.ProtocolOpenAIResponses, gatewayhttp.GroupClientProtocolErrorOpenAI), endpoints.Responses)
				send := func(body string) *httptest.ResponseRecorder {
					request := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
					request.Header.Set("Authorization", "Bearer client-secret")
					request.Header.Set("Content-Type", "application/json")
					response := httptest.NewRecorder()
					router.ServeHTTP(response, request)
					return response
				}
				first := send(`{"model":"gpt-5.4","input":"hello","store":true,"stream":false}`)
				require.Equal(t, http.StatusOK, first.Code, first.Body.String())
				require.Equal(t, "resp_first", gjson.GetBytes(first.Body.Bytes(), "id").String())
				firstExchange := <-observed
				require.True(t, gjson.GetBytes(firstExchange.body, "store").Bool())
				previous := "resp_first"
				store := source.Responses.Lineage.Store
				switch scenario {
				case "unknown":
					previous = "resp_unknown"
				case "foreign owner":
					require.NoError(t, store.BindHTTPResponseOwner(context.Background(), groupID, previous, 99, 98, time.Hour))
				case "unavailable provider":
					providers.values[0].Record.Schedulable = false
				case "missing affinity":
					require.NoError(t, store.DeleteResponseProvider(context.Background(), groupID, previous))
				case "converted chat", "converted messages", "converted gemini":
					native := protocol.ProtocolOpenAIChatCompletions
					if scenario == "converted messages" {
						native = protocol.ProtocolAnthropicMessages
					}
					if scenario == "converted gemini" {
						native = protocol.ProtocolGeminiGenerateContent
					}
					providers.values[0].Record.Credentials["upstream_protocols"] = []string{string(native)}
					providers.values[0].Record.Credentials[provider.OpenCodeModelProtocolsKey] = map[string]any{"payg": map[string]any{"accepted-model": string(native)}}
				}
				// Add another eligible credential only after the first response has established
				// its source, so rejected continuations cannot pass by selecting this alternative.
				alternative := provider.CloneRecord(record)
				alternative.ID = 32
				alternative.Platform = capability.PlatformOpenAI
				alternative.Credentials["api_key"] = "other-upstream-secret"
				providers.values = append(providers.values, *gatewayprovider.NewExecutionProvider(alternative))
				second := send(fmt.Sprintf(`{"model":"gpt-5.4","input":"continue","previous_response_id":%q,"store":true,"stream":false}`, previous))
				if scenario != "owned" {
					require.GreaterOrEqual(t, second.Code, http.StatusBadRequest, second.Body.String())
					require.Equal(t, []int64{record.ID}, transport.calls())
					require.Empty(t, observed)
					require.Equal(t, 1, funds.Calls)
					return
				}
				require.Equal(t, http.StatusOK, second.Code, second.Body.String())
				exchange := <-observed
				require.Equal(t, "/openai/v1/responses", exchange.path)
				require.Equal(t, previous, gjson.GetBytes(exchange.body, "previous_response_id").String())
				require.True(t, gjson.GetBytes(exchange.body, "store").Bool())
				require.Equal(t, "Bearer upstream-secret", exchange.headers.Get("Authorization"))
				require.Equal(t, []int64{record.ID, record.ID}, transport.calls())
				require.Equal(t, 2, funds.Calls)
			})
		}
	}
}

// TestOpenAIAPIKeyPublicResponsesContinuationRequiresExplicitSwitch creates an
// HTTP response on an OpenAI API-key provider and sends a follow-up carrying
// previous_response_id. When extra.openai_responses_continuation_supported is
// omitted or false, Turn 2 fails closed with HTTP 400 CONTINUATION_UNSUPPORTED
// without contacting upstream or switching providers; when true, Turn 2 succeeds.
func TestOpenAIAPIKeyPublicResponsesContinuationRequiresExplicitSwitch(t *testing.T) {
	for _, tc := range []struct {
		name    string         // scenario name
		extra   map[string]any // configured provider extra settings
		allowed bool           // whether Turn 2 HTTP continuation should succeed
	}{
		{name: "default_omitted", extra: nil, allowed: false},
		{name: "explicit_false", extra: map[string]any{provider.ExtraKeyResponsesContinuationSupported: false}, allowed: false},
		{name: "explicit_true", extra: map[string]any{provider.ExtraKeyResponsesContinuationSupported: true}, allowed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observed := make(chan openCodeHTTPExchange, 2)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				observed <- openCodeHTTPExchange{path: r.URL.Path, headers: r.Header.Clone(), body: body}
				id := "resp_openai_first"
				if gjson.GetBytes(body, "previous_response_id").String() != "" {
					id = "resp_openai_second"
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"id":%q,"object":"response","status":"completed","model":"gpt-5.4","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":6,"output_tokens":2,"total_tokens":8}}`, id)
			}))
			t.Cleanup(upstream.Close)

			groupID := int64(43)
			group := &routing.Group{
				ID:               groupID,
				Hydrated:         true,
				Name:             "OpenAI",
				Status:           "active",
				RateMultiplier:   1,
				SchedulerType:    accessview.GroupSchedulerTypeBasic,
				AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses},
			}
			cfg := &config.Config{}
			cfg.Billing.FallbackRateMultiplier = 1
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			cfg.Gateway.Failover.MaxProviderSwitches = 2

			primary := &provider.Record{
				ID: 41, Name: "OpenAI Primary", Platform: capability.PlatformOpenAI,
				Type: capability.ProviderTypeAPIKey, Status: "active", Schedulable: true,
				Priority: 1, Concurrency: 1, GroupIDs: []int64{groupID},
				Credentials: map[string]any{
					"api_key":            "sk-primary",
					"base_url":           upstream.URL + "/v1",
					"upstream_protocols": []string{string(protocol.ProtocolOpenAIResponses)},
				},
				Extra: tc.extra,
			}
			providers := &mixedHTTPProviders{values: []gatewayprovider.ExecutionProvider{*gatewayprovider.NewExecutionProvider(primary)}}
			transport := &mixedHTTPTransport{}
			source, choices, credentials := newOpenAIExecutionAndSelectionFixture(providers, nil, cfg, nil, nil, nil, transport, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			logs := &gatewaytestkit.UsageLogStore{Inserted: true}
			funds := &gatewaytestkit.SettlementStore{}
			recording := gatewaytestkit.NewRecording(logs, funds, nil, false)
			recording.Options.DefaultMultiplier = 1
			source.Recorder = recording.Core(nil)
			user := &identity.User{ID: 9, Balance: 100, Status: "active"}
			keys := testkit.NewService(&openCodeHTTPKeys{key: &apikey.APIKey{ID: 10, Key: "client-key", Status: "active", UserID: user.ID, User: user, GroupID: &groupID, Group: group, BillingMode: "balance"}}, nil, nil, nil, nil, nil, cfg)
			t.Cleanup(keys.Stop)
			eligibility := newBillingEligibilityFixture(cfg)
			t.Cleanup(eligibility.Stop)
			resources := provideOpenAIHTTPResources(scheduler.NewConcurrencyService(nil), cfg)
			endpoints := newGatewayHTTPEndpoints(gatewayHTTPFixtureInput{Source: source, Credentials: credentials, Choices: choices, Config: cfg, Funding: newFundingAdmissionFixture(eligibility, cfg), Keys: keys, Concurrency: resources.Concurrency, MaxSwitches: 2})
			auth := provideAPIKeyAuth(keys, nil, cfg)
			guards := gatewayhttp.NewRouteGuards(legacyRouteMiddleware(auth, keys, nil, nil, cfg))
			router := gin.New()
			router.POST("/v1/responses", gin.HandlerFunc(auth), guards.RequireGroupClientProtocol(protocol.ProtocolOpenAIResponses, gatewayhttp.GroupClientProtocolErrorOpenAI), endpoints.Responses)
			send := func(body string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer client-key")
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				return rec
			}

			first := send(`{"model":"gpt-5.4","input":"hello","store":true,"stream":false}`)
			require.Equal(t, http.StatusOK, first.Code, first.Body.String())
			<-observed

			// Add a continuation-enabled secondary provider after Turn 1 so Turn 2
			// proves rejected continuations never hop to a different API key.
			secondary := provider.CloneRecord(primary)
			secondary.ID = 42
			secondary.Extra = map[string]any{provider.ExtraKeyResponsesContinuationSupported: true}
			providers.values = append(providers.values, *gatewayprovider.NewExecutionProvider(secondary))

			second := send(`{"model":"gpt-5.4","input":"continue","previous_response_id":"resp_openai_first","store":true,"stream":false}`)
			if !tc.allowed {
				require.Equal(t, http.StatusBadRequest, second.Code, second.Body.String())
				require.Equal(t, "invalid_request_error", gjson.GetBytes(second.Body.Bytes(), "error.type").String())
				require.Equal(t, "CONTINUATION_UNSUPPORTED", gjson.GetBytes(second.Body.Bytes(), "error.code").String())
				require.Equal(t, []int64{primary.ID}, transport.calls())
				require.Empty(t, observed)
				require.Equal(t, 1, funds.Calls)
				return
			}
			require.Equal(t, http.StatusOK, second.Code, second.Body.String())
			ex := <-observed
			require.Equal(t, "resp_openai_first", gjson.GetBytes(ex.body, "previous_response_id").String())
			require.Equal(t, []int64{primary.ID, primary.ID}, transport.calls())
			require.Equal(t, 2, funds.Calls)
		})
	}
}

// TestOpenAIResponsesInputTokensContinuation creates an HTTP response and sends
// POST /v1/responses/input_tokens carrying previous_response_id. Owned chains on
// continuation-enabled API-key providers forward previous_response_id to the
// bound upstream counting endpoint, while unowned chains and providers without
// HTTP continuation fail closed with HTTP 400 without switching providers.
func TestOpenAIResponsesInputTokensContinuation(t *testing.T) {
	for _, tc := range []struct {
		name       string         // scenario name
		extra      map[string]any // primary provider extra settings
		previousID string         // previous_response_id sent to /v1/responses/input_tokens
		wantStatus int            // expected HTTP status from /v1/responses/input_tokens
		wantBody   string         // expected response body substring
	}{
		{
			name:       "owned_enabled",
			extra:      map[string]any{provider.ExtraKeyResponsesContinuationSupported: true},
			previousID: "resp_count_first",
			wantStatus: http.StatusOK,
			wantBody:   `"input_tokens":42`,
		},
		{
			name:       "owned_disabled_default",
			extra:      nil,
			previousID: "resp_count_first",
			wantStatus: http.StatusBadRequest,
			wantBody:   "HTTP continuation enabled",
		},
		{
			name:       "unowned",
			extra:      map[string]any{provider.ExtraKeyResponsesContinuationSupported: true},
			previousID: "resp_unowned",
			wantStatus: http.StatusBadRequest,
			wantBody:   "previous_response_id is not available for this user",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observed := make(chan openCodeHTTPExchange, 2)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				observed <- openCodeHTTPExchange{path: r.URL.Path, headers: r.Header.Clone(), body: body}
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/responses/input_tokens") {
					_, _ = w.Write([]byte(`{"object":"response.input_tokens","input_tokens":42}`))
					return
				}
				_, _ = w.Write([]byte(`{"id":"resp_count_first","object":"response","status":"completed","model":"gpt-5.4","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":6,"output_tokens":2,"total_tokens":8}}`))
			}))
			t.Cleanup(upstream.Close)

			groupID := int64(44)
			group := &routing.Group{
				ID:               groupID,
				Hydrated:         true,
				Name:             "OpenAI Count",
				Status:           "active",
				RateMultiplier:   1,
				SchedulerType:    accessview.GroupSchedulerTypeBasic,
				AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses},
			}
			cfg := &config.Config{}
			cfg.Billing.FallbackRateMultiplier = 1
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			cfg.Gateway.Failover.MaxProviderSwitches = 2

			primary := &provider.Record{
				ID: 51, Name: "OpenAI Count Primary", Platform: capability.PlatformOpenAI,
				Type: capability.ProviderTypeAPIKey, Status: "active", Schedulable: true,
				Priority: 1, Concurrency: 1, GroupIDs: []int64{groupID},
				Credentials: map[string]any{
					"api_key":            "sk-count-primary",
					"base_url":           upstream.URL + "/v1",
					"upstream_protocols": []string{string(protocol.ProtocolOpenAIResponses)},
				},
				Extra: tc.extra,
			}
			providers := &mixedHTTPProviders{values: []gatewayprovider.ExecutionProvider{*gatewayprovider.NewExecutionProvider(primary)}}
			transport := &mixedHTTPTransport{}
			source, choices, credentials := newOpenAIExecutionAndSelectionFixture(providers, nil, cfg, nil, nil, nil, transport, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			logs := &gatewaytestkit.UsageLogStore{Inserted: true}
			funds := &gatewaytestkit.SettlementStore{}
			recording := gatewaytestkit.NewRecording(logs, funds, nil, false)
			recording.Options.DefaultMultiplier = 1
			source.Recorder = recording.Core(nil)
			user := &identity.User{ID: 11, Balance: 100, Status: "active"}
			keys := testkit.NewService(&openCodeHTTPKeys{key: &apikey.APIKey{ID: 12, Key: "count-client-key", Status: "active", UserID: user.ID, User: user, GroupID: &groupID, Group: group, BillingMode: "balance"}}, nil, nil, nil, nil, nil, cfg)
			t.Cleanup(keys.Stop)
			eligibility := newBillingEligibilityFixture(cfg)
			t.Cleanup(eligibility.Stop)
			funding := newFundingAdmissionFixture(eligibility, cfg)
			concurrency := scheduler.NewConcurrencyService(nil)
			resources := provideOpenAIHTTPResources(concurrency, cfg)
			endpoints := newGatewayHTTPEndpoints(gatewayHTTPFixtureInput{Source: source, Credentials: credentials, Choices: choices, Config: cfg, Funding: funding, Keys: keys, Concurrency: resources.Concurrency, MaxSwitches: 2})
			tokensHandler := provideOpenAITokensHTTP(source.Auxiliary, funding, keys, concurrency, nil, cfg, nil, nil, nil, choices, gatewayprovider.NewRoutePlanner(nil))
			auth := provideAPIKeyAuth(keys, nil, cfg)
			guards := gatewayhttp.NewRouteGuards(legacyRouteMiddleware(auth, keys, nil, nil, cfg))
			router := gin.New()
			router.POST("/v1/responses", gin.HandlerFunc(auth), guards.RequireGroupClientProtocol(protocol.ProtocolOpenAIResponses, gatewayhttp.GroupClientProtocolErrorOpenAI), endpoints.Responses)
			router.POST("/v1/responses/input_tokens", gin.HandlerFunc(auth), guards.RequireGroupClientProtocol(protocol.ProtocolOpenAIResponses, gatewayhttp.GroupClientProtocolErrorOpenAI), tokensHandler.ResponsesInputTokens)

			send := func(path, body string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer count-client-key")
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				return rec
			}

			first := send("/v1/responses", `{"model":"gpt-5.4","input":"hello","store":true,"stream":false}`)
			require.Equal(t, http.StatusOK, first.Code, first.Body.String())
			<-observed

			// Add a continuation-enabled sibling after Turn 1 so rejected preflight
			// continuations prove they do not switch to a different API key.
			sibling := provider.CloneRecord(primary)
			sibling.ID = 52
			sibling.Extra = map[string]any{provider.ExtraKeyResponsesContinuationSupported: true}
			providers.values = append(providers.values, *gatewayprovider.NewExecutionProvider(sibling))

			countResp := send("/v1/responses/input_tokens", fmt.Sprintf(`{"model":"gpt-5.4","input":"follow up","previous_response_id":%q}`, tc.previousID))
			require.Equal(t, tc.wantStatus, countResp.Code, countResp.Body.String())
			require.Contains(t, countResp.Body.String(), tc.wantBody)
			if tc.wantStatus != http.StatusOK {
				require.Equal(t, []int64{primary.ID}, transport.calls())
				require.Empty(t, observed)
				return
			}
			ex := <-observed
			require.Equal(t, "/v1/responses/input_tokens", ex.path)
			require.Equal(t, "resp_count_first", gjson.GetBytes(ex.body, "previous_response_id").String())
			require.Equal(t, []int64{primary.ID, primary.ID}, transport.calls())
		})
	}
}

// GetSessionProviderID rejects canceled contexts before reading shared state.
func (c *contextSensitiveGatewayCache) GetSessionProviderID(ctx context.Context, groupID int64, sessionHash string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return c.protocolLabGatewayCache.GetSessionProviderID(ctx, groupID, sessionHash)
}

// SetSessionProviderID rejects canceled contexts before writing shared state.
func (c *contextSensitiveGatewayCache) SetSessionProviderID(ctx context.Context, groupID int64, sessionHash string, providerID int64, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.protocolLabGatewayCache.SetSessionProviderID(ctx, groupID, sessionHash, providerID, ttl)
}

// TestOpenAIResponsesContinuation_ClientDisconnectAfterResponseID reproduces a
// streaming Responses client that reads response.id, disconnects immediately,
// and sends a continuation request with previous_response_id. It verifies eager
// continuation while Turn 1 is still draining, incomplete-stream continuation,
// shared-cache persistence after request cancellation, and non-binding of
// staged pre-output failover attempts.
func TestOpenAIResponsesContinuation_ClientDisconnectAfterResponseID(t *testing.T) {
	t.Run("disconnect_while_draining_and_continue_immediately", func(t *testing.T) {
		releaseTurn1Drain := make(chan struct{})
		turn1Done := make(chan struct{})
		observed := make(chan openCodeHTTPExchange, 4)

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			observed <- openCodeHTTPExchange{path: r.URL.Path, headers: r.Header.Clone(), body: body}

			if prev := gjson.GetBytes(body, "previous_response_id").String(); prev != "" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(
					w,
					`{"id":"resp_after_disconnect_2","object":"response","status":"completed","model":"gpt-5.4","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"resumed"}]}],"usage":{"input_tokens":8,"output_tokens":2,"total_tokens":10}}`,
				)
				return
			}

			flusher, ok := w.(http.Flusher)
			require.True(t, ok)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_disconnect_drain_1\",\"object\":\"response\",\"status\":\"in_progress\",\"model\":\"gpt-5.4\"}}\n\n")
			_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"Hel\"}\n\n")
			flusher.Flush()

			<-releaseTurn1Drain
			_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_disconnect_drain_1\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"gpt-5.4\",\"output\":[{\"type\":\"message\",\"id\":\"msg_1\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"Hello\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":2,\"total_tokens\":7}}}\n\n")
			flusher.Flush()
			close(turn1Done)
		}))
		t.Cleanup(upstream.Close)

		groupID := int64(42)
		group := &routing.Group{
			ID:               groupID,
			Hydrated:         true,
			Name:             "OpenAI",
			Status:           "active",
			RateMultiplier:   1,
			SchedulerType:    accessview.GroupSchedulerTypeBasic,
			AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses},
		}
		cfg := &config.Config{}
		cfg.Billing.FallbackRateMultiplier = 1
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.Failover.MaxProviderSwitches = 2

		primary := &provider.Record{
			ID:          71,
			Name:        "OpenAI Primary",
			Platform:    capability.PlatformOpenAI,
			Type:        capability.ProviderTypeAPIKey,
			Status:      "active",
			Schedulable: true,
			Priority:    1,
			Concurrency: 4,
			GroupIDs:    []int64{groupID},
			Credentials: map[string]any{
				"api_key":  "sk-primary",
				"base_url": upstream.URL + "/v1",
			},
			Extra: map[string]any{provider.ExtraKeyResponsesContinuationSupported: true},
		}
		sibling := provider.CloneRecord(primary)
		sibling.ID = 72
		sibling.Priority = 2
		sibling.Credentials["api_key"] = "sk-sibling"

		providers := &mixedHTTPProviders{
			values: []gatewayprovider.ExecutionProvider{
				*gatewayprovider.NewExecutionProvider(primary),
				*gatewayprovider.NewExecutionProvider(sibling),
			},
		}
		sharedCache := &contextSensitiveGatewayCache{protocolLabGatewayCache: newProtocolLabGatewayCache()}
		transport := &mixedHTTPTransport{}
		source, choices, credentials := newOpenAIExecutionAndSelectionFixture(providers, sharedCache, cfg, nil, nil, nil, transport, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		logs := &gatewaytestkit.UsageLogStore{Inserted: true}
		funds := &gatewaytestkit.SettlementStore{}
		recording := gatewaytestkit.NewRecording(logs, funds, nil, false)
		recording.Options.DefaultMultiplier = 1
		source.Recorder = recording.Core(nil)

		user := &identity.User{ID: 7, Balance: 100, Status: "active"}
		keys := testkit.NewService(&openCodeHTTPKeys{key: &apikey.APIKey{ID: 8, Key: "client-secret", Status: "active", UserID: user.ID, User: user, GroupID: &groupID, Group: group, BillingMode: "balance"}}, nil, nil, nil, nil, nil, cfg)
		t.Cleanup(keys.Stop)
		eligibility := newBillingEligibilityFixture(cfg)
		t.Cleanup(eligibility.Stop)
		resources := provideOpenAIHTTPResources(scheduler.NewConcurrencyService(nil), cfg)
		endpoints := newGatewayHTTPEndpoints(gatewayHTTPFixtureInput{Source: source, Credentials: credentials, Choices: choices, Config: cfg, Funding: newFundingAdmissionFixture(eligibility, cfg), Keys: keys, Concurrency: resources.Concurrency, MaxSwitches: 2})
		auth := provideAPIKeyAuth(keys, nil, cfg)
		guards := gatewayhttp.NewRouteGuards(legacyRouteMiddleware(auth, keys, nil, nil, cfg))
		router := gin.New()
		router.POST("/v1/responses", gin.HandlerFunc(auth), guards.RequireGroupClientProtocol(protocol.ProtocolOpenAIResponses, gatewayhttp.GroupClientProtocolErrorOpenAI), endpoints.Responses)

		gatewayServer := httptest.NewServer(router)
		t.Cleanup(gatewayServer.Close)

		// Turn 1: client starts stream, reads response.id, and disconnects immediately.
		turn1Ctx, cancelTurn1 := context.WithCancel(context.Background())
		req1, err := http.NewRequestWithContext(turn1Ctx, http.MethodPost, gatewayServer.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-5.4","input":"hello","store":true,"stream":true}`))
		require.NoError(t, err)
		req1.Header.Set("Authorization", "Bearer client-secret")
		req1.Header.Set("Content-Type", "application/json")

		resp1, err := gatewayServer.Client().Do(req1)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp1.StatusCode)

		scanner := bufio.NewScanner(resp1.Body)
		observedID := ""
		for scanner.Scan() {
			line := scanner.Text()
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				if id := gjson.Get(data, "response.id").String(); id != "" {
					observedID = id
					break
				}
			}
		}
		require.Equal(t, "resp_disconnect_drain_1", observedID)

		// Disconnect Turn 1 immediately while upstream is still blocked before response.completed.
		cancelTurn1()
		_ = resp1.Body.Close()

		// Turn 2: immediately continue with observedID BEFORE releaseTurn1Drain closes.
		req2, err := http.NewRequest(http.MethodPost, gatewayServer.URL+"/v1/responses", strings.NewReader(fmt.Sprintf(`{"model":"gpt-5.4","input":"continue now","previous_response_id":%q,"store":true,"stream":false}`, observedID)))
		require.NoError(t, err)
		req2.Header.Set("Authorization", "Bearer client-secret")
		req2.Header.Set("Content-Type", "application/json")
		resp2, err := gatewayServer.Client().Do(req2)
		require.NoError(t, err)
		resp2Body, readErr := io.ReadAll(resp2.Body)
		_ = resp2.Body.Close()
		require.NoError(t, readErr)

		// Unblock Turn 1 drain before assertions so cleanup never hangs on failure.
		close(releaseTurn1Drain)
		<-turn1Done

		require.Equal(t, http.StatusOK, resp2.StatusCode, string(resp2Body))
		require.Equal(t, "resp_after_disconnect_2", gjson.GetBytes(resp2Body, "id").String())

		<-observed // Turn 1 exchange
		turn2Exchange := <-observed
		require.Equal(t, observedID, gjson.GetBytes(turn2Exchange.body, "previous_response_id").String())
		require.Equal(t, []int64{primary.ID, primary.ID}, transport.calls())

		// Verify a separate state-store instance reading only from sharedCache sees both bindings.
		remoteStore := session.NewOpenAIWSStateStore(sharedCache)
		boundProvider, err := remoteStore.GetResponseProvider(context.Background(), groupID, observedID)
		require.NoError(t, err)
		require.Equal(t, primary.ID, boundProvider)
		owned, err := session.ValidateHTTPResponseOwner(context.Background(), func() session.HTTPResponseOwnerReader { return remoteStore }, groupID, observedID, user.ID, 8)
		require.NoError(t, err)
		require.True(t, owned)
	})

	t.Run("disconnect_when_upstream_closes_without_terminal_and_staged_failover_safety", func(t *testing.T) {
		attempt := 0
		clientDisconnectedCh := make(chan struct{})
		turn1Done := make(chan struct{})

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if prev := gjson.GetBytes(body, "previous_response_id").String(); prev != "" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(
					w,
					`{"id":"resp_after_incomplete_2","object":"response","status":"completed","model":"gpt-5.4","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"continued"}]}],"usage":{"input_tokens":8,"output_tokens":2,"total_tokens":10}}`,
				)
				return
			}

			attempt++
			flusher, ok := w.(http.Flusher)
			require.True(t, ok)
			w.Header().Set("Content-Type", "text/event-stream")
			if attempt == 1 {
				// First provider emits staged response.created followed by retryable server_error before any client output.
				_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_staged_discarded_0\",\"object\":\"response\",\"status\":\"in_progress\",\"model\":\"gpt-5.4\"}}\n\n")
				_, _ = io.WriteString(w, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_staged_discarded_0\",\"object\":\"response\",\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"Temporary upstream overload\"}}}\n\n")
				flusher.Flush()
				return
			}

			// Second provider flushes response.id + first delta, then closes abruptly without response.completed after client disconnects.
			_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_incomplete_delivered_1\",\"object\":\"response\",\"status\":\"in_progress\",\"model\":\"gpt-5.4\"}}\n\n")
			_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"Partial\"}\n\n")
			flusher.Flush()
			<-clientDisconnectedCh
			close(turn1Done)
		}))
		t.Cleanup(upstream.Close)

		groupID := int64(43)
		group := &routing.Group{
			ID:               groupID,
			Hydrated:         true,
			Name:             "OpenAI Failover",
			Status:           "active",
			RateMultiplier:   1,
			SchedulerType:    accessview.GroupSchedulerTypeBasic,
			AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses},
		}
		cfg := &config.Config{}
		cfg.Billing.FallbackRateMultiplier = 1
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.Failover.MaxProviderSwitches = 2

		first := &provider.Record{
			ID:          81,
			Name:        "OpenAI First",
			Platform:    capability.PlatformOpenAI,
			Type:        capability.ProviderTypeAPIKey,
			Status:      "active",
			Schedulable: true,
			Priority:    1,
			Concurrency: 4,
			GroupIDs:    []int64{groupID},
			Credentials: map[string]any{"api_key": "sk-first", "base_url": upstream.URL + "/v1"},
			Extra:       map[string]any{provider.ExtraKeyResponsesContinuationSupported: true},
		}
		second := provider.CloneRecord(first)
		second.ID = 82
		second.Name = "OpenAI Second"
		second.Priority = 2
		second.Credentials["api_key"] = "sk-second"

		providers := &mixedHTTPProviders{
			values: []gatewayprovider.ExecutionProvider{
				*gatewayprovider.NewExecutionProvider(first),
				*gatewayprovider.NewExecutionProvider(second),
			},
		}
		sharedCache := &contextSensitiveGatewayCache{protocolLabGatewayCache: newProtocolLabGatewayCache()}
		transport := &mixedHTTPTransport{}
		source, choices, credentials := newOpenAIExecutionAndSelectionFixture(providers, sharedCache, cfg, nil, nil, nil, transport, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		logs := &gatewaytestkit.UsageLogStore{Inserted: true}
		funds := &gatewaytestkit.SettlementStore{}
		recording := gatewaytestkit.NewRecording(logs, funds, nil, false)
		recording.Options.DefaultMultiplier = 1
		source.Recorder = recording.Core(nil)

		user := &identity.User{ID: 9, Balance: 100, Status: "active"}
		keys := testkit.NewService(&openCodeHTTPKeys{key: &apikey.APIKey{ID: 10, Key: "client-secret-2", Status: "active", UserID: user.ID, User: user, GroupID: &groupID, Group: group, BillingMode: "balance"}}, nil, nil, nil, nil, nil, cfg)
		t.Cleanup(keys.Stop)
		eligibility := newBillingEligibilityFixture(cfg)
		t.Cleanup(eligibility.Stop)
		resources := provideOpenAIHTTPResources(scheduler.NewConcurrencyService(nil), cfg)
		endpoints := newGatewayHTTPEndpoints(gatewayHTTPFixtureInput{Source: source, Credentials: credentials, Choices: choices, Config: cfg, Funding: newFundingAdmissionFixture(eligibility, cfg), Keys: keys, Concurrency: resources.Concurrency, MaxSwitches: 2})
		auth := provideAPIKeyAuth(keys, nil, cfg)
		guards := gatewayhttp.NewRouteGuards(legacyRouteMiddleware(auth, keys, nil, nil, cfg))
		router := gin.New()
		router.POST("/v1/responses", gin.HandlerFunc(auth), guards.RequireGroupClientProtocol(protocol.ProtocolOpenAIResponses, gatewayhttp.GroupClientProtocolErrorOpenAI), endpoints.Responses)

		gatewayServer := httptest.NewServer(router)
		t.Cleanup(gatewayServer.Close)

		turn1Ctx, cancelTurn1 := context.WithCancel(context.Background())
		req1, err := http.NewRequestWithContext(turn1Ctx, http.MethodPost, gatewayServer.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-5.4","input":"hello","store":true,"stream":true}`))
		require.NoError(t, err)
		req1.Header.Set("Authorization", "Bearer client-secret-2")
		req1.Header.Set("Content-Type", "application/json")

		resp1, err := gatewayServer.Client().Do(req1)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp1.StatusCode)

		scanner := bufio.NewScanner(resp1.Body)
		observedID := ""
		for scanner.Scan() {
			line := scanner.Text()
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				if id := gjson.Get(data, "response.id").String(); id != "" {
					observedID = id
					break
				}
			}
		}
		require.Equal(t, "resp_incomplete_delivered_1", observedID)

		cancelTurn1()
		_ = resp1.Body.Close()
		close(clientDisconnectedCh)
		<-turn1Done

		// Discarded pre-output attempt ID must remain unowned.
		discardedReq, err := http.NewRequest(http.MethodPost, gatewayServer.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-5.4","input":"try discarded","previous_response_id":"resp_staged_discarded_0","store":true,"stream":false}`))
		require.NoError(t, err)
		discardedReq.Header.Set("Authorization", "Bearer client-secret-2")
		discardedReq.Header.Set("Content-Type", "application/json")
		discardedResp, err := gatewayServer.Client().Do(discardedReq)
		require.NoError(t, err)
		_ = discardedResp.Body.Close()
		require.Equal(t, http.StatusBadRequest, discardedResp.StatusCode)

		// Delivered attempt ID must continue on provider 82 even though Turn 1 ended without response.completed.
		req2, err := http.NewRequest(http.MethodPost, gatewayServer.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-5.4","input":"continue","previous_response_id":"resp_incomplete_delivered_1","store":true,"stream":false}`))
		require.NoError(t, err)
		req2.Header.Set("Authorization", "Bearer client-secret-2")
		req2.Header.Set("Content-Type", "application/json")
		resp2, err := gatewayServer.Client().Do(req2)
		require.NoError(t, err)
		resp2Body, readErr := io.ReadAll(resp2.Body)
		_ = resp2.Body.Close()
		require.NoError(t, readErr)
		require.Equal(t, http.StatusOK, resp2.StatusCode, string(resp2Body))
		require.Equal(t, []int64{first.ID, second.ID, second.ID}, transport.calls())
	})
}
