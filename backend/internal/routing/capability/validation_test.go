package capability

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// Protocol fallback snapshots distinguish an absent source from a source
// configured with no conversion targets. The fixture mutates a cloned target
// list and verifies its source stays unchanged, then checks preserved empty
// entries and rejection of invalid policy shapes.

// TestMixedGroupFallbackSnapshotOwnsLists changes a cloned conversion list
// while retaining an explicit empty entry. The input must stay unchanged, and
// validation must accept it while rejecting unknown sources and duplicate
// targets.
func TestMixedGroupFallbackSnapshotOwnsLists(t *testing.T) {
	input := map[protocol.ProtocolID][]protocol.ProtocolID{protocol.ProtocolOpenAIChatCompletions: {protocol.ProtocolAnthropicMessages}, protocol.ProtocolOpenAIResponses: {}}
	copy := protocol.CloneFallbacks(input)
	copy[protocol.ProtocolOpenAIChatCompletions][0] = protocol.ProtocolGeminiGenerateContent
	require.Equal(t, protocol.ProtocolAnthropicMessages, input[protocol.ProtocolOpenAIChatCompletions][0])
	_, exists := copy[protocol.ProtocolOpenAIResponses]
	require.True(t, exists)
	require.Empty(t, copy[protocol.ProtocolOpenAIResponses])
	require.NoError(t, ValidateProtocolFallbacks("", input))
	require.Error(t, ValidateProtocolFallbacks("", map[protocol.ProtocolID][]protocol.ProtocolID{"unknown": {}}))
	require.Error(t, ValidateProtocolFallbacks("", map[protocol.ProtocolID][]protocol.ProtocolID{protocol.ProtocolOpenAIChatCompletions: {protocol.ProtocolAnthropicMessages, protocol.ProtocolAnthropicMessages}}))
}

// TestValidateProtocolFallbacksGeminiGenerateContent checks group fallback
// policy validation for Gemini GenerateContent sources. Valid text conversion
// targets and empty native-only lists pass, while self-targeting and duplicate
// entries return errors.
func TestValidateProtocolFallbacksGeminiGenerateContent(t *testing.T) {
	require.NoError(t, ValidateProtocolFallbacks("", map[protocol.ProtocolID][]protocol.ProtocolID{
		protocol.ProtocolGeminiGenerateContent: {
			protocol.ProtocolOpenAIResponses,
			protocol.ProtocolOpenAIChatCompletions,
			protocol.ProtocolAnthropicMessages,
			protocol.ProtocolQoderChat,
		},
	}))
	require.NoError(t, ValidateProtocolFallbacks("", map[protocol.ProtocolID][]protocol.ProtocolID{
		protocol.ProtocolGeminiGenerateContent: {},
	}))
	require.Error(t, ValidateProtocolFallbacks("", map[protocol.ProtocolID][]protocol.ProtocolID{
		protocol.ProtocolGeminiGenerateContent: {protocol.ProtocolGeminiGenerateContent},
	}))
	require.Error(t, ValidateProtocolFallbacks("", map[protocol.ProtocolID][]protocol.ProtocolID{
		protocol.ProtocolGeminiGenerateContent: {protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIResponses},
	}))
}
