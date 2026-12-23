package upstream

import (
	"fmt"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// native_response.go separates the client's requested transport from the
// response format selected by a compatible provider. Unary readers have
// already observed usage and restored client-visible models and tools.
// Synthetic delivery never goes back through upstream observation.

// NativeJSON writes a restored unary response in the requested format.
// Build the complete event sequence before the first write so a codec
// error cannot leave half a reply or cause a second generation attempt.
// @project-doc docs/architecture/gateway_request_lifecycle.md#protocol_conversion_boundary
func (c *OutputContext) NativeJSON(proto protocol.ProtocolID, stream bool, status int, contentType string, body []byte) error {
	if !stream {
		c.Data(status, contentType, body)
		return nil
	}
	frames, err := nativeFrames(proto, body)
	if err != nil {
		return fmt.Errorf("encode native response stream: %w", err)
	}
	h := c.Writer.Header()
	h.Del("Content-Length")
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	c.Writer.WriteHeader(http.StatusOK)
	var buf []byte
	for _, f := range frames {
		buf = sse.Append(buf[:0], f)
		c.NextEvent(f.Semantic, f.Terminal)
		if _, err := c.Writer.Write(buf); err != nil {
			break
		}
	}
	c.Writer.Flush()
	return nil
}

// nativeFrames preserves native choice and candidate arrays. Messages
// and Responses use the canonical text, tool and terminal event encoders.
func nativeFrames(proto protocol.ProtocolID, body []byte) ([]sse.Frame, error) {
	if proto == protocol.ProtocolOpenAIChatCompletions {
		chunks, err := wire.ChatResponseChunks(body)
		if err != nil {
			return nil, err
		}
		frames := make([]sse.Frame, 0, len(chunks)+1)
		for i, chunk := range chunks {
			frames = append(frames, sse.Frame{Data: chunk, Semantic: i == 0})
		}
		return append(frames, sse.Frame{Data: []byte("[DONE]"), Terminal: true}), nil
	}
	if proto == protocol.ProtocolGeminiGenerateContent {
		return []sse.Frame{{Data: body, Semantic: true, Terminal: true}}, nil
	}
	reply, err := convert.DecodeResponse(proto, body)
	if err != nil {
		return nil, err
	}
	view := ir.ClientView{Model: reply.Model, Runtime: ir.DefaultRuntime()}
	encoder, err := convert.NewStreamEncoder(proto, view)
	if err != nil {
		return nil, err
	}
	var frames []sse.Frame
	for _, event := range reply.Events() {
		parts, _, err := encoder.Encode(event)
		if err != nil {
			return nil, err
		}
		frames = append(frames, parts...)
	}
	return frames, nil
}
