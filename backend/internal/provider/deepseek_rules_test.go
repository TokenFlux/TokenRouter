package provider

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// deepseek_rules_test.go verifies default-on evaluation, protocol normalization
// guards, field-policy registration, and partial-update preservation for
// DeepSeek per-user isolation settings. Tests confirm omitted Extra values
// enable digest injection on DeepSeek API Key providers while explicit false
// overrides survive unrelated Extra writes.

// TestRecord_IsDeepSeekUserIDEnabled_DefaultsTrueAndRespectsOverride checks
// per-user isolation evaluation across nil records, non-DeepSeek platforms,
// unsupported credential types, omitted Extra values, and explicit overrides.
// DeepSeek API Key records must default to enabled when Extra is absent while
// honoring explicit false values and disabling other platforms.
func TestRecord_IsDeepSeekUserIDEnabled_DefaultsTrueAndRespectsOverride(t *testing.T) {
	var nilRecord *Record
	require.False(t, nilRecord.IsDeepSeekUserIDEnabled())

	defaultRecord := &Record{
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
	}
	require.True(t, defaultRecord.IsDeepSeekUserIDEnabled())

	emptyExtraRecord := &Record{
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
		Extra:    map[string]any{},
	}
	require.True(t, emptyExtraRecord.IsDeepSeekUserIDEnabled())

	explicitTrue := &Record{
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
		Extra:    map[string]any{DeepSeekUserIDEnabledExtraKey: true},
	}
	require.True(t, explicitTrue.IsDeepSeekUserIDEnabled())

	explicitFalse := &Record{
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
		Extra:    map[string]any{DeepSeekUserIDEnabledExtraKey: false},
	}
	require.False(t, explicitFalse.IsDeepSeekUserIDEnabled())

	malformedValue := &Record{
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
		Extra:    map[string]any{DeepSeekUserIDEnabledExtraKey: "true"},
	}
	require.False(t, malformedValue.IsDeepSeekUserIDEnabled())

	otherPlatform := &Record{
		Platform: capability.PlatformOpenAI,
		Type:     capability.ProviderTypeAPIKey,
		Extra:    map[string]any{DeepSeekUserIDEnabledExtraKey: true},
	}
	require.False(t, otherPlatform.IsDeepSeekUserIDEnabled())

	wrongType := &Record{
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeOAuth,
		Extra:    map[string]any{DeepSeekUserIDEnabledExtraKey: true},
	}
	require.False(t, wrongType.IsDeepSeekUserIDEnabled())
}

// TestValidateDeepSeekSettings_RejectsInvalidTypesAndTargets exercises
// NormalizeProviderProtocols, validateProtocolSettingValues, and field-policy
// metadata registration for deepseek_user_id_enabled. Boolean values on
// DeepSeek API Key providers must pass and enter scheduler metadata, while
// non-boolean values or other platforms fail with a validation error.
func TestValidateDeepSeekSettings_RejectsInvalidTypesAndTargets(t *testing.T) {
	valid := &Record{
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
		Credentials: map[string]any{
			UpstreamProtocolsKey: []protocol.ProtocolID{protocol.ProtocolOpenAIChatCompletions},
		},
		Extra: map[string]any{DeepSeekUserIDEnabledExtraKey: false},
	}
	require.NoError(t, NormalizeProviderProtocols(valid))

	nonBool := &Record{
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
		Credentials: map[string]any{
			UpstreamProtocolsKey: []protocol.ProtocolID{protocol.ProtocolOpenAIChatCompletions},
		},
		Extra: map[string]any{DeepSeekUserIDEnabledExtraKey: "false"},
	}
	require.Error(t, NormalizeProviderProtocols(nonBool))

	nonDeepSeek := &Record{
		Platform: capability.PlatformOpenAI,
		Type:     capability.ProviderTypeAPIKey,
		Credentials: map[string]any{
			UpstreamProtocolsKey: []protocol.ProtocolID{protocol.ProtocolOpenAIChatCompletions},
		},
		Extra: map[string]any{DeepSeekUserIDEnabledExtraKey: false},
	}
	require.Error(t, NormalizeProviderProtocols(nonDeepSeek))

	require.NoError(t, validateProtocolSettingValues(nil))
	require.NoError(t, validateProtocolSettingValues(map[string]any{DeepSeekUserIDEnabledExtraKey: true}))
	require.Error(t, validateProtocolSettingValues(map[string]any{DeepSeekUserIDEnabledExtraKey: 1}))

	policy, ok := extraFieldPolicies[DeepSeekUserIDEnabledExtraKey]
	require.True(t, ok)
	require.True(t, policy.IncludeInSchedulerMeta)
	require.False(t, policy.DiscardOnDuplicate)
}

// TestApplyConfigurationChange_PreservesDisabledDeepSeekUserIDWhenRequested
// merges a partial Extra replacement onto a DeepSeek provider with
// deepseek_user_id_enabled set to false while listing the key in
// PreserveExtraKeys. Unrelated Extra writes must retain the stored false value
// until an explicit boolean replacement is supplied.
func TestApplyConfigurationChange_PreservesDisabledDeepSeekUserIDWhenRequested(t *testing.T) {
	current := &Record{
		ID:       42,
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
		Extra: map[string]any{
			DeepSeekUserIDEnabledExtraKey: false,
			"base_rpm":                    30,
		},
	}
	desired := &Record{
		ID:       42,
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
		Extra: map[string]any{
			"base_rpm": 60,
		},
	}
	merged, err := ApplyConfigurationChange(current, desired, ConfigurationChange{
		Fields:            ConfigExtra,
		PreserveExtraKeys: []string{DeepSeekUserIDEnabledExtraKey},
	})
	require.NoError(t, err)
	require.Equal(t, false, merged.Extra[DeepSeekUserIDEnabledExtraKey])
	require.Equal(t, 60, merged.Extra["base_rpm"])
}
