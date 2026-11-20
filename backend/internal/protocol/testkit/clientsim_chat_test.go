package testkit

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// TestSimulateChatNextTurn folds streamed Chat Completions reasoning_content and
// tool_calls chunks across preserve_reasoning and drop_unknown variants. The
// preserved variant must satisfy deepseek-thinking validation, while drop_unknown
// must omit reasoning_content and still pass standard Chat validation.
func TestSimulateChatNextTurn(t *testing.T) {
	prevReq := []byte(`{
		"model": "deepseek-reasoner",
		"tools": [{"type": "function", "function": {"name": "read_doc"}}],
		"messages": [{"role": "user", "content": "Check docs"}]
	}`)
	frames := []sse.Frame{
		{Data: []byte(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-reasoner","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"Reading doc first"}}]}`)},
		{Data: []byte(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-reasoner","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"read_doc","arguments":"{\"id\":1}"}}]}}]}`)},
		{Data: []byte(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-reasoner","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)},
		{Data: []byte("[DONE]")},
	}

	preservedReq, err := SimulateNextTurn(protocol.ProtocolOpenAIChatCompletions, TurnInput{
		PrevRequest:              prevReq,
		ResponseFrames:           frames,
		SynthesizeMissingOutputs: true,
		Variant:                  SimVariantChatPreserveReasoning,
	})
	require.NoError(t, err)
	require.Empty(t, ValidateChatRequest(preservedReq, RequestValidationOptions{DialectRules: []string{"deepseek-thinking"}}))

	droppedReq, err := SimulateNextTurn(protocol.ProtocolOpenAIChatCompletions, TurnInput{
		PrevRequest:              prevReq,
		ResponseFrames:           frames,
		SynthesizeMissingOutputs: true,
		Variant:                  SimVariantChatDropUnknown,
	})
	require.NoError(t, err)
	require.Empty(t, ValidateChatRequest(droppedReq, RequestValidationOptions{}))
	require.NotContains(t, string(droppedReq), "reasoning_content")
}
