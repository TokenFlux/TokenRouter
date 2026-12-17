package routing

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// admin_settings_test.go checks marketplace settings storage and partial updates.

// TestMarketplaceThresholdSettings distinguishes invalid storage, explicit zero,
// and omission when the routing participant prepares a partial save.
func TestMarketplaceThresholdSettings(t *testing.T) {
	const samples = SettingKeyMarketplaceMetricsMinSamples
	const tokens = SettingKeyMarketplaceMetricsMinInputTokens
	for _, stored := range []map[string]string{
		nil,
		{samples: "-1", tokens: "abc"},
		{samples: "9007199254740992", tokens: "9007199254740993"},
	} {
		cfg := ReadAdminSettings(stored)
		require.Equal(t, 5, cfg.MarketplaceMetricsMinSamples)
		require.Equal(t, 10000, cfg.MarketplaceMetricsMinInputTokens)
	}
	cfg := ReadAdminSettings(map[string]string{samples: "0", tokens: " 12000 "})
	require.Zero(t, cfg.MarketplaceMetricsMinSamples)
	require.Equal(t, 12000, cfg.MarketplaceMetricsMinInputTokens)
	cfg = ReadAdminSettings(map[string]string{samples: "9007199254740993", tokens: "0"})
	require.Equal(t, 5, cfg.MarketplaceMetricsMinSamples)
	require.Zero(t, cfg.MarketplaceMetricsMinInputTokens)
	owner := SettingsParticipant()
	for _, key := range []string{samples, tokens} {
		require.Contains(t, owner.Keys, key)
		require.Contains(t, owner.Fields, key)
		change, err := owner.Prepare(t.Context(), settings.Fields{key: []byte("0")}, nil)
		require.NoError(t, err)
		require.Equal(t, map[string]string{key: "0"}, change.Values)
		for _, invalid := range []string{"-1", "1.5", "9007199254740992", "9007199254740993"} {
			_, err = owner.Prepare(t.Context(), settings.Fields{key: []byte(invalid)}, nil)
			require.Error(t, err)
		}
	}
}
