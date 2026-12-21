package provider

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// responses_compression_test.go checks selection and strict decoding across
// persisted JSON, scheduler metadata, and typed administration values.

func TestResponsesZstdSettings(t *testing.T) {
	record := &Record{Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}
	check := func(size, level int) {
		t.Helper()
		gotSize, gotLevel := record.ResponsesZstd()
		require.Equal(t, size, gotSize)
		require.Equal(t, level, gotLevel)
	}
	check(0, 0)
	record.Extra = map[string]any{ResponsesZstdEnabledKey: true}
	check(2_000_000, 1)
	record.Extra[ResponsesZstdMinBytesKey] = json.Number("8192")
	for _, level := range []int{1, 3, 6, 10} {
		record.Extra[ResponsesZstdLevelKey] = float64(level)
		require.NoError(t, NormalizeProviderProtocols(record))
		check(8192, level)
	}
	for key := range record.Extra {
		policy := extraFieldPolicies[key]
		require.True(t, policy.IncludeInSchedulerMeta)
		require.Equal(t, SchedulerSyncBucket, policy.SchedulerSync)
	}
	record.Type = capability.ProviderTypeOAuth
	check(0, 0)
	require.Error(t, NormalizeProviderProtocols(record))
	record.Type = capability.ProviderTypeAPIKey
	record.Platform = capability.PlatformDeepseek
	check(0, 0)
	require.Error(t, NormalizeProviderProtocols(record))
}

func TestResponsesZstdInvalidSettings(t *testing.T) {
	for k, invalid := range map[string][]any{
		ResponsesZstdEnabledKey:  {1, "true", nil},
		ResponsesZstdMinBytesKey: {nil, "2048", true, 0, -1, 0.5, 1.25},
		ResponsesZstdLevelKey:    {nil, 0, 2, 7, 22, 3.5, "fastest"},
	} {
		for _, v := range invalid {
			require.Error(t, validateProtocolSettingValues(map[string]any{k: v}), "%s=%v", k, v)
		}
	}
}
