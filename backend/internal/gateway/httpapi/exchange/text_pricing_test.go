package exchange

import (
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
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/billing/testkit"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// text_pricing_test.go checks preflight selection and protocol-specific cost failures.

// pricingHoldFixture supplies a wallet and an occupied Redis bucket without
// touching any other billing dependencies.
type pricingHoldFixture struct {
	billing.BillingCache
	billing.CostHoldStore
}

// GetUserBalance provides a fixed funded wallet.
func (pricingHoldFixture) GetUserBalance(context.Context, int64) (float64, error) {
	return 5, nil
}

// Reserve models five units already held on the selected grant.
func (pricingHoldFixture) Reserve(context.Context, string, string, float64, float64, time.Duration, bool) (billing.CostHoldReserveResult, error) {
	return billing.CostHoldReserveResult{HeldBefore: 5}, nil
}

// TestTextModelPricingSources compares catalogue, manual zero, interval and
// multiplier-only price cards. It requires admission for a usable base price
// and missing-price classification when configured multipliers supply no base
// rate.
func TestTextModelPricingSources(t *testing.T) {
	zero, input, multiplier := 0.0, 2e-7, 2.0
	for _, tc := range []struct {
		// name labels the price source scenario; model identifies its lookup target.
		name, model string
		card        *pricing.ModelPricingEntry // optional explicit price card
		missing     bool                       // expected missing-price result
	}{
		{name: "catalog", model: "gpt-5.6-luna"},
		{name: "missing", model: "codex-auto-review", missing: true},
		{name: "manual", model: "codex-auto-review", card: &pricing.ModelPricingEntry{InputPrice: &input}},
		{name: "free", model: "codex-auto-review", card: &pricing.ModelPricingEntry{InputPrice: &zero, OutputPrice: &zero}},
		{name: "request_free", model: "codex-auto-review", card: &pricing.ModelPricingEntry{BillingMode: pricing.BillingModePerRequest, PerRequestPrice: &zero}},
		{name: "interval", model: "codex-auto-review", card: &pricing.ModelPricingEntry{Intervals: []pricing.PricingInterval{{InputPrice: &input}}}},
		{name: "multiplier_missing", model: "codex-auto-review", card: &pricing.ModelPricingEntry{FastMultiplier: &multiplier}, missing: true},
		{name: "interval_multiplier_missing", model: "codex-auto-review", card: &pricing.ModelPricingEntry{Intervals: []pricing.PricingInterval{{InputMultiplier: &multiplier}}}, missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cards []pricing.ModelPricingEntry
			if tc.card != nil {
				tc.card.Models = []string{tc.model}
				cards = append(cards, *tc.card)
			}
			err := textPricingFixture(t, cards...).Check(context.Background(), testkit.GroupID(), tc.model)
			if tc.missing {
				require.ErrorIs(t, err, pricing.ErrModelPricingUnavailable)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestTextPricingUsesBillingModel combines Key, group and provider mappings
// with each billing source. It requires admission based on the selected source
// across HTTP passthrough and WebSocket input rules, rather than another priced
// name.
func TestTextPricingUsesBillingModel(t *testing.T) {
	prices := textPricingFixture(t)
	key := &apikey.APIKey{GroupID: testkit.GroupID()}
	for _, tc := range []struct {
		// name labels the scenario; requested names the client model; mapped names
		// the group route; upstream names the provider target; source selects the
		// configured billing origin.
		name, requested, mapped, upstream, source string
		// missing indicates expected rejection; passthrough selects the HTTP
		// forwarding profile.
		missing, passthrough bool
		protocol             protocol.ProtocolID // inbound completion protocol identifier
	}{
		{name: "key_redirect", requested: "gpt-5.6-luna", mapped: "gpt-5.6-luna", source: routing.BillingModelSourceRequested},
		{name: "group_mapping", requested: "codex-auto-review", mapped: "gpt-5.6-luna", source: routing.BillingModelSourceGroupMapped},
		{name: "provider_mapping", requested: "codex-auto-review", mapped: "codex-auto-review", upstream: "gpt-5.6-luna", source: routing.BillingModelSourceUpstream},
		{name: "default_provider_mapping", requested: "codex-auto-review", mapped: "codex-auto-review", upstream: "gpt-5.6-luna"},
		{name: "requested_missing", requested: "codex-auto-review", mapped: "gpt-5.6-luna", source: routing.BillingModelSourceRequested, missing: true},
		{name: "upstream_missing", requested: "gpt-5.6-luna", mapped: "gpt-5.6-luna", upstream: "private-model", source: routing.BillingModelSourceUpstream, missing: true},
		{name: "passthrough_requested_missing", requested: "codex-auto-review", mapped: "codex-auto-review", upstream: "gpt-5.6-luna", passthrough: true, missing: true},
		{name: "passthrough_upstream", requested: "codex-auto-review", mapped: "codex-auto-review", upstream: "gpt-5.6-luna", source: routing.BillingModelSourceUpstream, passthrough: true},
		{name: "ws_upstream", requested: "codex-auto-review", mapped: "codex-auto-review", upstream: "gpt-5.6-luna", passthrough: true, protocol: protocol.ProtocolResponsesWebSocket},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := &provider.Record{ID: 1, Platform: "openai", Type: "apikey"}
			record.Extra = map[string]any{"openai_passthrough": tc.passthrough}
			if tc.upstream != "" {
				record.Credentials = map[string]any{"model_mapping": map[string]any{tc.mapped: tc.upstream}}
			}
			mapping := routing.GroupMappingResult{MappedModel: tc.mapped, Mapped: tc.mapped != tc.requested, BillingModelSource: tc.source}
			plan := routing.Plan(routing.PlanInput{GroupID: key.GroupID, RequestedModel: tc.requested, GroupMapping: mapping})
			ctx := requeststate.WithRoutePlan(context.Background(), plan)
			source := tc.protocol
			if source == "" {
				source = protocol.ProtocolOpenAIResponses
			}
			_, _, err := ResolveTextModelPricing(ctx, prices, key, gatewayprovider.NewExecutionProvider(record), tc.requested, tc.mapped, nil, source)
			if tc.missing {
				require.ErrorIs(t, err, pricing.ErrModelPricingUnavailable)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestTextPricingRejectsBeforeForward requests an unpriced model through each
// text protocol with streaming enabled or disabled. It requires local pricing
// rejection and nil execution result before any platform forwarding dependency
// is needed.
func TestTextPricingRejectsBeforeForward(t *testing.T) {
	executor := &UnifiedTextExecutor{Pricing: textPricingFixture(t)}
	target := gatewayprovider.NewExecutionProvider(&provider.Record{ID: 1, Platform: "openai", Type: "apikey"})
	for _, path := range []string{"/v1/responses", "/v1/chat/completions", "/v1/messages"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", path, stream), func(t *testing.T) {
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				body := []byte(fmt.Sprintf(`{"model":"codex-auto-review","stream":%t,"input":"review","tools":[{"type":"image_generation"}]}`, stream))
				c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
				c.Set("gateway_effective_key", &apikey.APIKey{GroupID: testkit.GroupID()})
				var result *gatewayexecution.Observation
				var err error
				switch path {
				case "/v1/messages":
					result, err = executor.Exchange(c.Request.Context(), c, target, TextExchange{Source: protocol.ProtocolAnthropicMessages, Body: body, CacheKey: "", MappedModel: "codex-auto-review"})
				case "/v1/chat/completions":
					result, err = executor.Exchange(c.Request.Context(), c, target, TextExchange{Source: protocol.ProtocolOpenAIChatCompletions, Body: body, CacheKey: "", MappedModel: "codex-auto-review"})
				default:
					result, err = executor.Exchange(c.Request.Context(), c, target, TextExchange{Source: protocol.ProtocolOpenAIResponses, Body: body})
				}
				require.ErrorIs(t, err, pricing.ErrModelPricingUnavailable)
				require.Nil(t, result)
				require.Equal(t, http.StatusBadRequest, recorder.Code)
				require.Contains(t, recorder.Body.String(), admission.ModelPricingUnavailableMessage)
				if path != "/v1/messages" {
					require.Contains(t, recorder.Body.String(), "model_pricing_unavailable")
				}
			})
		}
	}
}

// TestAutoReviewConfiguredPriceForwardsAndBills supplies explicit review-model
// input, output and cache-read rates. It requires forwarding and the calculated
// cost from observed token buckets, separating cached input from ordinary input
// exactly once.
func TestAutoReviewConfiguredPriceForwardsAndBills(t *testing.T) {
	input, output, cache := 2e-7, 1.2e-6, 2e-8
	prices := textPricingFixture(t, pricing.ModelPricingEntry{Models: []string{"codex-auto-review"}, InputPrice: &input, OutputPrice: &output, CacheReadPrice: &cache})
	transport := &auxiliaryHTTPRecorder{resp: &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"id":"resp-review","object":"response","status":"completed","model":"codex-auto-review","output":[],"usage":{"input_tokens":95262,"output_tokens":50,"input_tokens_details":{"cached_tokens":92928}}}`))}}
	executor := &UnifiedTextExecutor{Pricing: prices, OpenAI: newResponsesFixture(responsesFixtureInputs{transport: transport})}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set("gateway_effective_key", &apikey.APIKey{GroupID: testkit.GroupID()})
	target := gatewayprovider.NewExecutionProvider(&provider.Record{ID: 1, Platform: "openai", Type: "apikey", Credentials: map[string]any{"api_key": "test-key"}})
	result, err := executor.Exchange(c.Request.Context(), c, target, TextExchange{Source: protocol.ProtocolOpenAIResponses, Body: []byte(`{"model":"codex-auto-review","input":"review"}`)})
	require.NoError(t, err)
	require.NotNil(t, transport.lastReq)
	require.NotNil(t, result)
	calculator := billing.NewCalculator(nil, billing.CalculatorOptions{})
	cost, err := calculator.CalculateCostUnified(billing.CostInput{Ctx: context.Background(), GroupID: testkit.GroupID(), Model: "codex-auto-review", Resolver: prices.Resolver, RateMultiplier: 1, Tokens: pricing.UsageTokens{InputTokens: result.Usage.InputTokens - result.Usage.CacheReadInputTokens, OutputTokens: result.Usage.OutputTokens, CacheReadTokens: result.Usage.CacheReadInputTokens}})
	require.NoError(t, err)
	require.InDelta(t, 0.00238536, cost.TotalCost, 1e-12)
}

// TestAPICostGuardRejectsBeforeForward exercises the API cost guard wired into
// UnifiedTextExecutor across Responses, Chat Completions, and Messages routes.
// Single-request cap rejections must stop before provider forwarding with 400
// request_cost_limit_exceeded without invoking any platform executor.
func TestAPICostGuardRejectsBeforeForward(t *testing.T) {
	input, output := 1e-3, 1e-3
	prices := textPricingFixture(t, pricing.ModelPricingEntry{
		Models:      []string{"expensive-model"},
		InputPrice:  &input,
		OutputPrice: &output,
	})
	settingsRuntime := billing.NewCostGuardSettingsRuntime(nil, nil)
	settingsRuntime.Publish(billing.APICostGuardSettings{
		Enabled:            true,
		MaxRequestCost:     0.5,
		OverdraftTolerance: 10,
		EstimateMultiplier: 1.0,
	})
	holdMgr := billing.NewCostHoldManager(nil, nil, 0, nil)
	guard := admission.NewAPICostGuard(holdMgr, settingsRuntime)

	executor := &UnifiedTextExecutor{Pricing: prices, CostGuard: guard}
	target := gatewayprovider.NewExecutionProvider(&provider.Record{ID: 1, Platform: "openai", Type: "apikey"})
	body := []byte(`{"model":"expensive-model","max_tokens":1000,"input":"` + strings.Repeat("a", 4000) + `"}`)

	for _, path := range []string{"/v1/responses", "/v1/chat/completions", "/v1/messages"} {
		t.Run(path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
			c.Set("gateway_effective_key", &apikey.APIKey{
				ID:      1,
				UserID:  7,
				GroupID: testkit.GroupID(),
				User:    &identity.User{ID: 7, Balance: 100},
			})

			var result *gatewayexecution.Observation
			var err error
			switch path {
			case "/v1/messages":
				result, err = executor.Exchange(c.Request.Context(), c, target, TextExchange{Source: protocol.ProtocolAnthropicMessages, Body: body, CacheKey: "", MappedModel: "expensive-model"})
			case "/v1/chat/completions":
				result, err = executor.Exchange(c.Request.Context(), c, target, TextExchange{Source: protocol.ProtocolOpenAIChatCompletions, Body: body, CacheKey: "", MappedModel: "expensive-model"})
			default:
				result, err = executor.Exchange(c.Request.Context(), c, target, TextExchange{Source: protocol.ProtocolOpenAIResponses, Body: body})
			}
			require.True(t, admission.IsAPICostRejected(err))
			require.ErrorIs(t, err, billing.ErrRequestCostLimitExceeded)
			require.Nil(t, result)
			require.Equal(t, http.StatusBadRequest, recorder.Code)
			require.Equal(t, "request_cost_limit_exceeded", gjson.Get(recorder.Body.String(), "error.code").String())
			require.Equal(t, "Estimated request cost (2.01 USD) exceeds the per-request limit (0.50 USD). Please shorten your conversation or use a less expensive model. No charges were incurred.", gjson.Get(recorder.Body.String(), "error.message").String())
		})
	}
}

// TestTextPricingGroupMappedHonorsUnmappedGroupAndReferencePricing exercises
// exact, wildcard, and reference-inherited price cards across requested,
// group-mapped, and upstream billing sources and all text protocols. It ensures
// an unmapped group stays on its group model instead of leaking a provider's
// upstream mapping, while truly unpriced targets are still rejected.
func TestTextPricingGroupMappedHonorsUnmappedGroupAndReferencePricing(t *testing.T) {
	exactInput, exactOutput := 3e-7, 9e-7
	calculator := testkit.Calculator(nil, map[string]*pricing.ModelPricing{
		"meta/muse-ember-1.1": {InputPricePerToken: 1e-6, OutputPricePerToken: 2e-6},
	})
	cards := []pricing.ModelPricingEntry{
		{
			Models:         []string{"muse-ember-1.1*"},
			BillingMode:    pricing.BillingModeToken,
			ReferenceModel: "meta/muse-ember-1.1",
		},
		{
			Models:         []string{"meta/muse-ember-1.1-free"},
			BillingMode:    pricing.BillingModeToken,
			ReferenceModel: "meta/muse-ember-1.1",
		},
		{
			Models:      []string{"muse-ember-1.1-exact"},
			BillingMode: pricing.BillingModeToken,
			InputPrice:  &exactInput,
			OutputPrice: &exactOutput,
		},
	}
	prices := &admission.ModelPricing{Resolver: testkit.ResolverWithCards(t, calculator, cards)}
	key := &apikey.APIKey{GroupID: testkit.GroupID()}
	protocols := []protocol.ProtocolID{
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolOpenAIResponses,
		protocol.ProtocolOpenAIChatCompletions,
		protocol.ProtocolResponsesWebSocket,
	}

	tests := []struct {
		name              string // billing-source and mapping scenario label
		requested         string // model after composite prefix and key redirect
		mapped            string // model after group mapping
		upstream          string // provider-mapped upstream model
		source            string // configured billing_model_source
		wantBillingModel  string // expected billing identity chosen by preflight
		wantPricingDenied bool   // true when preflight must reject as unpriced
	}{
		{
			name:             "wildcard reference with unmapped group and provider mapping",
			requested:        "muse-ember-1.1-free",
			mapped:           "muse-ember-1.1-free",
			upstream:         "meta/muse-ember-1.1:free",
			source:           routing.BillingModelSourceGroupMapped,
			wantBillingModel: "muse-ember-1.1-free",
		},
		{
			name:             "exact card with unmapped group and provider mapping",
			requested:        "muse-ember-1.1-exact",
			mapped:           "muse-ember-1.1-exact",
			upstream:         "meta/muse-ember-1.1:free",
			source:           routing.BillingModelSourceGroupMapped,
			wantBillingModel: "muse-ember-1.1-exact",
		},
		{
			name:             "vendor-prefixed model ID with unmapped group and provider mapping",
			requested:        "meta/muse-ember-1.1-free",
			mapped:           "meta/muse-ember-1.1-free",
			upstream:         "meta/muse-ember-1.1:free",
			source:           routing.BillingModelSourceGroupMapped,
			wantBillingModel: "meta/muse-ember-1.1-free",
		},
		{
			name:             "group mapping with provider mapping under group_mapped",
			requested:        "client-alias",
			mapped:           "muse-ember-1.1-free",
			upstream:         "meta/muse-ember-1.1:free",
			source:           routing.BillingModelSourceGroupMapped,
			wantBillingModel: "muse-ember-1.1-free",
		},
		{
			name:             "requested source with unmapped group and provider mapping",
			requested:        "muse-ember-1.1-free",
			mapped:           "muse-ember-1.1-free",
			upstream:         "meta/muse-ember-1.1:free",
			source:           routing.BillingModelSourceRequested,
			wantBillingModel: "muse-ember-1.1-free",
		},
		{
			name:              "requested source rejects unpriced client alias even when group mapped to priced model",
			requested:         "unpriced-alias",
			mapped:            "muse-ember-1.1-free",
			upstream:          "meta/muse-ember-1.1",
			source:            routing.BillingModelSourceRequested,
			wantBillingModel:  "unpriced-alias",
			wantPricingDenied: true,
		},
		{
			name:              "upstream source rejects unpriced upstream model",
			requested:         "muse-ember-1.1-free",
			mapped:            "muse-ember-1.1-free",
			upstream:          "meta/muse-ember-1.1:free",
			source:            routing.BillingModelSourceUpstream,
			wantBillingModel:  "meta/muse-ember-1.1:free",
			wantPricingDenied: true,
		},
		{
			name:             "upstream source accepts priced upstream model",
			requested:        "unpriced-alias",
			mapped:           "unpriced-alias",
			upstream:         "meta/muse-ember-1.1",
			source:           routing.BillingModelSourceUpstream,
			wantBillingModel: "meta/muse-ember-1.1",
		},
		{
			name:              "truly unpriced model rejected under group_mapped",
			requested:         "unpriced-model",
			mapped:            "unpriced-model",
			upstream:          "meta/muse-ember-1.1",
			source:            routing.BillingModelSourceGroupMapped,
			wantBillingModel:  "unpriced-model",
			wantPricingDenied: true,
		},
	}

	for _, tc := range tests {
		for _, sourceProto := range protocols {
			t.Run(fmt.Sprintf("%s/%s", tc.name, sourceProto), func(t *testing.T) {
				record := &provider.Record{
					ID:       3782,
					Platform: capability.PlatformOpenAI,
					Type:     "apikey",
					Credentials: map[string]any{
						"model_mapping": map[string]any{tc.mapped: tc.upstream},
					},
				}
				mapping := routing.GroupMappingResult{
					MappedModel:        tc.mapped,
					Mapped:             tc.mapped != tc.requested,
					BillingModelSource: tc.source,
				}
				plan := routing.Plan(routing.PlanInput{
					GroupID:        key.GroupID,
					ClientProtocol: sourceProto,
					RequestedModel: tc.requested,
					GroupMapping:   mapping,
				})
				ctx := requeststate.WithClientProtocol(context.Background(), sourceProto)
				ctx = requeststate.WithRoutePlan(ctx, plan)
				billingModel, resolved, err := ResolveTextModelPricing(
					ctx, prices, key, gatewayprovider.NewExecutionProvider(record),
					tc.requested, tc.mapped, nil, sourceProto,
				)
				require.Equal(t, tc.wantBillingModel, billingModel)
				if tc.wantPricingDenied {
					require.ErrorIs(t, err, admission.ErrModelPricingRejected)
					require.ErrorIs(t, err, pricing.ErrModelPricingUnavailable)
					require.Nil(t, resolved)
					return
				}
				require.NoError(t, err)
				require.NotNil(t, resolved)
			})
		}
	}
}

// TestCompositeAndOrdinaryKeyPricingPreflightAndBillingConsistency runs
// ordinary and composite API keys through composite prefix stripping, route
// planning, cross-protocol Messages-to-Responses and native Responses execution,
// and final usage billing calculation. It confirms preflight and settlement use
// the same unprefixed group model while preserving composite client telemetry,
// vendor prefixes inside model IDs, and unpriced-model rejection.
func TestCompositeAndOrdinaryKeyPricingPreflightAndBillingConsistency(t *testing.T) {
	calculator := testkit.Calculator(nil, map[string]*pricing.ModelPricing{
		"meta/muse-ember-1.1": {InputPricePerToken: 1e-6, OutputPricePerToken: 2e-6},
	})
	prices := &admission.ModelPricing{
		Resolver: testkit.ResolverWithCards(t, calculator, []pricing.ModelPricingEntry{
			{
				Models:         []string{"muse-ember-1.1*"},
				BillingMode:    pricing.BillingModeToken,
				ReferenceModel: "meta/muse-ember-1.1",
			},
			{
				Models:         []string{"meta/muse-ember-1.1-*"},
				BillingMode:    pricing.BillingModeToken,
				ReferenceModel: "meta/muse-ember-1.1",
			},
		}),
	}
	groupID := *testkit.GroupID()
	group := &routing.Group{ID: groupID, Name: "Meta", RateMultiplier: 1}

	cases := []struct {
		name              string              // key, model, and protocol scenario label
		isComposite       bool                // enable composite prefix stripping
		prefix            string              // composite group prefix
		clientModel       string              // raw client model in request body
		wantInternalModel string              // unprefixed internal model for routing and billing
		upstreamModel     string              // provider-mapped upstream model
		sourceProtocol    protocol.ProtocolID // inbound HTTP protocol
		wantRejected      bool                // true when unpriced model must fail preflight
	}{
		{
			name:              "ordinary key messages to responses",
			clientModel:       "muse-ember-1.1-free",
			wantInternalModel: "muse-ember-1.1-free",
			upstreamModel:     "meta/muse-ember-1.1:free",
			sourceProtocol:    protocol.ProtocolAnthropicMessages,
		},
		{
			name:              "composite key messages to responses",
			isComposite:       true,
			prefix:            "meta",
			clientModel:       "meta/muse-ember-1.1-free",
			wantInternalModel: "muse-ember-1.1-free",
			upstreamModel:     "meta/muse-ember-1.1:free",
			sourceProtocol:    protocol.ProtocolAnthropicMessages,
		},
		{
			name:              "composite key same protocol responses",
			isComposite:       true,
			prefix:            "meta",
			clientModel:       "meta/muse-ember-1.1-free",
			wantInternalModel: "muse-ember-1.1-free",
			upstreamModel:     "meta/muse-ember-1.1:free",
			sourceProtocol:    protocol.ProtocolOpenAIResponses,
		},
		{
			name:              "composite key preserves vendor prefix inside model ID",
			isComposite:       true,
			prefix:            "openrouter",
			clientModel:       "openrouter/meta/muse-ember-1.1-free",
			wantInternalModel: "meta/muse-ember-1.1-free",
			upstreamModel:     "meta/muse-ember-1.1:free",
			sourceProtocol:    protocol.ProtocolAnthropicMessages,
		},
		{
			name:              "composite key truly unpriced model still rejected",
			isComposite:       true,
			prefix:            "meta",
			clientModel:       "meta/unpriced-model",
			wantInternalModel: "unpriced-model",
			upstreamModel:     "meta/muse-ember-1.1",
			sourceProtocol:    protocol.ProtocolAnthropicMessages,
			wantRejected:      true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := "/v1/responses"
			rawBody := fmt.Sprintf(`{"model":%q,"input":"hello"}`, tc.clientModel)
			if tc.sourceProtocol == protocol.ProtocolAnthropicMessages {
				path = "/v1/messages"
				rawBody = fmt.Sprintf(`{"model":%q,"max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`, tc.clientModel)
			}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(rawBody))
			c.Request.Header.Set("Content-Type", "application/json")

			key := &apikey.APIKey{ID: 11202, GroupID: &groupID, Group: group}
			if tc.isComposite {
				compositeKey := &apikey.APIKey{
					ID:          11202,
					IsComposite: true,
					CompositeGroups: []apikey.APIKeyCompositeGroup{{
						GroupID:          groupID,
						Prefix:           tc.prefix,
						NormalizedPrefix: strings.ToLower(tc.prefix),
					}},
				}
				extracted, err := gatewayhttp.CompositeModelFromRequest(c.Request)
				require.NoError(t, err)
				require.Equal(t, tc.clientModel, extracted)
				binding, actualModel, err := compositeKey.ResolveCompositeModel(extracted)
				require.NoError(t, err)
				require.Equal(t, groupID, binding.GroupID)
				require.Equal(t, tc.wantInternalModel, actualModel)
				require.NoError(t, gatewayhttp.RewriteCompositeRequestModel(c.Request, actualModel))
				gatewayhttp.SetCompositeModelContext(c, extracted, actualModel)
			}

			body, err := gatewayhttp.ReadAndRestoreRequestBody(c.Request)
			require.NoError(t, err)
			reqModel := gjson.GetBytes(body, "model").String()
			require.Equal(t, tc.wantInternalModel, reqModel)

			mapping := routing.GroupMappingResult{
				MappedModel:        reqModel,
				Mapped:             false,
				PricingConfigID:    23,
				BillingModelSource: routing.BillingModelSourceGroupMapped,
			}
			ctx := requeststate.WithClientProtocol(c.Request.Context(), tc.sourceProtocol)
			ctx = requeststate.WithRoutePlan(ctx, routing.Plan(routing.PlanInput{
				Group:          group,
				GroupID:        &groupID,
				ClientProtocol: tc.sourceProtocol,
				RequestedModel: reqModel,
				GroupMapping:   mapping,
			}))
			c.Request = c.Request.WithContext(ctx)
			c.Set("gateway_effective_key", key)

			upstreamResp := fmt.Sprintf(`{"id":"resp-1","object":"response","status":"completed","model":%q,"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1000,"output_tokens":500}}`, tc.upstreamModel)
			upstreamContentType := "application/json"
			if tc.sourceProtocol == protocol.ProtocolAnthropicMessages {
				upstreamContentType = "text/event-stream"
				upstreamResp = fmt.Sprintf(
					"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp-1\",\"object\":\"response\",\"status\":\"in_progress\",\"model\":%q}}\n\n"+
						"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n"+
						"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":%s}\n\n",
					tc.upstreamModel,
					upstreamResp,
				)
			}
			transport := &auxiliaryHTTPRecorder{
				resp: &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{upstreamContentType}},
					Body:       io.NopCloser(strings.NewReader(upstreamResp)),
				},
			}
			executor := &UnifiedTextExecutor{
				Pricing: prices,
				OpenAI:  newResponsesFixture(responsesFixtureInputs{transport: transport}),
			}
			target := gatewayprovider.NewExecutionProvider(&provider.Record{
				ID:       3782,
				Platform: capability.PlatformOpenAI,
				Type:     "apikey",
				Credentials: map[string]any{
					"api_key":                     "test-key",
					provider.UpstreamProtocolsKey: []string{"openai_responses"},
					"model_mapping":               map[string]any{tc.wantInternalModel: tc.upstreamModel},
					"model_whitelist":             []string{tc.upstreamModel},
				},
			})

			var result *gatewayexecution.Observation
			if tc.sourceProtocol == protocol.ProtocolAnthropicMessages {
				result, err = executor.Exchange(ctx, c, target, TextExchange{Source: protocol.ProtocolAnthropicMessages, Body: body, CacheKey: "", MappedModel: reqModel})
			} else {
				result, err = executor.Exchange(ctx, c, target, TextExchange{Source: protocol.ProtocolOpenAIResponses, Body: body})
			}

			if tc.wantRejected {
				require.ErrorIs(t, err, admission.ErrModelPricingRejected)
				require.Nil(t, result)
				require.Nil(t, transport.lastReq)
				require.Equal(t, http.StatusBadRequest, recorder.Code)
				require.Contains(t, recorder.Body.String(), admission.ModelPricingUnavailableMessage)
				return
			}

			require.NoError(t, err)
			require.NotNil(t, result)
			require.NotNil(t, transport.lastReq)
			require.Equal(t, tc.upstreamModel, gjson.GetBytes(transport.lastBody, "model").String())
			if tc.isComposite {
				require.Equal(t, tc.clientModel, c.Request.Context().Value(telemetry.ClientModel))
				require.Contains(t, recorder.Body.String(), tc.clientModel)
			}

			// Verify preflight and final usage billing resolve the exact same billing
			// model and reference-inherited price.
			preflightModel, _, err := ResolveTextModelPricing(ctx, prices, key, target, reqModel, reqModel, nil, tc.sourceProtocol)
			require.NoError(t, err)
			finalBillingModel := completion.OpenAIUsageBillingModel(
				&completion.Result{
					Model:         result.Model,
					BillingModel:  result.BillingModel,
					UpstreamModel: result.UpstreamModel,
				},
				mapping.ToUsageFields(reqModel, result.UpstreamModel),
			)
			require.Equal(t, tc.wantInternalModel, preflightModel)
			require.Equal(t, preflightModel, finalBillingModel)

			cost, err := calculator.CalculateCostUnified(billing.CostInput{
				Ctx:            context.Background(),
				GroupID:        &groupID,
				Model:          finalBillingModel,
				Resolver:       prices.Resolver,
				RateMultiplier: 1,
				Tokens: pricing.UsageTokens{
					InputTokens:  result.Usage.InputTokens,
					OutputTokens: result.Usage.OutputTokens,
				},
			})
			require.NoError(t, err)
			require.InDelta(t, 0.002, cost.TotalCost, 1e-12)
		})
	}
}

// TestUnifiedTextExecutorGenerateContent_IgnoresBodyModelAndAlignsProviderMappedBilling
// exercises converted Gemini GenerateContent execution when the request body
// carries a stray top-level model field and the group relies on provider-level
// model_mapping without custom PricingConfig. Preflight pricing, wire
// modelVersion, result.Model, and OpenAIUsageBillingModel settlement must all
// honor the URL and provider-mapped models rather than the stray body field.
func TestUnifiedTextExecutorGenerateContent_IgnoresBodyModelAndAlignsProviderMappedBilling(t *testing.T) {
	calculator := testkit.Calculator(nil, map[string]*pricing.ModelPricing{
		"gpt-5.4": {InputPricePerToken: 1e-6, OutputPricePerToken: 2e-6},
	})
	prices := &admission.ModelPricing{Resolver: testkit.ResolverWithCards(t, calculator, nil)}
	groupID := int64(99)
	key := &apikey.APIKey{ID: 7, GroupID: &groupID}

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-alias:generateContent", nil)

	mapping := routing.GroupMappingResult{
		MappedModel: "gemini-alias",
		Mapped:      false,
	}
	ctx := requeststate.WithClientProtocol(c.Request.Context(), protocol.ProtocolGeminiGenerateContent)
	ctx = requeststate.WithRoutePlan(ctx, routing.Plan(routing.PlanInput{
		GroupID:        &groupID,
		ClientProtocol: protocol.ProtocolGeminiGenerateContent,
		RequestedModel: "gemini-alias",
		GroupMapping:   mapping,
	}))
	c.Request = c.Request.WithContext(ctx)
	c.Set("gateway_effective_key", key)

	completedJSON := `{"id":"resp-gem-1","object":"response","status":"completed","model":"gpt-5.4","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"pong"}]}],"usage":{"input_tokens":100,"output_tokens":50}}`
	upstreamSSE := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp-gem-1\",\"object\":\"response\",\"status\":\"in_progress\",\"model\":\"gpt-5.4\"}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"pong\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + completedJSON + "}\n\n"
	transport := &auxiliaryHTTPRecorder{
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(upstreamSSE)),
		},
	}
	executor := &UnifiedTextExecutor{
		Pricing: prices,
		OpenAI:  newResponsesFixture(responsesFixtureInputs{transport: transport}),
	}
	target := gatewayprovider.NewExecutionProvider(&provider.Record{
		ID:       3991,
		Platform: capability.PlatformOpenAI,
		Type:     "apikey",
		Credentials: map[string]any{
			"api_key":                     "test-key",
			provider.UpstreamProtocolsKey: []string{"openai_responses"},
			"model_mapping":               map[string]any{"gemini-alias": "gpt-5.4"},
			"model_whitelist":             []string{"gpt-5.4"},
		},
	})

	// Stray "model":"unpriced-bogus-model" in the JSON body must not cause checkPricing to reject or misbill.
	body := []byte(`{"model":"unpriced-bogus-model","contents":[{"role":"user","parts":[{"text":"ping"}]}]}`)
	result, err := executor.Exchange(ctx, c, target, TextExchange{Source: protocol.ProtocolGeminiGenerateContent, Body: body, CacheKey: "", ClientModel: "gemini-alias", MappedModel: "gemini-alias", Stream: false})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "gpt-5.4", gjson.GetBytes(transport.lastBody, "model").String())
	require.Equal(t, "gemini-alias", gjson.GetBytes(recorder.Body.Bytes(), "modelVersion").String())
	require.Equal(t, "gemini-alias", result.Model)

	preflightModel, _, err := ResolveTextModelPricing(ctx, prices, key, target, "gemini-alias", "gemini-alias", nil, protocol.ProtocolGeminiGenerateContent)
	require.NoError(t, err)
	finalBillingModel := completion.OpenAIUsageBillingModel(
		&completion.Result{
			Model:         result.Model,
			BillingModel:  result.BillingModel,
			UpstreamModel: result.UpstreamModel,
		},
		mapping.ToUsageFields("gemini-alias", result.UpstreamModel),
	)
	require.Equal(t, "gpt-5.4", preflightModel)
	require.Equal(t, preflightModel, finalBillingModel)
}

// TestAPICostRejectionProtocols exercises JSON and heartbeat-committed SSE
// with actual admission failures. A second presentation must produce no bytes.
func TestAPICostRejectionProtocols(t *testing.T) {
	fixture := pricingHoldFixture{}
	elig := billing.NewEligibility(fixture, nil, nil, func() billing.EligibilityOptions { return billing.EligibilityOptions{} }, nil)
	settings := billing.NewCostGuardSettingsRuntime(nil, nil)
	guard := admission.NewAPICostGuard(billing.NewCostHoldManager(fixture, elig, 0, nil), settings)
	for _, tc := range []struct {
		mode, code string  // requested funding and public reason
		cap, limit float64 // single-request and grant ceilings
		status     int     // intended HTTP status
	}{
		{"auto", "request_cost_limit_exceeded", 5, 0, 400},
		{"balance", "insufficient_estimated_quota", 0, 0, 403},
		{"subscription", "insufficient_subscription_quota", 0, 5, 403},
		{"subscription", "concurrent_quota_exceeded", 0, 12, 429},
	} {
		settings.Publish(billing.APICostGuardSettings{Enabled: true, MaxRequestCost: tc.cap, EstimateMultiplier: 1, BalanceUnitName: "Points"})
		key := &apikey.APIKey{UserID: 7, BillingMode: tc.mode}
		grant := &billing.UserSubscription{ID: 3, UserID: 7, ExpiresAt: time.Now().Add(time.Hour), MonthlyLimitUSD: &tc.limit}
		price := &pricing.ResolvedPricing{Mode: pricing.BillingModePerRequest, DefaultPerRequestPrice: 10, DefaultPerRequestPricePresent: true}
		err := CheckGenerationCost(t.Context(), guard, nil, nil, protocol.ProtocolOpenAIResponses, admission.APICostGuardInput{RequestID: "request", Key: key, Subscription: grant, ResolvedPricing: price, BillingModel: "flat"})
		var denial *admission.APICostRejection
		require.ErrorAs(t, err, &denial)
		require.True(t, strings.HasSuffix(denial.Message, "No charges were incurred."))
		if tc.status == 429 {
			require.Contains(t, denial.Message, "Currently available: 7.00 Points.")
		}
		for _, route := range []struct {
			source protocol.ProtocolID // actual inbound protocol
			path   string              // request path
		}{
			{protocol.ProtocolOpenAIChatCompletions, "/v1/chat/completions"},
			{protocol.ProtocolOpenAIResponses, "/v1/responses"},
			{protocol.ProtocolAnthropicMessages, "/v1/messages"},
			{protocol.ProtocolGeminiGenerateContent, "/v1beta/models/m:streamGenerateContent"},
		} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s%s/stream=%v", tc.code, route.path, stream), func(t *testing.T) {
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, route.path, nil)
					if stream {
						c.Header("Content-Type", "text/event-stream")
						c.Writer.Flush()
					}
					gatewayhttp.WriteAPICostRejectedError(c, route.source, err)
					gatewayhttp.WriteAPICostRejectedError(c, route.source, err)
					body := rec.Body.String()
					require.Equal(t, 1, strings.Count(body, "No charges were incurred."))
					field := "error"
					if stream {
						require.Equal(t, http.StatusOK, rec.Code)
						if route.source == protocol.ProtocolOpenAIResponses {
							require.Contains(t, body, "event: response.failed")
							field = "response.error"
						} else if route.source != protocol.ProtocolGeminiGenerateContent {
							require.Contains(t, body, "event: error")
						}
						_, data, ok := strings.Cut(body, "data: ")
						require.True(t, ok)
						body = strings.TrimSpace(data)
					} else {
						require.Equal(t, tc.status, rec.Code)
					}
					require.True(t, gjson.Valid(body))
					require.Equal(t, denial.Message, gjson.Get(body, field+".message").String())
					if route.source == protocol.ProtocolGeminiGenerateContent {
						require.Equal(t, int64(tc.status), gjson.Get(body, "error.code").Int())
						require.Equal(t, httpx.HTTPStatusToGoogleStatus(tc.status), gjson.Get(body, "error.status").String())
						require.Equal(t, strings.ToUpper(tc.code), gjson.Get(body, "error.details.0.reason").String())
						require.Equal(t, tc.code, gjson.Get(body, "error.details.0.metadata.code").String())
					} else {
						require.Equal(t, tc.code, gjson.Get(body, field+".code").String())
						if route.source == protocol.ProtocolAnthropicMessages {
							require.Equal(t, "error", gjson.Get(body, "type").String())
						}
					}
				})
			}
		}
	}
}

// TestCheckAPICostGuardResolvesServiceTierViaPolicy verifies that cost guard
// resolves the effective service tier through tierpolicy.Resolve (and Anthropic
// Fast Mode policy) rather than trusting raw JSON service_tier or speed fields.
func TestCheckAPICostGuardResolvesServiceTierViaPolicy(t *testing.T) {
	fastMult := 2.0
	ultraMult := 6.0
	resolved := &pricing.ResolvedPricing{
		Mode: pricing.BillingModeToken,
		BasePricing: &pricing.ModelPricing{
			InputPricePerToken:  1.0,
			OutputPricePerToken: 0,
			SupportsServiceTier: true,
			FastMultiplier:      &fastMult,
			UltrafastMultiplier: &ultraMult,
		},
		SupportsServiceTier: true,
	}
	openAITarget := &gatewayprovider.ExecutionProvider{
		Record: provider.Record{Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey},
	}
	anthropicTarget := &gatewayprovider.ExecutionProvider{
		Record: provider.Record{Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeAPIKey},
	}

	t.Run("force_priority upgrades body without service_tier", func(t *testing.T) {
		group := &routing.Group{ID: 1, Status: routing.StatusActive, Hydrated: true, OpenAIFastPolicy: routing.GroupOpenAIFastPolicyForcePriority}
		ctx := requeststate.WithGroup(t.Context(), group)
		tier := resolveEstimatedServiceTier(ctx, &apikey.APIKey{Group: group}, openAITarget, protocol.ProtocolOpenAIResponses, "", resolved, "gpt-5", []byte(`{}`))
		require.Equal(t, "priority", tier)
	})

	t.Run("force_off strips raw priority service_tier", func(t *testing.T) {
		group := &routing.Group{ID: 2, Status: routing.StatusActive, Hydrated: true, OpenAIFastPolicy: routing.GroupOpenAIFastPolicyForceOff}
		ctx := requeststate.WithGroup(t.Context(), group)
		tier := resolveEstimatedServiceTier(ctx, &apikey.APIKey{Group: group}, openAITarget, protocol.ProtocolOpenAIResponses, "", resolved, "gpt-5", []byte(`{"service_tier":"priority"}`))
		require.Empty(t, tier)
	})

	t.Run("downgrade clamps disallowed ultrafast to priority", func(t *testing.T) {
		allowed := []string{"priority"}
		group := &routing.Group{
			ID:                         3,
			Status:                     routing.StatusActive,
			Hydrated:                   true,
			OpenAIFastPolicy:           routing.GroupOpenAIFastPolicyFollowRequest,
			OpenAIFastAllowedTiers:     allowed,
			OpenAIFastDisallowedAction: routing.GroupOpenAIFastDisallowedActionDowngrade,
		}
		ctx := requeststate.WithGroup(t.Context(), group)
		tier := resolveEstimatedServiceTier(ctx, &apikey.APIKey{Group: group}, openAITarget, protocol.ProtocolOpenAIResponses, "", resolved, "gpt-5", []byte(`{"service_tier":"ultrafast"}`))
		require.Equal(t, "priority", tier)
	})

	t.Run("key force_ultrafast enables ultrafast when supported", func(t *testing.T) {
		group := &routing.Group{ID: 4, Status: routing.StatusActive, Hydrated: true, OpenAIFastPolicy: routing.GroupOpenAIFastPolicyFollowRequest, OpenAIFastAllowedTiers: []string{"priority", "ultrafast"}}
		ctx := apikey.WithFastModePolicy(requeststate.WithGroup(t.Context(), group), apikey.APIKeyFastModePolicyForceUltrafast)
		tier := resolveEstimatedServiceTier(ctx, &apikey.APIKey{Group: group, FastModePolicy: apikey.APIKeyFastModePolicyForceUltrafast}, openAITarget, protocol.ProtocolOpenAIResponses, "", resolved, "gpt-5", []byte(`{}`))
		require.Equal(t, "ultrafast", tier)
	})

	t.Run("anthropic filter strips raw speed and force_fast enables fast", func(t *testing.T) {
		filterGroup := &routing.Group{ID: 5, Status: routing.StatusActive, Hydrated: true, AnthropicFastPolicy: routing.GroupAnthropicFastPolicyFilter}
		ctx := requeststate.WithGroup(t.Context(), filterGroup)
		require.Empty(t, resolveEstimatedServiceTier(ctx, &apikey.APIKey{Group: filterGroup}, anthropicTarget, protocol.ProtocolAnthropicMessages, "", resolved, "claude-opus-4-8", []byte(`{"speed":"fast"}`)))

		forceGroup := &routing.Group{ID: 6, Status: routing.StatusActive, Hydrated: true, AnthropicFastPolicy: routing.GroupAnthropicFastPolicyForceFast}
		ctx = requeststate.WithGroup(t.Context(), forceGroup)
		require.Equal(t, "fast", resolveEstimatedServiceTier(ctx, &apikey.APIKey{Group: forceGroup}, anthropicTarget, protocol.ProtocolAnthropicMessages, "", resolved, "claude-opus-4-8", []byte(`{}`)))
	})
}
