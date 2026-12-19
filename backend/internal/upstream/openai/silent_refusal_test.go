package openai

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestOpenAIChatReasoningAliasForkConsumers feeds a Chat chunk payload using
// the compatible reasoning alias and stop finish into ChatSilentRefusalDetector.
// It checks detector output release while preventing silent-refusal
// classification.
func TestOpenAIChatReasoningAliasForkConsumers(t *testing.T) {
	payload := `{"id":"chatcmpl-alias","model":"reasoning-model","choices":[{"index":0,"delta":{"reasoning":"fork reasoning"},"finish_reason":"stop"}]}`

	detector := NewChatSilentRefusalDetector(SilentRefusalMinRequestBodyBytes)
	detector.ObservePayload([]byte(payload))
	require.False(t, detector.IsSilentRefusal())
	require.True(t, detector.ShouldReleaseClientOutput())
}
