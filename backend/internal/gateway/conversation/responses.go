package conversation

import (
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// responses.go derives endpoint constraints for native Responses features.

// ResponsesCapability requires the Responses endpoint for image intent on the
// OpenAI platform. Other combinations select text-generation capability,
// leaving platform/provider eligibility checks with the selection adapter.
func ResponsesCapability(imageIntent bool, platform string) providercore.OpenAIEndpointCapability {
	if imageIntent && platform == capability.PlatformOpenAI {
		return providercore.OpenAIEndpointCapabilityResponses
	}
	return providercore.OpenAIEndpointCapabilityTextGeneration
}

// RequiredResponsesCapability prioritizes OpenAI native compaction, then legacy
// Compact, then ordinary image/text requirements. Other platforms use the
// ordinary capability decision; these endpoint requirements guide selection
// rather than establish execution support by themselves.
func RequiredResponsesCapability(imageIntent bool, nativeCompactionV2 bool, legacyCompact bool, platform string) providercore.OpenAIEndpointCapability {
	if nativeCompactionV2 && platform == capability.PlatformOpenAI {
		return providercore.OpenAIEndpointCapabilityRemoteCompactionV2
	}
	if legacyCompact && platform == capability.PlatformOpenAI {
		return providercore.OpenAIEndpointCapabilityResponses
	}
	return ResponsesCapability(imageIntent, platform)
}
