package selection

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog/testkit"
	protocolcore "github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// model_qualification_scenario_test.go checks Antigravity and per-model rate-limit
// windows, native upstream protocol options by credential type, and group or
// provider model eligibility across scheduling policies.

// TestProviderIsSchedulableForModel_AntigravityRateLimits sets and clears a
// global limit on an active Antigravity target. Both Claude and Gemini model
// scheduling are rejected during the future window and permitted after
// removal.
func TestProviderIsSchedulableForModel_AntigravityRateLimits(t *testing.T) {
	now := time.Now()
	future := now.Add(10 * time.Minute)

	provider := &providercore.Record{
		ID:          1,
		Name:        "acc",
		Platform:    capability.PlatformAntigravity,
		Status:      billing.StatusActive,
		Schedulable: true,
	}

	provider.RateLimitResetAt = &future
	require.False(t, (gatewayprovider.ModelPolicy{Record: provider}).Schedulable(context.Background(), "claude-sonnet-4-5"))
	require.False(t, (gatewayprovider.ModelPolicy{Record: provider}).Schedulable(context.Background(), "gemini-3-flash"))

	provider.RateLimitResetAt = nil
	require.True(t, (gatewayprovider.ModelPolicy{Record: provider}).Schedulable(context.Background(), "claude-sonnet-4-5"))
	require.True(t, (gatewayprovider.ModelPolicy{Record: provider}).Schedulable(context.Background(), "gemini-3-flash"))
}

// TestProtocolNativeMatrixAndSave enumerates native protocol options by
// platform, credential type, and auth mode. Each valid saved option resolves
// natively, empty sets remain empty, and unknown protocol names return HTTP
// 400.
func TestProtocolNativeMatrixAndSave(t *testing.T) {
	for _, tc := range []struct {
		// platform: provider platform name. kind: credential type
		// choice. auth: OAuth authentication mode.
		platform, kind, auth string
		// expected native protocol option count
		count int
	}{
		{capability.PlatformAnthropic, capability.ProviderTypeAPIKey, "", 1},
		{capability.PlatformAnthropic, capability.ProviderTypeBedrock, "", 1},
		{capability.PlatformOpenAI, capability.ProviderTypeAPIKey, "", 8},
		{capability.PlatformOpenAI, capability.ProviderTypeOAuth, "", 4},
		{capability.PlatformOpenAI, capability.ProviderTypeOAuth, capability.OpenAIAuthModePersonalAccessToken, 3},
		{capability.PlatformOpenAI, capability.ProviderTypeOAuth, capability.OpenAIAuthModeAgentIdentity, 4},
		{capability.PlatformDeepseek, capability.ProviderTypeAPIKey, "", 9},
		{capability.PlatformKimi, capability.ProviderTypeAPIKey, "", 3},
		{capability.PlatformZhipu, capability.ProviderTypeAPIKey, "", 2},
		{capability.PlatformGemini, capability.ProviderTypeAPIKey, "", 1},
		{capability.PlatformGemini, capability.ProviderTypeServiceAccount, "", 1},
		{capability.PlatformGemini, capability.ProviderTypeOAuth, "", 1},
		{capability.PlatformAntigravity, capability.ProviderTypeOAuth, "", 1},
		{capability.PlatformAntigravity, capability.ProviderTypeAPIKey, "", 0},
		{capability.PlatformGrok, capability.ProviderTypeAPIKey, "", 11},
		{capability.PlatformGrok, capability.ProviderTypeOAuth, "", 11},
		{capability.PlatformQoder, capability.ProviderTypeCosy, "", 1},
	} {
		t.Run(tc.platform+"/"+tc.kind+"/"+tc.auth, func(t *testing.T) {
			provider := &providercore.Record{Platform: tc.platform, Type: tc.kind, Credentials: map[string]any{"auth_mode": tc.auth}}
			options := provider.NativeProtocolOptions()
			require.Len(t, options, tc.count)
			for _, protocol := range options {
				provider.Credentials[providercore.UpstreamProtocolsKey] = []string{string(protocol)}
				require.NoError(t, providercore.NormalizeProviderProtocols(provider))
				require.Equal(t, []protocolcore.ProtocolID{protocol}, provider.UpstreamProtocols())
				target, ok := (gatewayprovider.ModelPolicy{Record: provider}).ProtocolRoute(nil, protocol)
				require.True(t, ok)
				require.Equal(t, protocol, target)
			}
			provider.Credentials[providercore.UpstreamProtocolsKey] = []string{}
			require.NoError(t, providercore.NormalizeProviderProtocols(provider))
			require.Empty(t, provider.UpstreamProtocols())
			provider.Credentials[providercore.UpstreamProtocolsKey] = []string{"unknown"}
			require.Equal(t, http.StatusBadRequest, httpx.ErrorCode(providercore.NormalizeProviderProtocols(provider)))
		})
	}
}

// TestIsModelRateLimited compares direct/mapped windows, expiry, unrelated
// scopes, Antigravity families, and OpenAI image scope. Active applicable keys
// report limited while absent, expired, or other-family observations do not.
func TestIsModelRateLimited(t *testing.T) {
	now := time.Now()
	future := now.Add(10 * time.Minute).Format(time.RFC3339)
	past := now.Add(-10 * time.Minute).Format(time.RFC3339)

	tests := []struct {
		name string // model window scenario label
		// provider model window fixture
		provider       *providercore.Record
		requestedModel string // request model before provider mapping
		expected       bool   // expected applicable model limit
	}{
		{
			name: "official model ID hit - claude-sonnet-4-5",
			provider: &providercore.Record{
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"claude-sonnet-4-5": map[string]any{
							"rate_limit_reset_at": future,
						},
					},
				},
			},
			requestedModel: "claude-sonnet-4-5",
			expected:       true,
		},
		{
			name: "official model ID hit via mapping - request claude-3-5-sonnet, mapped to claude-sonnet-4-5",
			provider: &providercore.Record{
				Credentials: map[string]any{
					"model_mapping": map[string]any{
						"claude-3-5-sonnet": "claude-sonnet-4-5",
					},
				},
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"claude-sonnet-4-5": map[string]any{
							"rate_limit_reset_at": future,
						},
					},
				},
			},
			requestedModel: "claude-3-5-sonnet",
			expected:       true,
		},
		{
			name: "no rate limit - expired",
			provider: &providercore.Record{
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"claude-sonnet-4-5": map[string]any{
							"rate_limit_reset_at": past,
						},
					},
				},
			},
			requestedModel: "claude-sonnet-4-5",
			expected:       false,
		},
		{
			name: "no rate limit - no matching key",
			provider: &providercore.Record{
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"gemini-3-flash": map[string]any{
							"rate_limit_reset_at": future,
						},
					},
				},
			},
			requestedModel: "claude-sonnet-4-5",
			expected:       false,
		},
		{
			name:           "no rate limit - unsupported model",
			provider:       &providercore.Record{},
			requestedModel: "gpt-4",
			expected:       false,
		},
		{
			name:           "no rate limit - empty model",
			provider:       &providercore.Record{},
			requestedModel: "",
			expected:       false,
		},
		{
			name: "gemini model hit",
			provider: &providercore.Record{
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"gemini-3-pro-high": map[string]any{
							"rate_limit_reset_at": future,
						},
					},
				},
			},
			requestedModel: "gemini-3-pro-high",
			expected:       true,
		},
		{
			name: "antigravity platform - gemini-3-pro-preview mapped to gemini-3-pro-high",
			provider: &providercore.Record{
				Platform: capability.PlatformAntigravity,
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"gemini-3-pro-high": map[string]any{
							"rate_limit_reset_at": future,
						},
					},
				},
			},
			requestedModel: "gemini-3-pro-preview",
			expected:       false,
		},
		{
			name: "antigravity platform - gemini family rate limit blocks mapped preview",
			provider: &providercore.Record{
				Platform: capability.PlatformAntigravity,
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"antigravity:gemini": map[string]any{
							"rate_limit_reset_at": future,
						},
					},
				},
			},
			requestedModel: "gemini-3-pro-preview",
			expected:       true,
		},
		{
			name: "antigravity platform - gemini family rate limit does not block claude",
			provider: &providercore.Record{
				Platform: capability.PlatformAntigravity,
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"antigravity:gemini": map[string]any{
							"rate_limit_reset_at": future,
						},
					},
				},
			},
			requestedModel: "claude-sonnet-4-5",
			expected:       false,
		},
		{
			name: "non-antigravity platform - gemini-3-pro-preview NOT mapped",
			provider: &providercore.Record{
				Platform: capability.PlatformGemini,
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"gemini-3-pro-high": map[string]any{
							"rate_limit_reset_at": future,
						},
					},
				},
			},
			requestedModel: "gemini-3-pro-preview",
			expected:       false, // Gemini does not apply Antigravity model mapping.
		},
		{
			name: "antigravity platform - claude-opus-4-5-thinking mapped to opus-4-6-thinking",
			provider: &providercore.Record{
				Platform: capability.PlatformAntigravity,
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"claude-opus-4-6-thinking": map[string]any{
							"rate_limit_reset_at": future,
						},
					},
				},
			},
			requestedModel: "claude-opus-4-5-thinking",
			expected:       false,
		},
		{
			name: "no scope fallback - claude_sonnet should not match",
			provider: &providercore.Record{
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"claude_sonnet": map[string]any{
							"rate_limit_reset_at": future,
						},
					},
				},
			},
			requestedModel: "claude-3-5-sonnet-20241022",
			expected:       false,
		},
		{
			name: "openai image generation family key blocks image model",
			provider: &providercore.Record{
				Platform: capability.PlatformOpenAI,
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						providercore.OpenAIImageGenerationRateLimitKey: map[string]any{
							"rate_limit_reset_at": future,
						},
					},
				},
			},
			requestedModel: "gpt-image-2",
			expected:       true,
		},
		{
			name: "openai image generation family key does not block text model",
			provider: &providercore.Record{
				Platform: capability.PlatformOpenAI,
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						providercore.OpenAIImageGenerationRateLimitKey: map[string]any{
							"rate_limit_reset_at": future,
						},
					},
				},
			},
			requestedModel: "gpt-5.4",
			expected:       false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := (gatewayprovider.ModelPolicy{Record: tt.provider}).LimitRemaining(routing.WithModelAttributes(context.Background(), &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}}), tt.requestedModel) > 0
			if result != tt.expected {
				t.Errorf("isModelRateLimited(%q) = %v, want %v", tt.requestedModel, result, tt.expected)
			}
		})
	}
}

// TestIsModelRateLimited_OpenAIImageGenerationIntentBlocksTextModelImageTool
// places an active shared image limit on an OpenAI text model. Ordinary text
// remains unlimited, while request image intent makes that same model inherit
// the image scope.
func TestIsModelRateLimited_OpenAIImageGenerationIntentBlocksTextModelImageTool(t *testing.T) {
	future := time.Now().Add(10 * time.Minute).Format(time.RFC3339)
	provider := &providercore.Record{
		Platform: capability.PlatformOpenAI,
		Extra: map[string]any{
			"model_rate_limits": map[string]any{
				providercore.OpenAIImageGenerationRateLimitKey: map[string]any{
					"rate_limit_reset_at": future,
				},
			},
		},
	}

	require.False(t, (gatewayprovider.ModelPolicy{Record: provider}).LimitRemaining(context.Background(), "gpt-5.4") > 0)
	require.True(t, (gatewayprovider.ModelPolicy{Record: provider}).LimitRemaining(requeststate.WithOpenAIImageGenerationIntent(context.Background()), "gpt-5.4") > 0)
}

// TestIsModelRateLimited_Antigravity_ThinkingAffectsModelKey limits the
// thinking variant of an Antigravity Claude model. A request context enabling
// thinking resolves to that active window.
func TestIsModelRateLimited_Antigravity_ThinkingAffectsModelKey(t *testing.T) {
	now := time.Now()
	future := now.Add(10 * time.Minute).Format(time.RFC3339)

	provider := &providercore.Record{
		Platform: capability.PlatformAntigravity,
		Extra: map[string]any{
			"model_rate_limits": map[string]any{
				"claude-sonnet-4-5-thinking": map[string]any{
					"rate_limit_reset_at": future,
				},
			},
		},
	}

	ctx := requeststate.WithThinkingEnabled(context.Background(), true)
	if (gatewayprovider.ModelPolicy{Record: provider}).LimitRemaining(ctx, "claude-sonnet-4-5") <= 0 {
		t.Errorf("expected model to be rate limited")
	}
}

// TestGetModelRateLimitRemainingTime compares missing, direct, mapped,
// expired, and shared family windows. Remaining time falls within each
// asserted duration range and stays zero for unmatched observations.
func TestGetModelRateLimitRemainingTime(t *testing.T) {
	now := time.Now()
	future10m := now.Add(10 * time.Minute).Format(time.RFC3339)
	future5m := now.Add(5 * time.Minute).Format(time.RFC3339)
	past := now.Add(-10 * time.Minute).Format(time.RFC3339)

	tests := []struct {
		name string // model window scenario label
		// provider model window fixture
		provider       *providercore.Record
		requestedModel string // request model before provider mapping
		// minimum asserted remaining duration
		minExpected time.Duration
		// maximum asserted remaining duration
		maxExpected time.Duration
	}{
		{
			name:           "nil provider",
			provider:       nil,
			requestedModel: "claude-sonnet-4-5",
			minExpected:    0,
			maxExpected:    0,
		},
		{
			name: "model rate limited - direct hit",
			provider: &providercore.Record{
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"claude-sonnet-4-5": map[string]any{
							"rate_limit_reset_at": future10m,
						},
					},
				},
			},
			requestedModel: "claude-sonnet-4-5",
			minExpected:    9 * time.Minute,
			maxExpected:    11 * time.Minute,
		},
		{
			name: "model rate limited - via mapping",
			provider: &providercore.Record{
				Credentials: map[string]any{
					"model_mapping": map[string]any{
						"claude-3-5-sonnet": "claude-sonnet-4-5",
					},
				},
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"claude-sonnet-4-5": map[string]any{
							"rate_limit_reset_at": future5m,
						},
					},
				},
			},
			requestedModel: "claude-3-5-sonnet",
			minExpected:    4 * time.Minute,
			maxExpected:    6 * time.Minute,
		},
		{
			name: "expired rate limit",
			provider: &providercore.Record{
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"claude-sonnet-4-5": map[string]any{
							"rate_limit_reset_at": past,
						},
					},
				},
			},
			requestedModel: "claude-sonnet-4-5",
			minExpected:    0,
			maxExpected:    0,
		},
		{
			name:           "no rate limit data",
			provider:       &providercore.Record{},
			requestedModel: "claude-sonnet-4-5",
			minExpected:    0,
			maxExpected:    0,
		},
		{
			name: "no scope fallback",
			provider: &providercore.Record{
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"claude_sonnet": map[string]any{
							"rate_limit_reset_at": future5m,
						},
					},
				},
			},
			requestedModel: "claude-3-5-sonnet-20241022",
			minExpected:    0,
			maxExpected:    0,
		},
		{
			name: "antigravity platform - claude-opus-4-5-thinking mapped to opus-4-6-thinking",
			provider: &providercore.Record{
				Platform: capability.PlatformAntigravity,
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"claude-opus-4-6-thinking": map[string]any{
							"rate_limit_reset_at": future5m,
						},
					},
				},
			},
			requestedModel: "claude-opus-4-5-thinking",
			minExpected:    0,
			maxExpected:    0,
		},
		{
			name: "antigravity platform - gemini family rate limit remaining",
			provider: &providercore.Record{
				Platform: capability.PlatformAntigravity,
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"antigravity:gemini": map[string]any{
							"rate_limit_reset_at": future10m,
						},
					},
				},
			},
			requestedModel: "gemini-3-pro-high",
			minExpected:    9 * time.Minute,
			maxExpected:    11 * time.Minute,
		},
		{
			name: "antigravity platform - gemini family remaining ignored for claude",
			provider: &providercore.Record{
				Platform: capability.PlatformAntigravity,
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"antigravity:gemini": map[string]any{
							"rate_limit_reset_at": future10m,
						},
					},
				},
			},
			requestedModel: "claude-sonnet-4-5",
			minExpected:    0,
			maxExpected:    0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := (gatewayprovider.ModelPolicy{Record: tt.provider}).LimitRemaining(context.Background(), tt.requestedModel)
			if result < tt.minExpected || result > tt.maxExpected {
				t.Errorf("GetModelRateLimitRemainingTime() = %v, want between %v and %v", result, tt.minExpected, tt.maxExpected)
			}
		})
	}
}

// TestGetRateLimitRemainingTime checks missing and active Antigravity
// model-window observations. Remaining time matches the supplied model
// deadlines within the tested ranges, with zero for absent state.
func TestGetRateLimitRemainingTime(t *testing.T) {
	now := time.Now()
	future15m := now.Add(15 * time.Minute).Format(time.RFC3339)
	future5m := now.Add(5 * time.Minute).Format(time.RFC3339)

	tests := []struct {
		name string // model window scenario label
		// provider model window fixture
		provider       *providercore.Record
		requestedModel string // request model before provider mapping
		// minimum asserted remaining duration
		minExpected time.Duration
		// maximum asserted remaining duration
		maxExpected time.Duration
	}{
		{
			name:           "nil provider",
			provider:       nil,
			requestedModel: "claude-sonnet-4-5",
			minExpected:    0,
			maxExpected:    0,
		},
		{
			name: "model rate limited - 15 minutes",
			provider: &providercore.Record{
				Platform: capability.PlatformAntigravity,
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"claude-sonnet-4-5": map[string]any{
							"rate_limit_reset_at": future15m,
						},
					},
				},
			},
			requestedModel: "claude-sonnet-4-5",
			minExpected:    14 * time.Minute,
			maxExpected:    16 * time.Minute,
		},
		{
			name: "only model rate limited",
			provider: &providercore.Record{
				Platform: capability.PlatformAntigravity,
				Extra: map[string]any{
					"model_rate_limits": map[string]any{
						"claude-sonnet-4-5": map[string]any{
							"rate_limit_reset_at": future5m,
						},
					},
				},
			},
			requestedModel: "claude-sonnet-4-5",
			minExpected:    4 * time.Minute,
			maxExpected:    6 * time.Minute,
		},
		{
			name: "neither rate limited",
			provider: &providercore.Record{
				Platform: capability.PlatformAntigravity,
			},
			requestedModel: "claude-sonnet-4-5",
			minExpected:    0,
			maxExpected:    0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := (gatewayprovider.ModelPolicy{Record: tt.provider}).LimitRemaining(context.Background(), tt.requestedModel)
			if result < tt.minExpected || result > tt.maxExpected {
				t.Errorf("GetRateLimitRemainingTime() = %v, want between %v and %v", result, tt.minExpected, tt.maxExpected)
			}
		})
	}
}

// TestIsModelRateLimited_AnthropicFableFamilyKey uses one shared Fable window
// with ordinary, extended, dated, folded, and other-family names. Fable
// variants report a positive remaining limit while other Claude families stay
// available.
func TestIsModelRateLimited_AnthropicFableFamilyKey(t *testing.T) {
	now := time.Now()
	future := now.Add(48 * time.Hour).Format(time.RFC3339)

	provider := &providercore.Record{
		Platform: capability.PlatformAnthropic,
		Extra: map[string]any{
			"model_rate_limits": map[string]any{
				providercore.AnthropicFableRateLimitKey: map[string]any{
					"rate_limit_reset_at": future,
				},
			},
		},
	}

	tests := []struct {
		requestedModel string // request model before provider mapping
		expected       bool   // expected applicable model limit
	}{
		{"claude-fable-5", true},
		{"claude-fable-5[1m]", true},      // The family key covers variants.
		{"Claude-Fable-5-20260601", true}, // Case-insensitive match.
		{"claude-sonnet-4-6", false},      // Other model families remain available.
		{"claude-opus-4-8", false},
	}

	for _, tc := range tests {
		t.Run(tc.requestedModel, func(t *testing.T) {
			remaining := (gatewayprovider.ModelPolicy{Record: provider}).LimitRemaining(context.Background(), tc.requestedModel)
			require.Equal(t, tc.expected, remaining > 0)
		})
	}
}

// TestIsAnthropicFableModel checks plain, extended, and folded Fable names
// against Sonnet and empty input. The listed Fable identities match while the
// unrelated names do not.
func TestIsAnthropicFableModel(t *testing.T) {
	require.True(t, anthropic.IsAnthropicFableModel("claude-fable-5"))
	require.True(t, anthropic.IsAnthropicFableModel("claude-fable-5[1m]"))
	require.True(t, anthropic.IsAnthropicFableModel("Claude-Fable-5"))
	require.False(t, anthropic.IsAnthropicFableModel("claude-sonnet-4-6"))
	require.False(t, anthropic.IsAnthropicFableModel(""))
}

// TestProtocolConversionProviderConstraints varies platform, credential kind,
// auth mode, and source/target protocols. Conversion permission follows the
// tested image, WS, search, embedding, and voice capability combinations.
func TestProtocolConversionProviderConstraints(t *testing.T) {
	for _, tc := range []struct {
		// platform: provider platform name. kind: credential type
		// choice. auth: OAuth authentication mode.
		platform, kind, auth string
		// source: requested client protocol. target: selected upstream
		// protocol.
		source, target protocolcore.ProtocolID
		// expected protocol conversion permission
		want bool
	}{
		{capability.PlatformOpenAI, capability.ProviderTypeOAuth, "", protocolcore.ProtocolImagesEdits, protocolcore.ProtocolOpenAIResponses, true},
		{capability.PlatformOpenAI, capability.ProviderTypeAPIKey, "", protocolcore.ProtocolImagesEdits, protocolcore.ProtocolOpenAIResponses, false},
		{capability.PlatformGrok, capability.ProviderTypeAPIKey, "", protocolcore.ProtocolResponsesWebSocket, protocolcore.ProtocolOpenAIResponses, true},
		{capability.PlatformGrok, capability.ProviderTypeOAuth, "", protocolcore.ProtocolWebSearch, protocolcore.ProtocolOpenAIResponses, true},
		{capability.PlatformOpenAI, capability.ProviderTypeOAuth, capability.OpenAIAuthModePersonalAccessToken, protocolcore.ProtocolAlphaSearch, protocolcore.ProtocolOpenAIResponses, true},
		{capability.PlatformOpenAI, capability.ProviderTypeOAuth, "", protocolcore.ProtocolAlphaSearch, protocolcore.ProtocolOpenAIResponses, false},
		{capability.PlatformOpenAI, capability.ProviderTypeAPIKey, "", protocolcore.ProtocolEmbeddings, protocolcore.ProtocolOpenAIResponses, false},
		{capability.PlatformGrok, capability.ProviderTypeAPIKey, "", protocolcore.ProtocolTTS, protocolcore.ProtocolOpenAIResponses, false},
	} {
		t.Run(string(tc.source)+"/"+tc.platform+"/"+tc.kind+"/"+tc.auth, func(t *testing.T) {
			require.Equal(t, tc.want, capability.SupportsProtocolConversion(tc.platform, tc.kind, tc.auth, tc.source, tc.target))
		})
	}
}

// TestMixedOutputKeepsTextRequestsOutsideImageCooldown supplies a model with
// both text and image output behind an active image quota window. Only an
// explicit image request should use that shared window; text remains eligible.
func TestMixedOutputKeepsTextRequestsOutsideImageCooldown(t *testing.T) {
	mixed := []string{"text", "image"}
	service := &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{Lookup: func(string) modelcatalog.Attributes { return modelcatalog.Attributes{OutputModalities: &mixed} }}}
	ctx := routing.WithModelAttributes(context.Background(), service)
	value := &providercore.Record{Platform: "openai", Extra: map[string]any{"model_rate_limits": map[string]any{providercore.OpenAIImageGenerationRateLimitKey: map[string]any{"rate_limit_reset_at": time.Now().Add(time.Hour).Format(time.RFC3339)}}}}
	policy := gatewayprovider.ModelPolicy{Record: value}
	if policy.LimitRemaining(ctx, "mixed-output") > 0 {
		t.Fatal("image capability alone restricted an ordinary text request")
	}
	if policy.LimitRemaining(requeststate.WithOpenAIImageGenerationIntent(ctx), "mixed-output") <= 0 {
		t.Fatal("explicit image intent bypassed the shared image cooldown")
	}
}

// TestModelPolicyAndCompatibleEligibility_ClaudeCodeProviderRestriction checks
// provider-level Claude Code surface gating across Messages, cross-protocol
// requests, and internal probe bypass contexts. Restricted providers must
// reject disallowed surfaces and non-Messages protocols while emitting the
// explicit claude_code_client_required diagnostic token.
func TestModelPolicyAndCompatibleEligibility_ClaudeCodeProviderRestriction(t *testing.T) {
	record := &providercore.Record{
		ID:          88,
		Platform:    capability.PlatformAnthropic,
		Type:        capability.ProviderTypeOAuth,
		Status:      billing.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"model_whitelist": []string{"claude-sonnet-4-6"},
		},
		Extra: map[string]any{
			providercore.ClaudeCodeOnlyExtraKey:           true,
			providercore.ClaudeCodeAllowedClientsExtraKey: []string{"cli"},
		},
	}
	policy := gatewayprovider.ModelPolicy{Record: record}
	execProv := &gatewayprovider.ExecutionProvider{Record: *record}

	cliCtx := requeststate.SetClaudeCodeClientType(
		requeststate.WithClientProtocol(t.Context(), protocolcore.ProtocolAnthropicMessages),
		protocolcore.ClaudeCodeClientCLI,
	)
	require.True(t, policy.AllowsProtocol(cliCtx, "claude-sonnet-4-6"))
	require.Empty(t, CompatibleEligibilityReason(cliCtx, execProv, "", "claude-sonnet-4-6", false, ""))

	desktopCtx := requeststate.SetClaudeCodeClientType(
		requeststate.WithClientProtocol(t.Context(), protocolcore.ProtocolAnthropicMessages),
		protocolcore.ClaudeCodeClientDesktop,
	)
	require.False(t, policy.AllowsProtocol(desktopCtx, "claude-sonnet-4-6"))
	require.Equal(t, "claude_code_client_required", CompatibleEligibilityReason(desktopCtx, execProv, "", "claude-sonnet-4-6", false, ""))

	nonClaudeMessagesCtx := requeststate.WithClientProtocol(t.Context(), protocolcore.ProtocolAnthropicMessages)
	require.False(t, policy.AllowsProtocol(nonClaudeMessagesCtx, "claude-sonnet-4-6"))
	require.Equal(t, "claude_code_client_required", CompatibleEligibilityReason(nonClaudeMessagesCtx, execProv, "", "claude-sonnet-4-6", false, ""))

	openAIChatCtx := requeststate.WithClientProtocol(t.Context(), protocolcore.ProtocolOpenAIChatCompletions)
	require.False(t, policy.AllowsProtocol(openAIChatCtx, "claude-sonnet-4-6"))
	require.Equal(t, "claude_code_client_required", CompatibleEligibilityReason(openAIChatCtx, execProv, "", "claude-sonnet-4-6", false, ""))

	bypassCtx := requeststate.WithClaudeCodeRestrictionBypass(nonClaudeMessagesCtx, true)
	require.True(t, policy.AllowsProtocol(bypassCtx, "claude-sonnet-4-6"))
	require.Empty(t, CompatibleEligibilityReason(bypassCtx, execProv, "", "claude-sonnet-4-6", false, ""))
}
