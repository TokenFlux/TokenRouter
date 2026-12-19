package provider

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/usageview"
)

// platform_policy_scenario_test.go checks platform declarations through the
// consumers in record.go, protocol_target.go, usage_config.go, and
// input_validation.go. These scenarios protect mode-specific endpoints and
// distinguish forwarding capabilities from monitoring, billing, and health policy.

// TestPlatformPolicyModes exercises endpoint and usage selection for every
// declared access mode, including a historical invalid DeepSeek mode. It checks
// that each platform keeps its own roots, adapter, and save-validation result.
func TestPlatformPolicyModes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		platform string // persisted provider platform identity
		mode     string // supplied access mode spelling
		chat     string // expected Chat endpoint root
		messages string // expected Messages endpoint root
		adapter  string // expected fixed usage adapter
		rejected bool   // mode cannot be saved
	}{
		{capability.PlatformKimi, ProviderModePayG, DefaultKimiPayGBaseURL, DefaultKimiPayGAnthropicBaseURL, usageview.UpstreamUsageAdapterKimiBalance, false},
		{capability.PlatformKimi, ProviderModeCoding, DefaultKimiCodingBaseURL, DefaultKimiCodingAnthropicBaseURL, usageview.UpstreamUsageAdapterKimiCoding, false},
		{capability.PlatformZhipu, ProviderModePayG, DefaultZhipuPayGBaseURL, DefaultZhipuAnthropicBaseURL, "", false},
		{capability.PlatformZhipu, ProviderModeCoding, DefaultZhipuCodingBaseURL, DefaultZhipuAnthropicBaseURL, usageview.UpstreamUsageAdapterZhipuCoding, false},
		{capability.PlatformDeepseek, ProviderModePayG, DefaultDeepseekBaseURL, DefaultDeepseekAnthropicBaseURL, usageview.UpstreamUsageAdapterDeepseekBalance, false},
		{capability.PlatformDeepseek, ProviderModeCoding, DefaultDeepseekBaseURL, DefaultDeepseekAnthropicBaseURL, "", true},
		{capability.PlatformMinimax, ProviderModePayG, DefaultMinimaxBaseURL, DefaultMinimaxAnthropicBaseURL, "", false},
		{capability.PlatformMinimax, ProviderModeCoding, DefaultMinimaxBaseURL, DefaultMinimaxAnthropicBaseURL, usageview.UpstreamUsageAdapterMinimaxCoding, false},
	}
	for _, test := range cases {
		t.Run(test.platform+"/"+test.mode, func(t *testing.T) {
			record := &Record{Platform: test.platform, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{
				"provider_mode":      test.mode,
				UpstreamProtocolsKey: []string{string(protocol.ProtocolAnthropicMessages), string(protocol.ProtocolOpenAIChatCompletions)},
			}}
			require.Equal(t, test.chat, record.OpenAIBaseURL(true))
			require.Equal(t, test.messages, (ProtocolTarget{Record: record, Protocol: protocol.ProtocolAnthropicMessages}).BaseURL())
			adapter, fixed := PlatformUsageAdapter(record)
			require.True(t, fixed)
			require.Equal(t, test.adapter, adapter)
			err := NormalizeTextEndpointCredentials(record, false)
			if test.rejected {
				require.ErrorContains(t, err, "DeepSeek does not support coding plan mode")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestPlatformPoliciesDoNotInferUnrelatedCapabilities compares platforms that
// share a wire protocol but have different health and billing obligations. It
// protects OpenAI and OpenCode from inheriting supplier-specific monitoring or
// stateless behavior merely because they support API-key Responses.
func TestPlatformPoliciesDoNotInferUnrelatedCapabilities(t *testing.T) {
	t.Parallel()
	cases := []struct {
		platform        string // persisted platform under test
		nativeResponses bool   // API-key Responses option exists
		stateless       bool   // continuation must be removed
		monitor         bool   // periodic monitoring is admitted
		balanceCooldown bool   // balance errors are recoverable
		countForbidden  bool   // forbidden failures use counters
		explicitPricing bool   // Claude aliases require configured prices
	}{
		{capability.PlatformKimi, true, true, true, true, true, true},
		{capability.PlatformDeepseek, true, true, true, true, true, true},
		{capability.PlatformZhipu, false, false, true, true, true, true},
		{capability.PlatformMinimax, true, true, true, true, true, true},
		{capability.PlatformOpenAI, true, false, false, false, true, false},
		{capability.PlatformOpenCode, true, false, false, false, false, false},
		{capability.PlatformAnthropic, false, false, false, false, false, false},
		{capability.PlatformGrok, true, false, false, false, false, false},
		{"unknown", false, false, false, false, false, false},
	}
	for _, test := range cases {
		t.Run(test.platform, func(t *testing.T) {
			record := &Record{Platform: test.platform, Type: capability.ProviderTypeAPIKey}
			require.Equal(t, test.nativeResponses, record.SupportsAPIKeyResponses())
			require.Equal(t, test.stateless, record.RequiresStatelessResponses())
			require.Equal(t, test.monitor, record.SupportsUsageMonitoring())
			require.Equal(t, test.balanceCooldown, record.UsesTemporaryBalanceCooldown())
			require.Equal(t, test.countForbidden, record.UsesCountedForbiddenPolicy())
			require.Equal(t, test.explicitPricing, record.RequiresExplicitClaudePricing())
		})
	}
}
