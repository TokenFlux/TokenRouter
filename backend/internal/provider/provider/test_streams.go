package provider

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// test_streams.go presents protocol events as provider-test previews.
// Preview content is emitted immediately. Only completion evidence for the
// selected protocol authorizes test success. A transport EOF alone cannot
// restore an unavailable provider.

// TestStreamOutput converts platform stream data into synchronous provider test
// events.
type TestStreamOutput struct{}

// wireQoderProbeChatDelta extracts visible delta.content from converted Chat
// SSE chunks during Qoder connection probe streaming.
type wireQoderProbeChatDelta struct {
	Content string `json:"content,omitzero"` // incremental visible assistant text
}

// wireQoderProbeChatChoice extracts one choice delta from a converted Chat SSE chunk.
type wireQoderProbeChatChoice struct {
	Delta wireQoderProbeChatDelta `json:"delta,omitzero"` // choice delta payload
}

// wireQoderProbeChatChunk decodes converted Chat Completions SSE chunks emitted
// by TestStreamOutput.Qoder without unmarshaling through map[string]any.
type wireQoderProbeChatChunk struct {
	Choices []wireQoderProbeChatChoice `json:"choices,omitzero"` // converted Chat choices array
}

// Gemini previews the first candidate, including its final text or image.
func (s TestStreamOutput) Gemini(c *TestRun, body io.Reader) error {
	return s.preview(c, body, protocol.ProtocolGeminiGenerateContent)
}

// Anthropic requires the Messages terminal even on a clean EOF.
func (s TestStreamOutput) Anthropic(c *TestRun, body io.Reader) error {
	return s.preview(c, body, protocol.ProtocolAnthropicMessages)
}

// ChatCompletions accepts finish_reason when a relay omits [DONE].
func (s TestStreamOutput) ChatCompletions(c *TestRun, body io.Reader) error {
	return s.preview(c, body, protocol.ProtocolOpenAIChatCompletions)
}

// Responses requires a completed response before the SSE transport ends.
func (s TestStreamOutput) Responses(c *TestRun, body io.Reader) error {
	return s.preview(c, body, protocol.ProtocolOpenAIResponses)
}

// preview uses a bounded SSE reader, including a valid last frame at EOF.
// An explicit failure takes precedence over a finish marker on the same frame.
func (s TestStreamOutput) preview(c *TestRun, body io.Reader, proto protocol.ProtocolID) error {
	reader := sse.NewReaderWithOptions(body, sse.ReaderOptions{MaxFrameBytes: upstream.DefaultSSELineLimit, EmitEmptyErrorEvent: true})
	seenJSON, complete := false, false
	for reader.Scan() {
		if err := c.Context.Err(); err != nil {
			return err
		}
		frame := reader.Frame()
		if bytes.Equal(bytes.TrimSpace(frame.Data), []byte("[DONE]")) && frame.Event != "error" {
			complete = proto != protocol.ProtocolOpenAIResponses
			break
		}
		data, facts, ok := protocol.ParseEvent(proto, frame.Event, frame.Data)
		if !ok {
			if proto == protocol.ProtocolOpenAIChatCompletions {
				return s.Error(c, "Invalid Chat Completions response from /v1/chat/completions: expected JSON data")
			}
			return s.Error(c, "Invalid upstream event")
		}
		seenJSON = true
		if facts.Failed || facts.Incomplete {
			msg := strings.TrimSpace(facts.Error.Get("message").String())
			if msg == "" {
				msg = "Upstream probe failed"
			}
			switch proto {
			case protocol.ProtocolOpenAIChatCompletions:
				msg = "Chat Completions API (/v1/chat/completions) error: " + msg
			case protocol.ProtocolAnthropicMessages:
				if c.SuppressCompletion() {
					msg = "Adaptive Anthropic endpoint error: " + msg
				}
			}
			return s.Error(c, msg)
		}
		switch proto {
		case protocol.ProtocolGeminiGenerateContent:
			if wrapped := data.Get("response"); wrapped.IsObject() {
				data = wrapped
			}
			for _, part := range data.Get("candidates.0.content.parts").Array() {
				s.content(c, part.Get("text").String())
				mimeType := part.Get("inlineData.mimeType").String()
				if image := part.Get("inlineData.data").String(); image != "" && strings.HasPrefix(strings.ToLower(mimeType), "image/") {
					s.SendEvent(c, providercore.TestEvent{Type: "image", ImageURL: "data:" + mimeType + ";base64," + image, MimeType: mimeType})
				}
			}
		case protocol.ProtocolAnthropicMessages:
			if facts.Type == "content_block_delta" {
				s.content(c, data.Get("delta.text").String())
			}
		case protocol.ProtocolOpenAIChatCompletions:
			for _, choice := range data.Get("choices").Array() {
				s.content(c, choice.Get("delta.content").String())
				s.content(c, choice.Get("message.content").String())
			}
		case protocol.ProtocolOpenAIResponses:
			if facts.Type == "response.output_text.delta" {
				s.content(c, data.Get("delta").String())
			}
		}
		if facts.Completed {
			complete = true
			// Chat can carry additional choices or usage up to [DONE].
			if proto != protocol.ProtocolOpenAIChatCompletions {
				break
			}
		}
	}
	if err := reader.Err(); err != nil {
		return s.Error(c, fmt.Sprintf("Stream read error: %s", err))
	}
	if !complete {
		switch proto {
		case protocol.ProtocolOpenAIChatCompletions:
			if !seenJSON {
				return s.Error(c, "Invalid Chat Completions response from /v1/chat/completions: expected SSE JSON data")
			}
			return s.Error(c, "Chat Completions stream from /v1/chat/completions ended before [DONE]")
		case protocol.ProtocolOpenAIResponses:
			return s.Error(c, "Stream ended before response.completed")
		case protocol.ProtocolAnthropicMessages:
			if c.SuppressCompletion() {
				return s.Error(c, "Adaptive Anthropic stream ended before message_stop")
			}
			return s.Error(c, "Anthropic stream ended before message_stop")
		default:
			return s.Error(c, "Gemini stream ended before finishReason")
		}
	}
	if proto == protocol.ProtocolOpenAIChatCompletions {
		s.SendEvent(c, providercore.TestEvent{Type: "status", Text: "Verified through /v1/chat/completions"})
	}
	s.SendEvent(c, providercore.TestEvent{Type: "test_complete", Success: true})
	return nil
}

// content forwards nonempty text without buffering the response.
func (s TestStreamOutput) content(c *TestRun, text string) {
	if text != "" {
		s.SendEvent(c, providercore.TestEvent{Type: "content", Text: text})
	}
}

// Qoder decodes a Qoder COSY SSE response stream through protocol/sse and
// protocol/convert, emits visible text deltas as probe content events, and
// closes body on exit. Nil bodies, wrapped upstream API errors, malformed SSE
// payloads, reader errors, and EOF before any parsed event return a probe error.
//
// Explicit [DONE] or message_stop termination completes immediately, while
// clean EOF after at least one parsed Qoder content, reasoning, tool, or usage
// frame also completes after flushing any buffered text suffix.
func (s TestStreamOutput) Qoder(c *TestRun, body io.ReadCloser) error {
	if body == nil {
		return s.Error(c, "Qoder response body is nil")
	}
	// Ignore response-body close errors on exit because stream event parsing and
	// scanner state determine the connection probe outcome.
	defer func() { _ = body.Close() }()

	exchange, err := convert.NewExchange(
		[]byte(`{"model":"qoder-probe","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"probe"}]}`),
		convert.Options{
			Route: convert.Route{
				Client:   protocol.ProtocolOpenAIChatCompletions,
				Upstream: protocol.ProtocolQoderChat,
			},
			Runtime: ir.DefaultRuntime(),
		},
	)
	if err != nil {
		return s.Error(c, err.Error())
	}
	stream := exchange.Stream()
	reader := sse.NewReaderLimit(body, upstream.DefaultSSELineLimit)
	seenEvent := false

	emitChatChunkDeltas := func(frames []sse.Frame) (sawTerminal bool) {
		for _, f := range frames {
			if f.Event == "error" {
				continue
			}
			trimmed := bytes.TrimSpace(f.Data)
			if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) {
				if f.Terminal {
					sawTerminal = true
				}
				continue
			}
			var chunk wireQoderProbeChatChunk
			if jsonv2.Unmarshal(trimmed, &chunk, jsontext.AllowInvalidUTF8(true)) == nil {
				for _, ch := range chunk.Choices {
					if ch.Delta.Content != "" {
						seenEvent = true
						s.SendEvent(c, providercore.TestEvent{Type: "content", Text: ch.Delta.Content})
					}
				}
			}
			if f.Terminal {
				sawTerminal = true
			}
		}
		return sawTerminal
	}

	for reader.Scan() {
		frame := reader.Frame()
		if len(bytes.TrimSpace(frame.Data)) == 0 {
			continue
		}
		batch, wErr := stream.Write(frame)
		if wErr != nil {
			return s.Error(c, wErr.Error())
		}
		summary := stream.Summary()
		if len(batch) > 0 || summary.HasContent || summary.Usage != nil {
			seenEvent = true
		}
		if emitChatChunkDeltas(batch) {
			s.SendEvent(c, providercore.TestEvent{Type: "test_complete", Success: true})
			return nil
		}
	}
	if err := reader.Err(); err != nil {
		return s.Error(c, fmt.Sprintf("Qoder stream read error: %s", err.Error()))
	}
	// Flush any buffered text suffix at clean EOF while ignoring missing-terminal
	// Close errors so Qoder probes still succeed after at least one parsed event.
	if tail, closeErr := stream.Close(nil); closeErr == nil {
		_ = emitChatChunkDeltas(tail)
	}
	if seenEvent {
		s.SendEvent(c, providercore.TestEvent{Type: "test_complete", Success: true})
		return nil
	}
	return s.Error(c, "Qoder stream ended before any response")
}

// SendEvent emits a typed event unless an intermediate completion is
// suppressed. Sink failures are logged and remain retained by TestRun for
// Result, while content, status, and error events remain eligible during
// suppression.
func (s TestStreamOutput) SendEvent(c *TestRun, event providercore.TestEvent) {
	if event.Type == "test_complete" && c.SuppressCompletion() {
		return
	}
	// SendEvent cannot return a write failure to every parser call site. Log it
	// while TestRun retains the first error and cancels cooperative upstream execution.
	if err := c.Emit(event); err != nil {
		logging.LegacyPrintf("provider.test_streams", "failed to write SSE event: %v", err)
	}
}

// Error logs and emits the supplied probe failure, then returns an error with
// that message. A sink failure stays in TestRun for final Result handling
// rather than replacing this diagnostic message.
func (s TestStreamOutput) Error(c *TestRun, errorMsg string) error {
	logging.LegacyPrintf("provider.test_streams", "Provider test error: %s", errorMsg)
	s.SendEvent(c, providercore.TestEvent{Type: "error", Error: errorMsg})
	return fmt.Errorf("%s", errorMsg)
}
