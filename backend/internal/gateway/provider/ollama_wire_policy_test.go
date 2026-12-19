package provider

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// TestApplyOllamaCloudRawChatCompletionsRequestPreservesOutputBeforeResolution
// supplies an oversized output request before final attribute resolution.
// Ollama normalization keeps its output limit, while ordinary endpoints,
// absent Chat routing, and empty bodies retain their existing representation.
func TestApplyOllamaCloudRawChatCompletionsRequestPreservesOutputBeforeResolution(t *testing.T) {
	body := []byte(`{"model":"deepseek-chat","max_tokens":100000}`)

	// Output caps are applied after the final capabilities are resolved.
	ollama := ollamaCloudRawChatCompletionsTestProvider()
	require.JSONEq(t, `{"model":"deepseek-chat","max_tokens":100000}`,
		string(ApplyOllamaCloudRawChatCompletionsRequest(ollama, body)))

	// The official DeepSeek endpoint stays byte-for-byte unchanged even when Chat is forced.
	official := rawChatCompletionsTestProvider()
	official.Record.Credentials["base_url"] = "https://api.deepseek.com"
	official.Record.Extra = map[string]any{
		providercore.ExtraKeyTextRouteMode: string(providercore.TextRouteModeForceChatCompletions),
	}
	require.Equal(t, body, ApplyOllamaCloudRawChatCompletionsRequest(official, body))

	// An Ollama endpoint without a Chat routing override skips normalization.
	noForce := ollamaCloudRawChatCompletionsTestProvider()
	noForce.Record.Extra = nil
	require.Equal(t, body, ApplyOllamaCloudRawChatCompletionsRequest(noForce, body))

	// Empty bodies retain their nil or empty representation.
	require.Equal(t, []byte(nil), ApplyOllamaCloudRawChatCompletionsRequest(ollama, nil))
	require.Equal(t, []byte{}, ApplyOllamaCloudRawChatCompletionsRequest(ollama, []byte{}))
}

// ollamaCloudRawChatCompletionsTestProvider constructs a cloud API Key target
// with explicit forced Chat routing.
func ollamaCloudRawChatCompletionsTestProvider() *ExecutionProvider {
	return &ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, ID: 143,
			Name:     "DeepSeek Ollama",
			Platform: capability.PlatformOpenAI,
			Type:     capability.ProviderTypeAPIKey,
			Credentials: map[string]any{
				"api_key":  "sk-test",
				"base_url": "https://ollama.com",
			},
			Extra: map[string]any{
				providercore.ExtraKeyTextRouteMode: string(providercore.TextRouteModeForceChatCompletions),
			},
		},
	}
}

// rawChatCompletionsTestProvider constructs an OpenAI API Key fixture with a
// custom upstream URL.
func rawChatCompletionsTestProvider() *ExecutionProvider {
	return &ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, ID: 101,
			Name:        "raw-openai-apikey",
			Platform:    capability.PlatformOpenAI,
			Type:        capability.ProviderTypeAPIKey,
			Concurrency: 1,
			Credentials: map[string]any{
				"api_key":  "sk-test",
				"base_url": "http://upstream.example",
			},
		},
	}
}
