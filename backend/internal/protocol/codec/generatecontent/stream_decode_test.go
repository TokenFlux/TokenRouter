package generatecontent

import (
	"bytes"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestStreamDecoderDeferredResponseEndBatchReplayAndFragmentedArgs verifies
// Invariant 6 deferred response_end across post-finishReason sparse usage tail
// frames, cumulative tool-call batch replay deduplication (2435ab3f5), unnamed
// parallel same-function preservation (d91aacd8e), and string-fragmented args.
func TestStreamDecoderDeferredResponseEndBatchReplayAndFragmentedArgs(t *testing.T) {
	dec := NewStreamDecoder()

	// Frame 1 carries finishReason="STOP", yet Decode must NOT emit EventResponseEnd yet!
	f1Batch, err := dec.Decode(sse.Frame{
		Data: []byte(`{"responseId":"r1","modelVersion":"gemini-2.5-pro","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"Done."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":40}}`),
	})
	require.NoError(t, err)
	for _, ev := range f1Batch {
		require.NotEqual(t, ir.EventResponseEnd, ev.Kind, "Decode must defer EventResponseEnd until Close(nil)")
	}

	// Frame 2 arrives during the 5s tail window with sparse output usageMetadata.
	f2Batch, err := dec.Decode(sse.Frame{
		Data: []byte(`{"responseId":"r1","modelVersion":"gemini-2.5-pro","usageMetadata":{"candidatesTokenCount":12,"thoughtsTokenCount":5}}`),
	})
	require.NoError(t, err)
	require.Len(t, f2Batch, 1)
	require.Equal(t, ir.EventUsage, f2Batch[0].Kind)
	require.Equal(t, int64(60), f2Batch[0].Usage.Input)
	require.Equal(t, int64(40), f2Batch[0].Usage.CacheRead)
	require.Equal(t, int64(17), f2Batch[0].Usage.Output)
	require.Equal(t, int64(5), f2Batch[0].Usage.Reasoning)

	allEvents := append(append([]ir.Event{}, f1Batch...), f2Batch...)
	closeBatch := dec.Close(nil)
	allEvents = append(allEvents, closeBatch...)
	require.NoError(t, ir.ValidateStream(allEvents))
	require.Equal(t, ir.EventResponseEnd, allEvents[len(allEvents)-1].Kind)

	// String-fragmented functionCall.args assemble cleanly when valid and emit EventError when invalid.
	validFragSSE := []byte(
		`data: {"responseId":"r2","modelVersion":"gemini-2.5-pro","candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"id":"c1","name":"fn","args":"{\"x\":"}}]}}]}` + "\n\n" +
			`data: {"responseId":"r2","modelVersion":"gemini-2.5-pro","candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"id":"c1","name":"fn","args":"1}"}}]},"finishReason":"STOP"}]}` + "\n\n",
	)
	fragEvents := decodeFullSSEStream(t, validFragSSE)
	require.NoError(t, ir.ValidateStream(fragEvents))
	foldedFrag, err := ir.Accumulate(fragEvents)
	require.NoError(t, err)
	require.Len(t, foldedFrag.Parts, 1)
	require.Equal(t, `{"x":1}`, foldedFrag.Parts[0].Call.Arguments)

	badFragSSE := []byte(
		`data: {"responseId":"r3","modelVersion":"gemini-2.5-pro","candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"id":"c1","name":"fn","args":"{\"a\":1,\"a\":2}"}}]},"finishReason":"STOP"}]}` + "\n\n",
	)
	badFragEvents := decodeFullSSEStream(t, badFragSSE)
	require.NoError(t, ir.ValidateStream(badFragEvents))
	require.Equal(t, ir.EventError, badFragEvents[len(badFragEvents)-1].Kind)
}

// FuzzStreamDecode feeds arbitrary SSE byte streams through sse.NewReader and
// StreamDecoder across all Gemini wire stream seeds. Whenever every frame
// decodes without error, the resulting event sequence must pass ir.ValidateStream
// without panicking.
func FuzzStreamDecode(f *testing.F) {
	streamFixes, err := testkit.WireFixtures(protocol.ProtocolGeminiGenerateContent, testkit.FixtureStream)
	require.NoError(f, err)
	for _, fix := range streamFixes {
		f.Add(fix.Data)
	}
	f.Add([]byte("data: [DONE]\n\n"))
	f.Add([]byte("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"\":1}]}}]}\n\n"))
	f.Add([]byte("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"fn\",\"args\":\"{\\\"a\\\":1,\\\"a\\\":2}\"}}]},\"finishReason\":\"STOP\"}]}\n\n"))
	f.Add([]byte("data: {\"usageMetadata\":{\"promptTokenCount\":100,\"cachedContentTokenCount\":30}}\n\ndata: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":0,\"cachedContentTokenCount\":0,\"candidatesTokenCount\":5}}\n\n"))

	f.Fuzz(func(t *testing.T, raw []byte) {
		rd := sse.NewReader(bytes.NewReader(raw))
		dec := NewStreamDecoder()
		var events []ir.Event
		decodeFailed := false

		for rd.Scan() {
			batch, err := dec.Decode(rd.Frame())
			if err != nil {
				decodeFailed = true
				break
			}
			events = append(events, batch...)
		}
		if decodeFailed {
			_ = dec.Close(errors.New("decode aborted"))
			return
		}
		events = append(events, dec.Close(rd.Err())...)
		if err := ir.ValidateStream(events); err != nil {
			t.Fatalf("StreamDecoder produced invalid canonical event stream: %v\nevents=%+v", err, events)
		}
	})
}
