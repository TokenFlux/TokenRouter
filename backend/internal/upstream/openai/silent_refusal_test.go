package openai

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// TestOpenAIChatReasoningAliasForkConsumers decodes a Chat chunk using the
// compatible reasoning alias and stop finish. It checks bridge output-start
// recognition and detector output release while preventing silent-refusal
// classification.
func TestOpenAIChatReasoningAliasForkConsumers(t *testing.T) {
	payload := `{"id":"chatcmpl-alias","model":"reasoning-model","choices":[{"index":0,"delta":{"reasoning":"fork reasoning"},"finish_reason":"stop"}]}`
	var chunk protocolopenai.ChatCompletionsChunk
	require.NoError(t, json.Unmarshal([]byte(payload), &chunk))
	require.NotNil(t, chunk.Choices[0].Delta.ReasoningText())

	detector := NewChatSilentRefusalDetector(SilentRefusalMinRequestBodyBytes)
	detector.ObserveChatChunk(chunk)
	require.False(t, detector.IsSilentRefusal())
	require.True(t, detector.ShouldReleaseClientOutput())
}
