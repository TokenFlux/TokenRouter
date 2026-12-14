package openai

import (
	"strings"
)

// test_payload.go builds Responses and Chat Completions payloads for provider
// text probes. Both formats send one user message. Responses probes select
// instructions from the outgoing model and disable storage for the ChatGPT
// OAuth endpoint. Chat probes request usage in the stream instead.

// TestResponsesPayload builds a streaming Responses probe for the final mapped
// modelID. The payload retains its spelling and uses the same default instructions
// as managed requests. A blank user prompt becomes hi and OAuth disables storage.
func TestResponsesPayload(modelID string, prompt string, isOAuth bool) map[string]any {
	testPrompt := strings.TrimSpace(prompt)
	if testPrompt == "" {
		testPrompt = "hi"
	}
	payload := map[string]any{
		"model":        modelID,
		"instructions": DefaultCodexSynthInstructions(modelID),
		"input": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{
						"type": "input_text",
						"text": testPrompt,
					},
				},
			},
		},
		"stream": true,
	}

	// OAuth probes target internal ChatGPT Responses, which expects disabled
	// storage; API-key probes keep the standard request field selection for that provider.
	if isOAuth {
		payload["store"] = false
	}

	return payload
}

// TestChatCompletionsPayload builds a streaming Chat probe with one user
// message and the supplied modelID. Prompt is trimmed and blank input becomes
// hi, matching the ordinary probe content used for Responses.
func TestChatCompletionsPayload(modelID string, prompt string) map[string]any {
	testPrompt := strings.TrimSpace(prompt)
	if testPrompt == "" {
		testPrompt = "hi"
	}

	return map[string]any{
		"model": modelID,
		"messages": []map[string]any{
			{
				"role":    "user",
				"content": testPrompt,
			},
		},
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
}
