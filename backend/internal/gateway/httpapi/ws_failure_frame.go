package httpapi

import (
	"encoding/json"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	upstreamopenai "github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// ws_failure_frame.go projects terminal errors for WebSocket and Responses SSE.

// ProjectWebSocketFailure selects a single turn response. The observation
// retains the original event number even when the delivered status changes.
func ProjectWebSocketFailure(rules *errorpolicy.ErrorPassthroughService, platform string, body []byte) ([]byte, OpsStreamError) {
	kind := gjson.GetBytes(body, "type").String()
	failure, ok := WebSocketFailureObservation(kind, body, 0)
	if !ok {
		return body, OpsStreamError{}
	}
	failure.Platform = platform
	if hit, _, _ := upstreamopenai.DetectOpenAICyberPolicy(body); hit {
		return body, failure
	}
	status := failure.IntendedStatus
	var rule *errorpolicy.ErrorPassthroughRule
	if rules != nil {
		rule = rules.MatchRule(platform, status, body)
	}
	fallback := errorpolicy.Response{Status: status, Type: errorpolicy.ClientType(status), Message: responseFailureMessage(status, failure.Message)}
	selection := rule.Resolve(status, failure.Message, fallback)
	numeric := rule != nil || failure.EventStatus != 0
	frame := projectFailureFields(body, status, selection, numeric)
	if rule != nil {
		failure.SkipMonitoring = rule.SkipMonitoring
		failure.SkipSLA = rule.SkipSLA
	}
	if numeric || errorpolicy.RequestRejection(status) || selection.Message != failure.Message {
		if selection.Status != status || !errorpolicy.CodeCompatible(status, failure.Code, failure.ErrType) {
			failure.Code = selection.Type
		}
		failure.IntendedStatus, failure.ErrType, failure.Message = selection.Status, selection.Type, selection.Message
	}
	return frame, failure
}

// PrepareWebSocketFailure keeps the pending decision separate from observed
// errors until the single downstream writer accepts this frame.
func PrepareWebSocketFailure(c *gin.Context, platform string, providerID int64, body []byte) []byte {
	frame, failure := ProjectWebSocketFailure(BoundErrorPassthroughService(c), platform, body)
	if c != nil && failure.CountTowardsSLA {
		failure.ProviderID = providerID
		getOrCreateOpsRequestState(c).pendingFailure = &failure
	}
	return frame
}

// ObserveWebSocketDelivery records a successful delivery. Local adapter
// failures have no original protocol event to attribute to the provider.
func ObserveWebSocketDelivery(c *gin.Context, event string, body []byte, wire int) {
	if event != "error" && event != "response.failed" {
		return
	}
	state := getOrCreateOpsRequestState(c)
	if state == nil {
		return
	}
	if pending := state.pendingFailure; pending != nil {
		state.pendingFailure = nil
		if wire > 0 {
			pending.WireUpstreamStatus = &wire
		}
		RecordOpsStreamError(c, *pending)
		return
	}
	if failure, ok := WebSocketFailureObservation(event, body, wire); ok {
		failure.EventStatus = 0
		RecordOpsStreamError(c, failure)
	}
}

// projectFailureFields rebuilds the client envelope whenever an error needs
// normalization. Keep only protocol identity and compatible machine details.
// Patching individual fields would leave duplicated diagnostics and retry
// hints at the event root or inside the Response object.
func projectFailureFields(body []byte, upstreamStatus int, selection errorpolicy.Response, numeric bool) []byte {
	root := gjson.ParseBytes(body)
	failed := root.Get("type").String() == "response.failed"
	original := root.Get("error")
	if failed && root.Get("response.error").IsObject() {
		original = root.Get("response.error")
	}
	status := selection.Status
	// Some native clients require the exact terminal shape, including the
	// top-level usage summary. Only pass through known public fields.
	duplicate := root.Get("error").Exists() && root.Get("response.error").Exists()
	if !numeric && !duplicate && !errorpolicy.RequestRejection(status) &&
		original.Get("message").String() == selection.Message && publicFailureObject(root, "event") {
		return body
	}
	fields := map[string]any{"type": selection.Type, "code": selection.Type, "message": selection.Message}
	if numeric {
		fields["status_code"] = status
	}
	code := original.Get("code").String()
	if status == upstreamStatus && errorpolicy.CodeCompatible(status, code, original.Get("type").String()) {
		for _, key := range []string{"code", "param"} {
			if value := original.Get(key); value.Type == gjson.String && value.Str != "" && errorpolicy.SafeMessage(value.Str) == value.Str {
				fields[key] = value.Str
			}
		}
	}
	event := failureIdentity(root)
	if root.Get("status_code").Exists() {
		event["status_code"] = status
	}
	if failed {
		event["type"] = "response.failed"
		response := failureIdentity(root.Get("response"))
		response["status"] = "failed"
		response["error"] = fields
		event["response"] = response
		if errorpolicy.ValidStatus(int(root.Get("status").Int())) {
			event["status"] = status
		}
	} else {
		event["type"] = "error"
		if numeric {
			event["status"] = status
		}
		event["error"] = fields
	}
	out, _ := json.Marshal(event)
	return out
}

// publicFailureObject accepts only the native error, its correlation fields
// and numeric usage counters. Unknown fields require the projected envelope.
func publicFailureObject(object gjson.Result, section string) bool {
	if !object.IsObject() {
		return false
	}
	safe := true
	object.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "response":
			safe = section == "event" && publicFailureObject(value, "response")
		case "error", "usage":
			safe = (section == "event" || section == "response") && publicFailureObject(value, key.Str)
		case "input_tokens", "output_tokens", "total_tokens":
			safe = section == "usage" && value.Type == gjson.Number
		case "code", "param", "message":
			safe = section == "error" && value.Type == gjson.String && errorpolicy.SafeMessage(value.Str) == value.Str
		case "status":
			safe = section == "response" && value.Str == "failed"
		case "type", "id", "event_id", "response_id", "object", "model", "created_at", "sequence_number":
			safe = section != "usage" && (value.Type == gjson.Number || value.Type == gjson.String && errorpolicy.SafeMessage(value.Str) == value.Str)
		default:
			safe = false
		}
		return safe
	})
	return safe
}

// failureIdentity retains only scalar lifecycle and correlation fields.
func failureIdentity(source gjson.Result) map[string]any {
	fields := make(map[string]any)
	for _, key := range []string{"id", "event_id", "response_id", "object", "model", "created_at", "sequence_number"} {
		value := source.Get(key)
		switch value.Type {
		case gjson.String:
			if errorpolicy.SafeMessage(value.Str) == value.Str {
				fields[key] = value.Str
			}
		case gjson.Number:
			fields[key] = value.Int()
		}
	}
	return fields
}

// WebSocketFailureObservation extracts Ops error attributes for a delivered
// error or response.failed event. Other labels leave observation unchanged.
// Failed responses prefer response.error; if all three descriptive values are
// empty they use the top-level error object. Status follows the same explicit
// numeric fields used for recovery, including event-level status_code.
//
// An error frame can also supply a root status. Missing status falls back to
// code and type classification, and missing descriptive fields receive
// default diagnostic labels and a generic message. Calling this after the
// execution path accepts client delivery prevents an internally recovered
// provider error from becoming the session's visible Ops failure. The HTTP
// bridge supplies its actual upstream response status, or zero on transport failure.
func WebSocketFailureObservation(eventType string, payload []byte, upstreamStatus int) (OpsStreamError, bool) {
	eventType = strings.TrimSpace(eventType)
	if eventType != "error" && eventType != "response.failed" {
		return OpsStreamError{}, false
	}
	prefix := "error"
	if eventType == "response.failed" {
		prefix = "response.error"
	}
	code := strings.TrimSpace(gjson.GetBytes(payload, prefix+".code").String())
	errType := strings.TrimSpace(gjson.GetBytes(payload, prefix+".type").String())
	message := strings.TrimSpace(gjson.GetBytes(payload, prefix+".message").String())
	// Some failed frames place diagnostics in the standalone error object; use
	// that object only when the nested descriptive fields supply no identity.
	if eventType == "response.failed" && code == "" && errType == "" && message == "" {
		prefix = "error"
		code = strings.TrimSpace(gjson.GetBytes(payload, prefix+".code").String())
		errType = strings.TrimSpace(gjson.GetBytes(payload, prefix+".type").String())
		message = strings.TrimSpace(gjson.GetBytes(payload, prefix+".message").String())
	}
	evidence := upstreamopenai.ClassifyStreamFailure(payload, message)
	if errType == "" {
		errType = "upstream_error"
	}
	if code == "" {
		code = strings.ReplaceAll(eventType, ".", "_")
	}
	if message == "" {
		message = "upstream websocket request failed"
	}
	failure := OpsStreamError{
		ErrType: errType, Code: code, Message: message,
		IntendedStatus: evidence.Status, EventStatus: evidence.EventStatus, CountTowardsSLA: true,
	}
	if upstreamStatus > 0 {
		failure.WireUpstreamStatus = &upstreamStatus
	}
	return failure, true
}
