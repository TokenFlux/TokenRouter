package testkit

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// fakeStreamConverter simulates either clean abnormal error emission or a
// legacy panic on Close so RunTruncatedStreams can be verified under both cases.
type fakeStreamConverter struct {
	panicOnCut int // frame count that triggers a simulated panic on Close, or -1
	seen       int // frames written so far
}

// fakeConverter implements Converter over fakeStreamConverter for harness tests.
type fakeConverter struct {
	panicOnCut int // forwarded to constructed fakeStreamConverter instances
}

// Write records one upstream frame and emits a corresponding Chat chunk on the first write.
func (s *fakeStreamConverter) Write(_ sse.Frame) ([]sse.Frame, []ir.Loss, error) {
	s.seen++
	if s.seen == 1 {
		chunk := sse.Frame{Data: []byte(`{"id":"chat_1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}]}`)}
		return []sse.Frame{chunk}, nil, nil
	}
	return nil, nil, nil
}

// Close emits either a simulated panic, a valid Chat error frame on abnormal
// cause, or finish_reason+[DONE] at normal EOF.
func (s *fakeStreamConverter) Close(cause error) ([]sse.Frame, []ir.Loss, error) {
	if s.panicOnCut >= 0 && s.seen == s.panicOnCut {
		panic("legacy nil pointer on truncated stream")
	}
	if cause != nil {
		return []sse.Frame{
			{Data: []byte(`{"error":{"message":"upstream dropped","type":"server_error"}}`)},
			{Data: []byte("[DONE]"), Terminal: true},
		}, nil, nil
	}
	return []sse.Frame{
		{Data: []byte(`{"id":"chat_1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)},
		{Data: []byte("[DONE]"), Terminal: true},
	}, nil, nil
}

// ConvertRequest returns clientBody unchanged inside a ConvertedRequest for harness testing.
func (f fakeConverter) ConvertRequest(_ ConvertRoute, clientBody []byte) (ConvertedRequest, error) {
	return ConvertedRequest{Body: clientBody}, nil
}

// ConvertResponse returns upstreamBody unchanged inside a ConvertedResponse for harness testing.
func (f fakeConverter) ConvertResponse(_ ConvertRoute, _ ConvertedRequest, upstreamBody []byte) (ConvertedResponse, error) {
	return ConvertedResponse{Body: upstreamBody}, nil
}

// NewStream returns a fresh fakeStreamConverter configured with f.panicOnCut.
func (f fakeConverter) NewStream(_ ConvertRoute, _ ConvertedRequest) (StreamConverter, error) {
	return &fakeStreamConverter{panicOnCut: f.panicOnCut}, nil
}

// TestRunStreamAndTruncatedStreams drives normal stream completion and S7
// prefix truncation across clean and panicking converters. Clean truncations
// must pass AllowAbnormal grammar validation, while panics must be captured in
// TruncationStep.Panicked without crashing the test process.
func TestRunStreamAndTruncatedStreams(t *testing.T) {
	route := ConvertRoute{
		Client:   protocol.ProtocolOpenAIChatCompletions,
		Upstream: protocol.ProtocolAnthropicMessages,
	}
	upstreamFrames := []sse.Frame{
		{Event: "message_start", Data: []byte(`{"type":"message_start"}`)},
		{Event: "content_block_delta", Data: []byte(`{"type":"content_block_delta"}`)},
		{Event: "message_stop", Data: []byte(`{"type":"message_stop"}`)},
	}

	cleanConv := fakeConverter{panicOnCut: -1}
	sc, err := cleanConv.NewStream(route, ConvertedRequest{})
	require.NoError(t, err)
	normalRes, err := RunStream(sc, upstreamFrames, nil)
	require.NoError(t, err)
	require.Empty(t, ValidateChatStream(normalRes.Frames, GrammarOptions{}))

	steps := RunTruncatedStreams(cleanConv, route, ConvertedRequest{}, upstreamFrames, errors.New("cut"))
	require.Len(t, steps, 3)
	for _, st := range steps {
		require.False(t, st.Panicked)
		require.NoError(t, st.Err)
		require.Empty(t, st.GrammarViolations)
	}

	panicConv := fakeConverter{panicOnCut: 1}
	panicSteps := RunTruncatedStreams(panicConv, route, ConvertedRequest{}, upstreamFrames, errors.New("cut"))
	require.False(t, panicSteps[0].Panicked)
	require.True(t, panicSteps[1].Panicked)
	require.Contains(t, panicSteps[1].PanicDetail, "legacy nil pointer")
}
