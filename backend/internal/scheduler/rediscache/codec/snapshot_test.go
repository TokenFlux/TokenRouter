package codec

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// snapshot_test.go verifies cached provider capability and quota metadata.
//
// Gemini quota prechecks run on cached provider records before full hydration
// supplies execution data. The fixture exceeds the free daily allowance while
// leaving the current minute empty, exposing whether source and tier fields
// survive both full and metadata encoding.

// geminiQuotaUsageFixture supplies daily quota exhaustion while leaving the
// selected minute empty.
type geminiQuotaUsageFixture struct {
	minute time.Time // empty current-minute window start
	// calls increments on each fixture read so the test can distinguish skipped
	// third-party quota checks from official usage queries.
	calls int // observed usage query count
}

// TestProviderCodecQoderCatalogSurvivesCredentialFiltering preserves account
// eligibility before full credential hydration. The metadata payload carries
// its derived observation identity and site without copying the access token.
func TestProviderCodecQoderCatalogSurvivesCredentialFiltering(t *testing.T) {
	value := &provider.Record{ID: 19, Platform: provider.PlatformQoder, Type: provider.ProviderTypeCosy, Credentials: map[string]any{"site": "cn", "uid": "fixture-user", "security_oauth_token": "private-access-token"}}
	value.Extra = map[string]any{provider.QoderCatalogExtraKey: map[string]any{"identity": provider.QoderCatalogIdentity(value), "version": "fixture", "fetched_at": time.Now(), "models": []map[string]any{{"key": "qmodel", "alias": "qwen-test", "enabled": true, "input_limit": 1000000}}}}
	full, metadata, err := (ProviderCodec{}).Encode(WrapRecord(value))
	require.NoError(t, err)
	require.NotContains(t, string(metadata), "private-access-token")
	for _, payload := range [][]byte{full, metadata} {
		decoded, err := UnmarshalProviderRecord(payload)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{"qwen-test"}, decoded.QoderRequestModelIDs())
		require.Equal(t, "cn", decoded.ModelAttributeTarget("qmodel", "qoder_chat").Site)
		public, err := json.Marshal(decoded)
		require.NoError(t, err)
		require.NotContains(t, string(public), "QoderCatalogIdentityHint")
	}
	value.Credentials["security_oauth_token"] = "rotated-token"
	require.NotEmpty(t, value.QoderRequestModelIDs())
	value.Credentials["organization_id"] = "replacement-org"
	_, metadata, err = (ProviderCodec{}).Encode(WrapRecord(value))
	require.NoError(t, err)
	decoded, err := UnmarshalProviderRecord(metadata)
	require.NoError(t, err)
	require.Empty(t, decoded.QoderRequestModelIDs())
}

// GetModelUsage counts the fixture query and returns an empty result for the
// configured minute start. Other windows return 1510 daily requests,
// exceeding the tested free-tier allowance.
func (f *geminiQuotaUsageFixture) GetModelUsage(_ context.Context, _ int64, start, _ time.Time) ([]provider.GeminiModelUsage, error) {
	f.calls++
	if start.Equal(f.minute) {
		return nil, nil
	}
	return []provider.GeminiModelUsage{{Model: "gemini-3.8-flash", Requests: 1510}}, nil
}

// TestProviderCodecGeminiQuotaPrecheck round-trips third-party, free and paid
// Gemini provider identities through full and metadata payloads. It checks
// individual and batch admission outcomes and whether quota usage was
// queried.
func TestProviderCodecGeminiQuotaPrecheck(t *testing.T) {
	for _, tc := range []struct {
		name        string         // quota identity scenario name
		kind        string         // provider authentication type
		credentials map[string]any // configured quota identity fields
		allowed     bool           // expected quota admission result
		usageReads  bool           // expected official usage querying
	}{
		{
			name: "third_party",
			kind: provider.ProviderTypeAPIKey,
			credentials: map[string]any{
				"provider_type": provider.GeminiProviderTypeThirdParty,
			},
			allowed: true,
		},
		{
			name:       "official_free_default",
			kind:       provider.ProviderTypeAPIKey,
			usageReads: true,
		},
		{
			name: "official_paid",
			kind: provider.ProviderTypeAPIKey,
			credentials: map[string]any{
				"provider_type": "official",
				"tier_id":       "aistudio_paid",
			},
			allowed:    true,
			usageReads: true,
		},
		{
			name: "code_assist_enterprise",
			kind: provider.ProviderTypeOAuth,
			credentials: map[string]any{
				"oauth_type": "code_assist",
				"tier_id":    "gcp_enterprise",
			},
			allowed:    true,
			usageReads: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := &provider.Record{
				ID:          3726,
				Platform:    provider.PlatformGemini,
				Type:        tc.kind,
				Credentials: tc.credentials,
				Extra:       map[string]any{provider.GeminiMixedToolsEnabledExtraKey: false},
			}
			codec := ProviderCodec{}
			full, metadata, err := codec.Encode(WrapRecord(value))
			require.NoError(t, err)
			for name, payload := range map[string][]byte{"full": full, "metadata": metadata} {
				t.Run(name, func(t *testing.T) {
					snapshot, err := codec.Decode(payload)
					require.NoError(t, err)
					decoded, err := RecordValue(snapshot)
					require.NoError(t, err)
					require.False(t, decoded.IsGeminiMixedToolsEnabled())
					for _, batch := range []bool{false, true} {
						// Fix the precheck clock and minute cutoff so daily exhaustion, rather
						// than wall-clock window movement, decides each full and metadata
						// admission assertion.
						now := time.Date(2026, 10, 8, 6, 0, 30, 0, time.UTC)
						usage := &geminiQuotaUsageFixture{minute: now.Truncate(time.Minute)}
						precheck := provider.NewGeminiPrecheck(
							provider.NewGeminiQuotaService(provider.GeminiQuotaOptions{}),
							usage,
							provider.GeminiPrecheckOptions{Now: func() time.Time { return now }, Location: time.UTC},
						)
						ctx := context.Background()
						if batch {
							allowed, err := precheck.PreCheckUsageBatch(ctx, []*provider.Record{decoded}, "gemini-3.8-flash")
							require.NoError(t, err)
							require.Equal(t, tc.allowed, allowed[value.ID], "批量预检")
						} else {
							allowed, err := precheck.PreCheckUsage(ctx, decoded, "gemini-3.8-flash")
							require.NoError(t, err)
							require.Equal(t, tc.allowed, allowed, "单条预检")
						}
						require.Equal(t, tc.usageReads, usage.calls > 0, "第三方提供商跳过本地官方配额统计")
					}
				})
			}
		})
	}
}

// TestProviderCodecOpenCodeRetainsModelRoutes captures the lightweight scheduler
// record for a Go provider. Model aliases and protocol overrides survive so
// pre-hydration checks resolve the same endpoint as the complete provider.
func TestProviderCodecOpenCodeRetainsModelRoutes(t *testing.T) {
	value := provider.Record{ID: 12, Platform: provider.PlatformOpenCode, Type: provider.ProviderTypeAPIKey, Credentials: map[string]any{
		"api_key": "secret", "provider_mode": "payg", "model_mapping": map[string]any{"alias": "custom", "public": "nemotron-3.5-lightning-free"},
		provider.OpenCodeCatalogProtocolsKey: map[string]any{"payg": map[string]any{"custom": "anthropic_messages"}},
		provider.OpenCodeModelProtocolsKey:   map[string]any{"payg": map[string]any{"custom": "systemone"}},
		provider.UpstreamProtocolsKey:        []string{"systemone", "openai_chat_completions"},
	}}
	codec := ProviderCodec{}
	full, metadata, err := codec.Encode(WrapRecord(&value))
	require.NoError(t, err)
	for name, payload := range map[string][]byte{"full": full, "metadata": metadata} {
		t.Run(name, func(t *testing.T) {
			decoded, err := codec.Decode(payload)
			require.NoError(t, err)
			record, err := RecordValue(decoded)
			require.NoError(t, err)
			snapshot := record.RoutingSnapshot()
			resolved, ok := snapshot.ResolveModelRoute("alias", "", nil)
			require.True(t, ok)
			require.Equal(t, "custom", resolved.Model)
			require.Equal(t, "systemone", string(resolved.Protocol))
			require.Contains(t, record.Credentials, provider.OpenCodeCatalogProtocolsKey)
			resolved, ok = snapshot.ResolveModelRoute("public", "", nil)
			require.True(t, ok)
			require.Equal(t, "nemotron-3.5-lightning-free", resolved.Model)
		})
	}
}

// TestGIFPolicySurvivesSnapshotRoundTrip preserves explicit false and image modes.
// Cached candidate selection must make the same GIF eligibility decision as the
// complete provider record before credentials are hydrated for execution.
func TestGIFPolicySurvivesSnapshotRoundTrip(t *testing.T) {
	value := provider.Record{ID: 7, Platform: "openai", Type: "apikey", Extra: map[string]any{"images_gif_enabled": false}, Credentials: map[string]any{"images_generations_mode": "streaming", "images_edits_mode": "non_streaming"}}
	full, metadata, err := marshalSchedulerCacheProvider(value)
	require.NoError(t, err)
	for _, body := range [][]byte{full, metadata} {
		decoded, err := decodeCachedProvider(string(body))
		require.NoError(t, err)
		require.Equal(t, false, decoded.Extra["images_gif_enabled"])
		require.Equal(t, "streaming", decoded.Credentials["images_generations_mode"])
		require.False(t, decoded.SupportsImageGIF("openai_images_generations"))
	}
}

// TestProviderCodecUsageMonitorAndSchedulingMetadataSurviveFiltering encodes a
// Coding Plan provider and an OAuth provider through metadata filtering. It
// verifies threshold, privacy, RPM, and usage-monitor evaluations match the
// full record while OAuth secrets stay absent from slim metadata.
func TestProviderCodecUsageMonitorAndSchedulingMetadataSurviveFiltering(t *testing.T) {
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	resetAt := now.Add(2 * time.Hour)
	usedAmount := 92.0
	limitAmount := 100.0
	remainingAmount := 8.0
	proxyID := int64(44)
	kimi := &provider.Record{
		ID:          81,
		Platform:    provider.PlatformKimi,
		Type:        provider.ProviderTypeAPIKey,
		Status:      provider.StatusActive,
		ProxyID:     &proxyID,
		Schedulable: true,
		Credentials: map[string]any{
			"api_key":                       "sk-kimi-test",
			"provider_mode":                 provider.ProviderModeCoding,
			"provider_scheduling_threshold": 85,
		},
		Extra: map[string]any{
			"enable_tls_fingerprint": true,
		},
	}
	kimi.Extra[provider.UsageMonitorSnapshotExtraKey] = provider.UsageMonitorSnapshot{
		Version:      provider.UsageMonitorSnapshotVersion,
		Adapter:      provider.UpstreamUsageAdapterKimiCoding,
		IdentityHash: provider.UsageMonitorIdentityFingerprint(kimi),
		Mode:         "limits",
		ObservedAt:   &now,
		Limits: []provider.UpstreamUsageLimit{
			{Name: "5h", Used: &usedAmount, Limit: &limitAmount, Remaining: &remainingAmount, ResetAt: &resetAt},
		},
	}

	_, kimiMeta, err := (ProviderCodec{}).Encode(WrapRecord(kimi))
	require.NoError(t, err)
	decodedKimi, err := UnmarshalProviderRecord(kimiMeta)
	require.NoError(t, err)
	require.NotNil(t, decodedKimi.ProxyID)
	require.Equal(t, proxyID, *decodedKimi.ProxyID)
	require.NotNil(t, provider.ValidUsageMonitorSnapshot(decodedKimi))
	decision := provider.EvaluateProviderSchedulingThreshold(decodedKimi, map[string]int{}, now)
	require.True(t, decision.ShouldPause)
	require.Equal(t, 85, decision.ThresholdPercent)

	publicJSON, err := json.Marshal(decodedKimi)
	require.NoError(t, err)
	require.NotContains(t, string(publicJSON), "UsageMonitorIdentityHint")

	oauth := &provider.Record{
		ID:          82,
		Platform:    provider.PlatformOpenAI,
		Type:        provider.ProviderTypeOAuth,
		Status:      provider.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"access_token":  "secret-oauth-access",
			"refresh_token": "secret-oauth-refresh",
			"id_token":      "secret-id-token",
			"plan_type":     "plus",
		},
		Extra: map[string]any{
			"privacy_mode": provider.PrivacyModeTrainingOff,
			"base_rpm":     120,
		},
	}
	_, oauthMeta, err := (ProviderCodec{}).Encode(WrapRecord(oauth))
	require.NoError(t, err)
	require.NotContains(t, string(oauthMeta), "secret-oauth-access")
	require.NotContains(t, string(oauthMeta), "secret-oauth-refresh")
	require.NotContains(t, string(oauthMeta), "secret-id-token")
	decodedOAuth, err := UnmarshalProviderRecord(oauthMeta)
	require.NoError(t, err)
	require.True(t, decodedOAuth.IsPrivacySet())
	require.Equal(t, 120, decodedOAuth.GetExtraInt("base_rpm"))
}
