package capability

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// group_test.go verifies client protocol catalogue ordering, initial text
// entry defaults, copied selection storage, and validation of explicit empty
// selections across mixed and single-platform group inputs.

// TestGroupClientProtocolMatrix checks the public catalogue and three default
// text entries. It also mutates a returned selection to verify later reads
// retain their original catalogue order.
func TestGroupClientProtocolMatrix(t *testing.T) {
	supported := SupportedGroupClientProtocols("")
	require.Len(t, supported, 25)
	require.Contains(t, supported, protocol.ProtocolDeepSeekSearch)
	require.Contains(t, supported, protocol.ProtocolDeepSeekFetch)
	require.Contains(t, supported, protocol.ProtocolDeepSeekOCR)
	require.Contains(t, supported, protocol.ProtocolDeepSeekTTS)
	require.Contains(t, supported, protocol.ProtocolDeepSeekASR)
	require.Contains(t, supported, protocol.ProtocolVoiceRealtime)
	require.NotContains(t, supported, protocol.ProtocolQoderChat)
	require.Equal(t, []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions}, DefaultGroupClientProtocols(""))
	require.Empty(t, DefaultProtocolFallbacks(""))
	supported[0] = protocol.ProtocolResponsesCompact
	require.Equal(t, protocol.ProtocolAnthropicMessages, SupportedGroupClientProtocols("")[0])
}

// TestValidateGroupClientProtocols supplies reordered, mixed-platform,
// duplicate, unknown, and empty selections. Validation must restore catalogue
// order, allow public protocols across platforms, and retain an allocated empty
// result.
func TestValidateGroupClientProtocols(t *testing.T) {
	validated, err := ValidateGroupClientProtocols(PlatformOpenAI, []protocol.ProtocolID{
		protocol.ProtocolOpenAIChatCompletions,
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolOpenAIResponses,
	})
	require.NoError(t, err)
	require.Equal(t, []protocol.ProtocolID{
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolOpenAIResponses,
		protocol.ProtocolOpenAIChatCompletions,
	}, validated)

	emptyOpenAI, err := ValidateGroupClientProtocols(PlatformOpenAI, []protocol.ProtocolID{})
	require.NoError(t, err)
	require.NotNil(t, emptyOpenAI)
	_, err = ValidateGroupClientProtocols(PlatformAnthropic, []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolGeminiGenerateContent})
	require.NoError(t, err)
	_, err = ValidateGroupClientProtocols(PlatformQoder, []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolAnthropicMessages})
	require.ErrorContains(t, err, "duplicated")
	_, err = ValidateGroupClientProtocols(PlatformQoder, []protocol.ProtocolID{"unknown"})
	require.ErrorContains(t, err, "unknown protocol")

	empty, err := ValidateGroupClientProtocols(PlatformQoder, []protocol.ProtocolID{})
	require.NoError(t, err)
	require.NotNil(t, empty)
}
