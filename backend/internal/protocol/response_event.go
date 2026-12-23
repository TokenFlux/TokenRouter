package protocol

import (
	"strings"

	"github.com/tidwall/gjson"
)

// response_event.go identifies explicit protocol outcomes independently of
// transport status, usage, health decisions and client presentation.

// EventFacts describes one validated JSON frame. Error borrows the input.
// A terminal marker is not evidence of valid usage or billable output.
type EventFacts struct {
	Type       string       // JSON event name, falling back to the SSE label
	Error      gjson.Result // original diagnostic payload, if present
	Failed     bool         // explicit upstream failure, including a terminal without details
	Incomplete bool         // incomplete or canceled Responses event
	Completed  bool         // successful terminal marker on this frame
}

// HasErrorValue checks an error member of a validated envelope. Some
// compatible providers include an empty object even on successful receipts.
func HasErrorValue(value gjson.Result) bool {
	if value.Type == gjson.Null {
		return false
	}
	if value.IsObject() || value.IsArray() {
		found := false
		value.ForEach(func(_, field gjson.Result) bool {
			found = field.Type != gjson.Null && (field.Type != gjson.String || strings.TrimSpace(field.String()) != "")
			return !found
		})
		return found
	}
	return value.Type != gjson.False && strings.TrimSpace(value.String()) != ""
}

// HasErrorObject inspects only the top-level error. An explicit failure
// retains its meaning even if the provider omits its details.
func HasErrorObject(body []byte) bool {
	v := gjson.GetBytes(body, "error")
	if !v.IsObject() {
		return false
	}
	return (HasErrorValue(v) || gjson.GetBytes(body, "status").String() == "failed" || gjson.GetBytes(body, "type").String() == "error") && gjson.ValidBytes(body)
}

// ParseEvent decodes a single JSON object. Malformed data never contributes
// completion evidence. The returned value and facts refer to the same frame.
func ParseEvent(proto ProtocolID, event string, raw []byte) (gjson.Result, EventFacts, bool) {
	if !gjson.ValidBytes(raw) {
		return gjson.Result{}, EventFacts{}, false
	}
	data := gjson.ParseBytes(raw)
	if !data.IsObject() {
		return gjson.Result{}, EventFacts{}, false
	}
	return data, InspectEvent(proto, event, data), true
}

// InspectEvent examines only the protocol envelope. Callers validate JSON
// before passing data and handle non-JSON sentinels such as [DONE] separately.
// An error wins over completion even if the body also contains generated text.
func InspectEvent(proto ProtocolID, event string, data gjson.Result) EventFacts {
	event = strings.TrimSpace(event)
	kind := strings.TrimSpace(data.Get("type").String())
	if kind == "" {
		kind = event
	}
	facts := EventFacts{Type: kind, Error: data.Get("error")}
	status := data.Get("status").String()
	if proto == ProtocolOpenAIResponses || proto == ProtocolResponsesWebSocket || proto == ProtocolGeminiGenerateContent {
		if response := data.Get("response"); response.IsObject() {
			if nested := response.Get("error"); HasErrorValue(nested) {
				facts.Error = nested
			}
			if nested := response.Get("status").String(); nested == "failed" || status == "" {
				status = nested
			}
			if proto == ProtocolGeminiGenerateContent {
				data = response
			}
		}
	}
	if kind == "error" || event == "error" || status == "failed" || HasErrorValue(facts.Error) {
		facts.Failed = true
		return facts
	}
	switch proto {
	case ProtocolOpenAIResponses, ProtocolResponsesWebSocket:
		switch {
		case kind == "response.failed" || event == "response.failed":
			facts.Failed = true
		case kind == "response.incomplete" || kind == "response.cancelled" || kind == "response.canceled" ||
			status == "incomplete" || status == "cancelled" || status == "canceled":
			facts.Incomplete = true
		case kind == "response.completed" || kind == "response.done":
			facts.Completed = true
		}
	case ProtocolAnthropicMessages:
		facts.Completed = kind == "message_stop"
	case ProtocolOpenAIChatCompletions, ProtocolGeminiGenerateContent:
		list, reason := "choices", "finish_reason"
		if proto == ProtocolGeminiGenerateContent {
			list, reason = "candidates", "finishReason"
		}
		data.Get(list).ForEach(func(_, candidate gjson.Result) bool {
			v := candidate.Get(reason)
			facts.Completed = v.Type == gjson.String && strings.TrimSpace(v.Str) != ""
			return !facts.Completed
		})
	}
	return facts
}
