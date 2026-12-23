package httpapi

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	upstreamopenai "github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// ProjectWebSocketFailure rewrites only the delivered copy, after the current
// turn has declined recovery. The upstream evidence remains available for
// policy and usage even when a rule changes the public status.
func ProjectWebSocketFailure(rules *errorpolicy.ErrorPassthroughService, platform string, body []byte) ([]byte, *errorpolicy.ErrorPassthroughRule) {
	if len(body) == 0 {
		return body, nil
	}
	if hit, _, _ := upstreamopenai.DetectOpenAICyberPolicy(body); hit {
		return body, nil
	}
	message := upstreamopenai.ExtractOpenAISSEErrorMessage(body)
	upstreamStatus := upstreamopenai.OpenAIStreamFailureStatus(body, message)
	var rule *errorpolicy.ErrorPassthroughRule
	if rules != nil {
		rule = rules.MatchRule(platform, upstreamStatus, body)
	}
	selection := rule.Resolve(upstreamStatus, message, errorpolicy.Response{Status: upstreamStatus, Type: errorpolicy.ClientType(upstreamStatus), Message: message})
	return projectFailureFields(body, upstreamStatus, selection, rule != nil), rule
}

// projectFailureFields preserves the envelope identity and compatible
// details while replacing conflicting fields on a copy of the event.
func projectFailureFields(body []byte, upstreamStatus int, selection errorpolicy.Response, matched bool) []byte {
	status, kind, text := selection.Status, selection.Type, selection.Message
	if !matched && !errorpolicy.RequestRejection(status) {
		return body
	}
	path := "error"
	if gjson.GetBytes(body, "type").String() == "response.failed" {
		path = "response.error"
	}
	original := gjson.GetBytes(body, path)
	originalType := original.Get("type").String()
	code := original.Get("code").String()
	compatible := status == upstreamStatus && errorpolicy.CodeCompatible(status, code, originalType)
	if !matched && originalType == kind && compatible {
		return body
	}
	fields := map[string]any{"type": kind, "code": kind, "status_code": status, "message": text}
	if compatible {
		if code != "" {
			fields["code"] = code
		}
		if param := original.Get("param").String(); param != "" {
			fields["param"] = param
		}
	}
	out, err := sjson.SetBytes(body, path, fields)
	// Some intermediaries duplicate status or error at the event root.
	// Keep the response lifecycle string ("failed") and replace numeric
	// aliases only on the copy already selected for delivery.
	if err == nil && path == "response.error" && gjson.GetBytes(body, "error").Exists() {
		out, err = sjson.SetBytes(out, "error", fields)
	}
	if err == nil && gjson.GetBytes(body, "status_code").Exists() {
		out, err = sjson.SetBytes(out, "status_code", status)
	}
	if err == nil && (path == "error" || errorpolicy.ValidStatus(int(gjson.GetBytes(body, "status").Int()))) {
		out, err = sjson.SetBytes(out, "status", status)
	}
	if err != nil {
		out, _ = json.Marshal(map[string]any{"type": "error", "status": status, "error": fields})
	}
	return out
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
	status := upstreamopenai.OpenAIStreamFailureStatus(payload, message)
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
		IntendedStatus: status, CountTowardsSLA: true,
	}
	if upstreamStatus > 0 {
		failure.WireUpstreamStatus = &upstreamStatus
	}
	return failure, true
}
