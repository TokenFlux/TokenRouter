package convert

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	protocolqoder "github.com/TokenFlux/TokenRouter/internal/protocol/qoder"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// stream_test.go tests Summary.UsageState monotonicity, lifecycle flags
// (Started and Terminated), Stream.Drain telemetry updates, Buffer.Summary,
// and Qoder inner wrapper model extraction.

func newStreamTestExchange(t *testing.T, client, upstreamProto protocol.ProtocolID) *Exchange {
	t.Helper()
	ex, err := NewExchange(
		[]byte(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		Options{
			Route: Route{
				Client:   client,
				Upstream: upstreamProto,
				Dialect:  ir.Dialect{Name: "test"},
			},
			ClientModel: "gpt-5",
			Runtime:     ir.DefaultRuntime(),
		},
	)
	require.NoError(t, err)
	_, err = ex.UpstreamRequest()
	require.NoError(t, err)
	return ex
}

func TestStreamSummaryUsageStateAndLifecycle(t *testing.T) {
	ex := newStreamTestExchange(t, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolAnthropicMessages)
	s := ex.Stream()

	require.Equal(t, protocol.UsageMissing, s.Summary().UsageState)
	require.False(t, s.Summary().Started)
	require.False(t, s.Summary().Terminated)

	_, err := s.Write(sse.Frame{
		Event: "message_start",
		Data:  []byte(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"usage":{"input_tokens":0,"output_tokens":0}}}`),
	})
	require.NoError(t, err)
	sum := s.Summary()
	require.True(t, sum.Started)
	require.False(t, sum.Terminated)
	require.Equal(t, "claude-sonnet-4-6", sum.Model)
	require.Equal(t, protocol.UsageValid, sum.UsageState)

	// Invalid trailing usage must not downgrade UsageValid.
	_, _ = s.Write(sse.Frame{
		Event: "message_delta",
		Data:  []byte(`{"type":"message_delta","usage":{"output_tokens":"not-a-number"}}`),
	})
	require.Equal(t, protocol.UsageValid, s.Summary().UsageState)

	_, err = s.Write(sse.Frame{
		Event: "message_delta",
		Data:  []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}`),
	})
	require.NoError(t, err)
	_, err = s.Write(sse.Frame{Event: "message_stop", Data: []byte(`{"type":"message_stop"}`)})
	require.NoError(t, err)
	sum = s.Summary()
	require.True(t, sum.Terminated)
	require.Equal(t, protocol.UsageValid, sum.UsageState)
	require.Equal(t, int64(7), sum.Usage.Output)
}

func TestStreamDrainAndBufferSummary(t *testing.T) {
	ex := newStreamTestExchange(t, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolAnthropicMessages)
	s := ex.Stream()

	require.NoError(t, s.Drain(sse.Frame{
		Event: "message_start",
		Data:  []byte(`{"type":"message_start","message":{"id":"msg_2","type":"message","role":"assistant","model":"claude-opus-4-6","content":[],"usage":{"input_tokens":12,"output_tokens":0}}}`),
	}))
	require.NoError(t, s.Drain(sse.Frame{
		Event: "content_block_start",
		Data:  []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
	}))
	require.NoError(t, s.Drain(sse.Frame{
		Event: "content_block_delta",
		Data:  []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`),
	}))
	require.NoError(t, s.Drain(sse.Frame{
		Event: "content_block_stop",
		Data:  []byte(`{"type":"content_block_stop","index":0}`),
	}))
	require.NoError(t, s.Drain(sse.Frame{
		Event: "message_delta",
		Data:  []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`),
	}))
	sum := s.Summary()
	require.True(t, sum.Started)
	require.True(t, sum.HasContent)
	require.Equal(t, protocol.UsageValid, sum.UsageState)
	require.Equal(t, int64(12), sum.Usage.Input)
	require.Equal(t, int64(5), sum.Usage.Output)
	require.Empty(t, streamLosses(s), "Drain skips client encoding")

	bufEx := newStreamTestExchange(t, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolOpenAIChatCompletions)
	buf := bufEx.Buffer()
	require.NoError(t, buf.Write(sse.Frame{
		Data: []byte(`{"id":"chatcmpl_1","object":"chat.completion.chunk","model":"gpt-5","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"}}],"usage":null}`),
	}))
	require.Equal(t, protocol.UsageMissing, buf.Summary().UsageState, "explicit null usage stays UsageMissing")
	require.True(t, buf.Summary().HasContent)

	require.NoError(t, buf.Write(sse.Frame{
		Data: []byte(`{"id":"chatcmpl_1","object":"chat.completion.chunk","model":"gpt-5","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":0,"total_tokens":3}}`),
	}))
	require.Equal(t, protocol.UsageValid, buf.Summary().UsageState)
}

func TestInspectFrameUsageStateAndQoderInnerModel(t *testing.T) {
	require.Equal(t, protocol.UsageMissing, inspectFrameUsageState(protocol.ProtocolOpenAIChatCompletions, []byte(`{"choices":[],"usage":null}`)))
	require.Equal(t, protocol.UsageValid, inspectFrameUsageState(protocol.ProtocolOpenAIResponses, []byte(`{"response":{"usage":{"input_tokens":0,"output_tokens":0}}}`)))
	require.Equal(t, protocol.UsageInvalid, inspectFrameUsageState(protocol.ProtocolAnthropicMessages, []byte(`{"usage":{"output_tokens":"bad"}}`)))
	require.Equal(t, protocol.UsageInvalid, inspectFrameUsageState(protocol.ProtocolAnthropicMessages, []byte(`{"usage":{"output_tokens":1,"output_tokens":2}}`)))
	require.Equal(t, protocol.UsageMissing, inspectFrameUsageState(protocol.ProtocolAnthropicMessages, []byte(`{"delta":{"text":"usage text"}}`)))

	var tracker summaryTracker
	// APIError wrapper frames must not populate Model.
	tracker.observeFrame(protocol.ProtocolQoderChat, []byte(`{"body":"{\"model\":\"error-model\"}"}`), &protocolqoder.APIError{StatusCode: 500}, false)
	require.Empty(t, tracker.snapshot().Model)

	tracker.observeFrame(protocol.ProtocolQoderChat, []byte(`{"body":"{\"model\":\"qwen-coder-plus\"}"}`), nil, false)
	require.Equal(t, "qwen-coder-plus", tracker.snapshot().Model)

	// First non-empty inner model wins.
	tracker.observeFrame(protocol.ProtocolQoderChat, []byte(`{"body":"{\"model\":\"other-model\"}"}`), nil, false)
	require.Equal(t, "qwen-coder-plus", tracker.snapshot().Model)

	tracker.recordEvent(ir.Event{Kind: ir.EventError, Err: &ir.StreamError{Message: "boom"}}, false)
	require.True(t, tracker.snapshot().Terminated)
}
