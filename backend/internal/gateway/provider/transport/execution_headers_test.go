package transport

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/modeltrace"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/team"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// execution_headers_test.go verifies request-context variable extraction, team
// versus personal identity separation, synthetic OAuth email suppression,
// fallback group precedence, and DeepSeek per-user digest injection on gateway
// execution targets. Test cases cover pre-redirect client models, effort-scoped
// provider mappings, and per-provider HMAC isolation without external storage
// dependencies.

// TestApplyExecutionHeadersPopulatesTeamAndRoutingVariables builds a team-key
// context with a fallback group, route plan, client IP, and telemetry request
// ID. Applying execution headers must populate all 20 variables with distinct
// acting-member and team-owner identities while isolating hashes per provider.
func TestApplyExecutionHeadersPopulatesTeamAndRoutingVariables(t *testing.T) {
	teamID := int64(9)
	initialGroupID := int64(2)
	fallbackGroupID := int64(5)
	hashKey := apikey.DeriveHeaderIdentityHashKey("unit-test-jwt-secret-32-bytes-long!!")

	keyRecord := &apikey.APIKey{
		ID:      108,
		UserID:  42,
		TeamID:  &teamID,
		GroupID: &initialGroupID,
		Name:    "team-backend-key",
		Status:  apikey.StatusAPIKeyActive,
		User: &identity.User{
			ID:       10,
			Email:    "owner@example.com",
			Username: "team-owner",
			Status:   identity.StatusActive,
		},
		ActorUser: &identity.User{
			ID:       42,
			Email:    "member@example.com",
			Username: "team-member",
			Status:   identity.StatusActive,
		},
		Team: &team.Team{
			ID:     teamID,
			Name:   "Core Platform",
			Status: team.TeamStatusActive,
		},
		Group: &routing.Group{
			ID:     initialGroupID,
			Name:   "initial-group",
			Status: routing.StatusActive,
		},
	}

	access := apikey.NewTaskAccessSnapshot(42, 108, &initialGroupID, hashKey)
	access.OwnerUserID = 42
	access.PayerUserID = 10
	access.ActorUserID = 42
	access.TeamID = &teamID
	access.ClientIP = "203.0.113.25"

	ctx := apikey.WithAccessSnapshot(context.Background(), access)
	ctx = apikey.WithRuntimeAPIKey(ctx, keyRecord)
	ctx = context.WithValue(ctx, telemetry.RequestID, "req_abc123")

	fallbackGroup := &routing.Group{
		ID:     fallbackGroupID,
		Name:   "fallback-pro",
		Status: routing.StatusActive,
		RoutingPolicy: accessview.GroupRoutingPolicy{
			Enabled:      true,
			ModelMapping: map[string]string{"claude-sonnet-4-5": "claude-sonnet-4-5-20250929"},
		},
	}
	plan := routing.Plan(routing.PlanInput{
		Group:          fallbackGroup,
		ClientProtocol: protocol.ProtocolAnthropicMessages,
		RequestedModel: "claude-sonnet-4-5",
		GroupMapping: routing.GroupMappingResult{
			MappedModel: "claude-sonnet-4-5-20250929",
			Mapped:      true,
		},
	})
	ctx = requeststate.WithGroup(ctx, fallbackGroup)
	ctx = requeststate.WithClientProtocol(ctx, protocol.ProtocolAnthropicMessages)
	ctx = requeststate.WithRoutePlan(ctx, plan)

	target := gatewayprovider.NewExecutionProvider(&providercore.Record{
		ID:       15,
		Name:     "relay-tokyo",
		Platform: capability.PlatformAnthropic,
		Type:     capability.ProviderTypeAPIKey,
		Status:   providercore.StatusActive,
		Credentials: map[string]any{
			"api_key":                 "sk-ant-fixture",
			"header_override_enabled": true,
			"model_mapping":           map[string]any{"claude-sonnet-4-5-20250929": "upstream-sonnet-v4"},
			"header_overrides": map[string]any{
				"x-end-user-id":   "{{user.id}}",
				"x-end-user-hash": "{{user.hash}}",
				"x-user-name":     "{{user.username}}",
				"x-user-email":    "{{user.email}}",
				"x-payer-id":      "{{payer.id}}",
				"x-payer-hash":    "{{payer.hash}}",
				"x-team-id":       "{{team.id}}",
				"x-team-hash":     "{{team.hash}}",
				"x-team-name":     "{{team.name}}",
				"x-key-id":        "{{api_key.id}}",
				"x-key-hash":      "{{api_key.hash}}",
				"x-key-name":      "{{api_key.name}}",
				"x-group-id":      "{{group.id}}",
				"x-group-name":    "{{group.name}}",
				"x-req-id":        "{{request.id}}",
				"x-client-ip":     "{{client.ip}}",
				"x-model-req":     "{{model.requested}}",
				"x-model-up":      "{{model.upstream}}",
				"x-provider-id":   "{{provider.id}}",
				"x-provider-name": "{{provider.name}}",
			},
		},
	})

	headers := make(http.Header)
	ApplyExecutionHeaders(ctx, target, headers)

	require.Equal(t, "42", anthropic.GetHeaderRaw(headers, "x-end-user-id"))
	require.Len(t, anthropic.GetHeaderRaw(headers, "x-end-user-hash"), 32)
	require.Equal(t, "team-member", anthropic.GetHeaderRaw(headers, "x-user-name"))
	require.Equal(t, "member@example.com", anthropic.GetHeaderRaw(headers, "x-user-email"))
	require.Equal(t, "10", anthropic.GetHeaderRaw(headers, "x-payer-id"))
	require.Len(t, anthropic.GetHeaderRaw(headers, "x-payer-hash"), 32)
	require.NotEqual(t, anthropic.GetHeaderRaw(headers, "x-end-user-hash"), anthropic.GetHeaderRaw(headers, "x-payer-hash"))
	require.Equal(t, "9", anthropic.GetHeaderRaw(headers, "x-team-id"))
	require.Len(t, anthropic.GetHeaderRaw(headers, "x-team-hash"), 32)
	require.Equal(t, "Core Platform", anthropic.GetHeaderRaw(headers, "x-team-name"))
	require.Equal(t, "108", anthropic.GetHeaderRaw(headers, "x-key-id"))
	require.Len(t, anthropic.GetHeaderRaw(headers, "x-key-hash"), 32)
	require.Equal(t, "team-backend-key", anthropic.GetHeaderRaw(headers, "x-key-name"))
	require.Equal(t, "5", anthropic.GetHeaderRaw(headers, "x-group-id"))
	require.Equal(t, "fallback-pro", anthropic.GetHeaderRaw(headers, "x-group-name"))
	require.Equal(t, "req_abc123", anthropic.GetHeaderRaw(headers, "x-req-id"))
	require.Equal(t, "203.0.113.25", anthropic.GetHeaderRaw(headers, "x-client-ip"))
	require.Equal(t, "claude-sonnet-4-5", anthropic.GetHeaderRaw(headers, "x-model-req"))
	require.Equal(t, "upstream-sonnet-v4", anthropic.GetHeaderRaw(headers, "x-model-up"))
	require.Equal(t, "15", anthropic.GetHeaderRaw(headers, "x-provider-id"))
	require.Equal(t, "relay-tokyo", anthropic.GetHeaderRaw(headers, "x-provider-name"))

	// Switching to another provider ID must produce a distinct user hash.
	otherTarget := gatewayprovider.NewExecutionProvider(&target.Record)
	otherTarget.Record.ID = 16
	otherHeaders := make(http.Header)
	ApplyExecutionHeaders(ctx, otherTarget, otherHeaders)
	require.NotEqual(t, anthropic.GetHeaderRaw(headers, "x-end-user-hash"), anthropic.GetHeaderRaw(otherHeaders, "x-end-user-hash"))
}

// TestBuildExecutionHeaderVarsSuppressesSyntheticEmailAndTeamOnPersonalKey
// supplies a personal API key whose user carries a WeChat synthetic email.
// Variable extraction must omit user.email and all team.* keys while keeping
// personal user, payer, and key identifiers populated.
func TestBuildExecutionHeaderVarsSuppressesSyntheticEmailAndTeamOnPersonalKey(t *testing.T) {
	groupID := int64(3)
	keyRecord := &apikey.APIKey{
		ID:      55,
		UserID:  77,
		GroupID: &groupID,
		Name:    "personal-key",
		Status:  apikey.StatusAPIKeyActive,
		User: &identity.User{
			ID:       77,
			Email:    "wechat-openid@wechat-connect.invalid",
			Username: "wx_user",
			Status:   identity.StatusActive,
		},
	}
	access := apikey.NewTaskAccessSnapshot(77, 55, &groupID, nil)
	ctx := apikey.WithAccessSnapshot(context.Background(), access)
	ctx = apikey.WithRuntimeAPIKey(ctx, keyRecord)

	target := gatewayprovider.NewExecutionProvider(&providercore.Record{
		ID:       4,
		Name:     "gemini-relay",
		Platform: capability.PlatformGemini,
		Type:     capability.ProviderTypeAPIKey,
		Credentials: map[string]any{
			"header_override_enabled": true,
			"header_overrides": map[string]any{
				"x-end-user-id": "{{user.id}}",
				"x-email":       "{{user.email}}",
				"x-team":        "team-{{team.id}}",
			},
		},
	})

	vars := BuildExecutionHeaderVars(ctx, target, "gemini-2.5-pro")
	require.Equal(t, "77", vars[egress.HeaderVarUserID])
	require.Equal(t, "77", vars[egress.HeaderVarPayerID])
	require.Equal(t, "wx_user", vars[egress.HeaderVarUserUsername])
	require.Empty(t, vars[egress.HeaderVarUserEmail])
	require.Empty(t, vars[egress.HeaderVarTeamID])
	require.Equal(t, "gemini-2.5-pro", vars[egress.HeaderVarModelUpstream])

	headers := make(http.Header)
	BindExecutionHeadersWithModel(ctx, target, "gemini-2.5-pro")(headers)
	require.Equal(t, "77", anthropic.GetHeaderRaw(headers, "x-end-user-id"))
	require.Empty(t, anthropic.GetHeaderRaw(headers, "x-email"))
	require.Empty(t, anthropic.GetHeaderRaw(headers, "x-team"))
}

// TestBuildExecutionHeaderVarsPreservesPreRedirectClientModelAndEffortMapping
// combines composite-prefix telemetry, API-key redirect traces, and a
// post-redirect RoutePlan carrying high reasoning effort. Variable resolution
// must report the caller's original pre-redirect model in model.requested while
// resolving effort_model_mapping into model.upstream.
func TestBuildExecutionHeaderVarsPreservesPreRedirectClientModelAndEffortMapping(t *testing.T) {
	group := &routing.Group{
		ID:     12,
		Name:   "enterprise",
		Status: routing.StatusActive,
	}
	trace := modeltrace.NewAPIKeyModelRedirectTrace("vip/my-alias", "my-alias", "gpt-5")
	ctx := modeltrace.WithContext(context.Background(), trace)
	ctx = WithClientModelIfAbsent(ctx, "vip/my-alias")
	ctx = WithClientModelIfAbsent(ctx, "later-stage-must-not-overwrite")

	plan := routing.Plan(routing.PlanInput{
		Group:          group,
		ClientProtocol: protocol.ProtocolOpenAIResponses,
		RequestedModel: "gpt-5",
		GroupMapping: routing.GroupMappingResult{
			MappedModel: "gpt-5-group",
			Mapped:      true,
		},
	}).WithReasoningEffort("high")
	ctx = requeststate.WithGroup(ctx, group)
	ctx = requeststate.WithRoutePlan(ctx, plan)

	target := gatewayprovider.NewExecutionProvider(&providercore.Record{
		ID:       21,
		Name:     "openai-relay",
		Platform: capability.PlatformOpenAI,
		Type:     capability.ProviderTypeAPIKey,
		Credentials: map[string]any{
			"header_override_enabled": true,
			"model_mapping":           map[string]any{"gpt-5-group": "gpt-5-standard"},
			"effort_model_mapping": map[string]any{
				"gpt-5-group": map[string]any{"high": "gpt-5-high-tier"},
			},
		},
	})

	vars := BuildExecutionHeaderVars(ctx, target, "")
	require.Equal(t, "vip/my-alias", vars[egress.HeaderVarModelRequest])
	require.Equal(t, "gpt-5-high-tier", vars[egress.HeaderVarModelUpstream])
}

// TestApplyDeepSeekOutboundUserIDInjectsScopedDigestAndRespectsSwitch exercises
// ResolveDeepSeekUserID and ApplyDeepSeekOutboundUserID across Chat, Messages,
// and Responses payloads with default-on, explicit true, explicit false, team
// member versus payer separation, provider ID scoping, and unauthenticated
// probe contexts. Enabled DeepSeek targets must write a 32-hex acting-user
// digest overwriting client identifiers while disabled targets, non-DeepSeek
// platforms, and unauthenticated probes leave request bytes untouched.
func TestApplyDeepSeekOutboundUserIDInjectsScopedDigestAndRespectsSwitch(t *testing.T) {
	hashKey := apikey.DeriveHeaderIdentityHashKey("deepseek-user-id-test-jwt-secret!!")
	groupID := int64(33)

	access := apikey.NewTaskAccessSnapshot(88, 501, &groupID, hashKey)
	access.OwnerUserID = 11
	access.PayerUserID = 11
	access.ActorUserID = 88
	ctx := apikey.WithAccessSnapshot(context.Background(), access)

	providerA := gatewayprovider.NewExecutionProvider(&providercore.Record{
		ID:       3729,
		Name:     "deepseek-primary",
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
	})
	providerB := gatewayprovider.NewExecutionProvider(&providercore.Record{
		ID:       3730,
		Name:     "deepseek-secondary",
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
		Extra:    map[string]any{providercore.DeepSeekUserIDEnabledExtraKey: true},
	})
	disabledProvider := gatewayprovider.NewExecutionProvider(&providercore.Record{
		ID:       3729,
		Name:     "deepseek-disabled",
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
		Extra:    map[string]any{providercore.DeepSeekUserIDEnabledExtraKey: false},
	})
	openAIProvider := gatewayprovider.NewExecutionProvider(&providercore.Record{
		ID:       3729,
		Name:     "openai-relay",
		Platform: capability.PlatformOpenAI,
		Type:     capability.ProviderTypeAPIKey,
	})

	wantA := access.ScopedIdentityHash(3729, "user", 88)
	wantB := access.ScopedIdentityHash(3730, "user", 88)
	require.Len(t, wantA, 32)
	require.NotEqual(t, wantA, wantB)
	require.NotEqual(t, wantA, access.ScopedIdentityHash(3729, "user", 11))

	require.Equal(t, wantA, ResolveDeepSeekUserID(ctx, providerA))
	require.Equal(t, wantB, ResolveDeepSeekUserID(ctx, providerB))
	require.Empty(t, ResolveDeepSeekUserID(ctx, disabledProvider))
	require.Empty(t, ResolveDeepSeekUserID(ctx, openAIProvider))
	require.Empty(t, ResolveDeepSeekUserID(context.Background(), providerA))

	chatIn := []byte(`{"model":"deepseek-flash","messages":[{"role":"user","content":"hi"}],"user":"raw-openai-user","user_id":"spoofed"}`)
	chatOut := ApplyDeepSeekOutboundUserID(ctx, providerA, chatIn, protocol.ProtocolOpenAIChatCompletions)
	require.Contains(t, string(chatOut), `"user_id":"`+wantA+`"`)
	require.NotContains(t, string(chatOut), "spoofed")
	require.NotContains(t, string(chatOut), "raw-openai-user")
	require.Equal(t, chatIn, ApplyDeepSeekOutboundUserID(ctx, disabledProvider, chatIn, protocol.ProtocolOpenAIChatCompletions))
	require.Equal(t, chatIn, ApplyDeepSeekOutboundUserID(context.Background(), providerA, chatIn, protocol.ProtocolOpenAIChatCompletions))

	msgIn := []byte(`{"model":"deepseek-flash","max_tokens":256,"metadata":{"user_id":"{\"device_id\":\"raw\"}","trace":"keep"},"messages":[{"role":"user","content":"hi"}]}`)
	msgOut := ApplyDeepSeekOutboundUserID(ctx, providerA, msgIn, protocol.ProtocolAnthropicMessages)
	require.Contains(t, string(msgOut), `"user_id":"`+wantA+`"`)
	require.Contains(t, string(msgOut), `"trace":"keep"`)
	require.NotContains(t, string(msgOut), "device_id")
	require.Equal(t, msgIn, ApplyDeepSeekOutboundUserID(ctx, disabledProvider, msgIn, protocol.ProtocolAnthropicMessages))

	nullMetaIn := []byte(`{"model":"deepseek-flash","max_tokens":256,"metadata":null,"messages":[{"role":"user","content":"hi"}]}`)
	nullMetaOut := ApplyDeepSeekOutboundUserID(ctx, providerA, nullMetaIn, protocol.ProtocolAnthropicMessages)
	require.Contains(t, string(nullMetaOut), `"metadata":{"user_id":"`+wantA+`"}`)

	badMetaIn := []byte(`{"model":"deepseek-flash","max_tokens":256,"metadata":"invalid","messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, badMetaIn, ApplyDeepSeekOutboundUserID(ctx, providerA, badMetaIn, protocol.ProtocolAnthropicMessages))

	respIn := []byte(`{"model":"deepseek-flash","input":"hi","user":"caller-user","user_id":"caller-user-id"}`)
	respOut := ApplyDeepSeekOutboundUserID(ctx, providerB, respIn, protocol.ProtocolOpenAIResponses)
	require.Contains(t, string(respOut), `"user":"`+wantB+`"`)
	require.NotContains(t, string(respOut), "caller-user")
	require.Equal(t, respIn, ApplyDeepSeekOutboundUserID(ctx, openAIProvider, respIn, protocol.ProtocolOpenAIResponses))
	require.Equal(t, respIn, ApplyDeepSeekOutboundUserID(ctx, providerA, respIn, protocol.ProtocolGeminiGenerateContent))

	for _, nonObject := range [][]byte{
		[]byte(`not-json`),
		[]byte(`null`),
		[]byte(`123`),
		[]byte(`"scalar"`),
		[]byte(`[{"model":"deepseek-flash"}]`),
		[]byte(`{"broken":`),
	} {
		require.Equal(t, nonObject, ApplyDeepSeekOutboundUserID(ctx, providerA, nonObject, protocol.ProtocolOpenAIChatCompletions))
	}
}

// TestFinalizeRequestHeadersSessionTrustBoundary varies target origin, provider
// type, and caller session text for a non-OpenCode provider. Only an API-key
// request to HTTPS opencode.ai receives the trimmed conversation ID, while
// lookalike, subdomain, insecure, OAuth, and empty cases add nothing.
func TestFinalizeRequestHeadersSessionTrustBoundary(t *testing.T) {
	for _, tt := range []struct {
		name      string // origin-policy scenario label
		typ       string // provider authentication type
		targetURL string // outgoing request target URL
		incoming  string // caller conversation-header value
		want      string // expected outgoing session value
	}{
		{"official origin", capability.ProviderTypeAPIKey, "https://opencode.ai/zen/v1/chat/completions", " conversation-123 ", "conversation-123"},
		{"lookalike origin", capability.ProviderTypeAPIKey, "https://opencode.ai.evil.example/v1/responses", "conversation-123", ""},
		{"subdomain is not implicitly trusted", capability.ProviderTypeAPIKey, "https://api.opencode.ai/v1/responses", "conversation-123", ""},
		{"insecure official origin", capability.ProviderTypeAPIKey, "http://opencode.ai/zen/v1/responses", "conversation-123", ""},
		{"missing caller value", capability.ProviderTypeAPIKey, "https://opencode.ai/zen/v1/responses", "", ""},
		{"oauth provider", capability.ProviderTypeOAuth, "https://opencode.ai/zen/v1/responses", "conversation-123", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{Platform: capability.PlatformOpenAI, Type: tt.typ}}
			read := func(name string) string {
				if strings.EqualFold(name, "x-opencode-session") {
					return tt.incoming
				}
				return ""
			}
			headers := http.Header{"Authorization": {"Bearer existing"}}
			FinalizeRequestHeaders(value, tt.targetURL, read, headers)
			require.Equal(t, tt.want, headers.Get("X-OpenCode-Session"))
			require.Equal(t, "Bearer existing", headers.Get("Authorization"))
		})
	}
}

// TestFinalizeRequestHeadersOpenCodeOwnsAuthentication finalizes an OpenCode
// request whose builder wrote another protocol's key. The provider's bearer key
// replaces it and the client's session reaches the upstream.
func TestFinalizeRequestHeadersOpenCodeOwnsAuthentication(t *testing.T) {
	value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{Platform: capability.PlatformOpenCode, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{"api_key": "provider-key"}}}
	headers := http.Header{"X-Api-Key": {"builder-key"}}
	FinalizeRequestHeaders(value, "", func(name string) string {
		if name == "session-id" {
			return "session"
		}
		return ""
	}, headers)
	require.Empty(t, headers.Get("X-Api-Key"))
	require.Equal(t, "Bearer provider-key", headers.Get("Authorization"))
	require.Equal(t, "session", headers.Get("X-OpenCode-Session"))
}
