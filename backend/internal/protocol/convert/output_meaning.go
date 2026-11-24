package convert

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// output_meaning.go derives Semantic and Terminal frame annotations and
// stream/response content observations directly from structured IR events and
// typed Responses wire event envelopes without re-parsing output JSON via gjson.
// Gateway streaming loops buffer non-semantic leading frames so retryable
// upstream failures before visible content or tool calls still failover cleanly,
// and rely on Terminal to stop SSE keepalives and mark stream completion.
//
// Computing delivery flags from structured event kinds covers function, custom,
// and client_search tool calls, visible text, reasoning, and refusal deltas,
// and all normal or error terminal frames ([DONE], message_stop,
// response.completed, response.incomplete, response.failed, error, and Chat
// error chunks) that legacy line heuristics missed.

// wireResponsesStreamProbe decodes minimal top-level fields from a native
// OpenAI Responses SSE JSON payload for same-protocol tool stream classification.
type wireResponsesStreamProbe struct {
	Type            string                `json:"type"`                       // Responses SSE event discriminator
	Object          string                `json:"object,omitzero"`            // top-level object tag on bare response envelopes
	Delta           string                `json:"delta,omitzero"`             // incremental text or argument delta
	PartialImageB64 string                `json:"partial_image_b64,omitzero"` // incremental base64 image preview on partial_image events
	Item            *wireResponsesItemTag `json:"item,omitzero"`              // added or completed output item header
	Error           jsontext.Value        `json:"error,omitzero"`             // top-level error object on bare error frames
}

// wireResponsesItemTag captures the discriminator and summary-less reasoning
// fields of an item on response.output_item.added or response.output_item.done.
type wireResponsesItemTag struct {
	Type             string           `json:"type"`                       // function_call, custom_tool_call, tool_search_call, message, or reasoning
	Summary          []jsontext.Value `json:"summary,omitzero"`           // reasoning summary blocks when present
	Content          []jsontext.Value `json:"content,omitzero"`           // reasoning content blocks when present
	EncryptedContent string           `json:"encrypted_content,omitzero"` // continuity ciphertext on summary-less reasoning items
}

// outputObserver tracks cumulative content flags and validates Semantic and
// Terminal frame flags across a sequential IR event stream.
type outputObserver struct {
	hasContent  bool // true once visible text, reasoning, refusal, or callable tool call appeared
	hasText     bool // true once non-empty visible PartText content appeared
	hasToolCall bool // true once at least one non-hosted PartToolCall appeared
}

// observeAndAnnotate updates o from ev and enforces structural Semantic and
// Terminal invariants on frames emitted by the client StreamEncoder for ev.
// Non-terminal events clear premature Terminal flags, while terminal events
// mark the final frame Terminal so gateway keepalive loops stop cleanly.
func (o *outputObserver) observeAndAnnotate(ev ir.Event, frames []sse.Frame) {
	switch ev.Kind {
	case ir.EventPartStart:
		if ev.Part != nil {
			o.observePart(*ev.Part)
		}
		clearPrematureTerminal(frames)

	case ir.EventPartDelta:
		if ev.Delta != nil {
			if ev.Delta.Text != "" {
				o.hasContent = true
			}
			if ev.Delta.Arguments != "" {
				o.hasContent = true
			}
		}
		clearPrematureTerminal(frames)

	case ir.EventPartEnd:
		if ev.Part != nil {
			o.observePart(*ev.Part)
		}
		clearPrematureTerminal(frames)

	case ir.EventResponseStart, ir.EventUsage:
		for i := range frames {
			frames[i].Semantic = false
			frames[i].Terminal = false
		}

	case ir.EventResponseEnd:
		for i := range frames {
			frames[i].Terminal = i == len(frames)-1
		}

	case ir.EventError:
		for i := range frames {
			frames[i].Semantic = false
			frames[i].Terminal = i == len(frames)-1
		}
	}
}

// observePart updates cumulative content, text, and callable tool flags from p.
func (o *outputObserver) observePart(p ir.Part) {
	switch p.Kind {
	case ir.PartText:
		if p.Text != "" {
			o.hasContent = true
			o.hasText = true
		}
	case ir.PartRefusal:
		if p.Text != "" {
			o.hasContent = true
		}
	case ir.PartReasoning:
		if p.Reasoning != nil {
			if strings.Join(p.Reasoning.Segments, "") != "" ||
				(p.Reasoning.Token != nil && p.Reasoning.Token.Data != "") {
				o.hasContent = true
			}
		}
	case ir.PartToolCall:
		if p.Call != nil && p.Call.Tool.Kind != ir.ToolHosted {
			o.hasContent = true
			o.hasToolCall = true
		}
	}
}

// clearPrematureTerminal ensures non-terminal IR events never emit frames with Terminal=true.
func clearPrematureTerminal(frames []sse.Frame) {
	for i := range frames {
		frames[i].Terminal = false
	}
}

// ResponseHasSemanticContent reports whether resp carries any non-empty visible
// text, refusal message, reasoning text or continuity token, or non-hosted tool
// invocation. Nil responses and empty completions return false.
func ResponseHasSemanticContent(resp *ir.Response) bool {
	if resp == nil {
		return false
	}
	var obs outputObserver
	for _, p := range resp.Parts {
		obs.observePart(p)
		if obs.hasContent {
			return true
		}
	}
	return false
}

// classifyResponsesWireFrame inspects a single native Responses SSE payload
// using encoding/json/v2 and returns its trimmed event type alongside Semantic
// and Terminal flags for NewResponsesToolStream. Non-JSON sentinels such as
// [DONE] mark Terminal=true without failing.
func classifyResponsesWireFrame(payload []byte) (string, bool, bool) {
	return classifyResponsesWireFrameWithEvent(payload, "")
}

// classifyResponsesWireFrameWithEvent inspects a single native Responses SSE
// payload and optional SSE event header, falling back to fallbackEvent when the
// JSON payload omits a top-level type discriminator. Non-empty text, reasoning,
// callable tool, and hosted-tool preview or argument deltas mark Semantic=true
// so gateway streaming loops flush live progress immediately. Lifecycle
// completion, cancellation, error events, and [DONE] sentinels mark
// Terminal=true so keepalive timers terminate cleanly.
func classifyResponsesWireFrameWithEvent(payload []byte, fallbackEvent string) (string, bool, bool) {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 {
		return "", false, false
	}
	if bytes.Equal(trimmed, []byte("[DONE]")) {
		return "", false, true
	}

	var probe wireResponsesStreamProbe
	if err := json.Unmarshal(trimmed, &probe, jsontext.AllowInvalidUTF8(true)); err != nil {
		// Treat non-JSON or malformed upstream lines as passive frames rather than
		// aborting stream classification on vendor keepalive or comment payloads.
		return "", false, false
	}
	evType := strings.TrimSpace(probe.Type)
	if evType == "" && strings.TrimSpace(fallbackEvent) != "" {
		evType = strings.TrimSpace(fallbackEvent)
	}
	switch evType {
	case "response.completed", "response.done", "response.incomplete",
		"response.failed", "response.cancelled", "response.canceled", "error":
		return evType, false, true

	case "response.output_text.delta", "response.refusal.delta",
		"response.reasoning_summary_text.delta", "response.reasoning_text.delta",
		"response.function_call_arguments.delta", "response.custom_tool_call_input.delta",
		"response.mcp_call_arguments.delta", "response.code_interpreter_call_code.delta",
		"response.audio.delta", "response.audio_transcript.delta":
		return evType, probe.Delta != "", false

	case "response.image_generation_call.partial_image":
		return evType, probe.PartialImageB64 != "", false

	case "response.output_item.added":
		if probe.Item != nil {
			switch strings.TrimSpace(probe.Item.Type) {
			case "function_call", "custom_tool_call", "tool_search_call":
				return evType, true, false
			}
		}
		return evType, false, false

	case "response.output_item.done":
		if probe.Item != nil && strings.TrimSpace(probe.Item.Type) == "reasoning" &&
			probe.Item.EncryptedContent != "" && len(probe.Item.Summary) == 0 && len(probe.Item.Content) == 0 {
			return evType, true, false
		}
		return evType, false, false

	case "":
		if len(probe.Error) > 0 && probe.Error.Kind() != 'n' {
			return "", false, true
		}
		return "", false, false

	default:
		return evType, false, false
	}
}
