package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/ws"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	upstreamopenai "github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_ws_forwarder_support.go classifies Responses WebSocket failures and
// applies provider-health and client-reporting decisions. Their selected status
// controls provider policy, while the event shape controls warning observation
// and client close presentation. Explicit numeric statuses retain priority over
// inferred code or type labels.
//
// Provider health and client reporting run at different points. Request-scoped
// rejections bypass provider policy, paired error and failed events can share a
// single health update, and Ops failure data is marked when an error is
// selected for client delivery. Callers decide whether output progress still
// permits provider failover; these helpers return decisions and close
// instructions for that execution path.

// openAIWSTerminalPolicyDecision contains the terminal event and provider-policy result.
// Callers check generic-error and failover decisions before writing to the client.
type openAIWSTerminalPolicyDecision struct {
	TerminalEvent string // canonical response terminal label
	// StatusCode remains zero for terminals other than response.failed. Failure
	// status is resolved from the payload before applying the provider policy.
	StatusCode int
	Decision   providercore.UpstreamErrorDecision // applied provider policy result
}

// normalizeOpenAIWSTerminalEvent returns canonical terminal labels, folding
// canceled into cancelled. Unsupported or nonterminal trimmed labels return
// empty, letting callers retain their current turn rather than complete it
// from an unrecognized event.
func normalizeOpenAIWSTerminalEvent(eventType string) string {
	switch strings.TrimSpace(eventType) {
	case "response.completed":
		return "response.completed"
	case "response.done":
		return "response.done"
	case "response.failed":
		return "response.failed"
	case "response.incomplete":
		return "response.incomplete"
	case "response.cancelled", "response.canceled":
		return "response.cancelled"
	default:
		return ""
	}
}

// openAIWSPayloadTransientStatus selects a transient-health status from
// numeric fields before code and type labels. Numeric precedence is
// response.error.status_code, response.error.status, error.status_code, then
// error.status. A recognized transient status is returned; another nonzero
// value stops inference and returns zero, including explicit 529.
//
// When no numeric status exists, overloaded or slow-down codes select 503 and
// server, internal, or upstream error labels select 500. This distinction
// keeps provider-wide statuses from being recast as model-transient failures
// merely because their code or type also says server error.
func openAIWSPayloadTransientStatus(payload []byte) int {
	if len(payload) == 0 {
		return 0
	}
	status := int(gjson.GetBytes(payload, "response.error.status_code").Int())
	if status == 0 {
		status = int(gjson.GetBytes(payload, "response.error.status").Int())
	}
	if status == 0 {
		status = int(gjson.GetBytes(payload, "error.status_code").Int())
	}
	if status == 0 {
		status = int(gjson.GetBytes(payload, "error.status").Int())
	}
	if gatewayprovider.IsTransientProviderFailure(status, payload) {
		return status
	}
	// An explicit nontransient status wins over textual server-error labels, so
	// provider-wide overload and policy statuses cannot become model cooldowns here.
	if status != 0 {
		return 0
	}
	code := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "response.error.code").String()))
	errType := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "response.error.type").String()))
	if code == "" {
		code = strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "error.code").String()))
	}
	if errType == "" {
		errType = strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "error.type").String()))
	}
	switch {
	case code == "server_is_overloaded", code == "slow_down":
		return http.StatusServiceUnavailable
	case strings.Contains(code, "server_error"),
		strings.Contains(code, "internal_error"),
		strings.Contains(code, "upstream_error"),
		strings.Contains(errType, "server_error"),
		strings.Contains(errType, "internal_error"),
		strings.Contains(errType, "upstream_error"):
		return http.StatusInternalServerError
	default:
		return 0
	}
}

// openAIWSErrorPolicyStatus resolves a provider-policy status from an event
// payload. It checks valid 400 through 599 numeric fields in top-level error
// before response.error, using status_code before status at each location.
// Empty payloads return zero; absent or invalid numeric fields continue to
// protocol classification.
//
// Code and type come from ParseWSErrorEventFields, with missing values filled
// individually from response.error. WSErrorHTTPStatusFromRaw supplies the
// final mapping. Retaining an explicit status keeps custom provider rules, 429
// handling, and close presentation tied to the event's supplied failure rather
// than its broader error label.
func openAIWSErrorPolicyStatus(payload []byte) int {
	if len(payload) == 0 {
		return 0
	}
	for _, path := range []string{
		"error.status_code",
		"error.status",
		"response.error.status_code",
		"response.error.status",
		"status_code",
		"status",
	} {
		status := int(gjson.GetBytes(payload, path).Int())
		if status >= http.StatusBadRequest && status <= 599 {
			return status
		}
	}
	codeRaw, errTypeRaw, _ := openai.ParseWSErrorEventFields(payload)
	if codeRaw == "" {
		codeRaw = strings.TrimSpace(gjson.GetBytes(payload, "response.error.code").String())
	}
	if errTypeRaw == "" {
		errTypeRaw = strings.TrimSpace(gjson.GetBytes(payload, "response.error.type").String())
	}
	return upstreamopenai.WSErrorHTTPStatusFromRaw(codeRaw, errTypeRaw)
}

// handleOpenAIWSTerminalTransientFailure returns terminal identity and applied
// provider policy. Semantic 429 frames ignore unrelated handshake headers.
func (s *OpenAIWebSocketExecutor) handleOpenAIWSTerminalTransientFailure(ctx context.Context, provider *gatewayprovider.ExecutionProvider, canonicalModel string, headers http.Header, payload []byte) openAIWSTerminalPolicyDecision {
	eventType, _, _ := openai.ParseWSEventEnvelope(payload)
	result := openAIWSTerminalPolicyDecision{
		TerminalEvent: normalizeOpenAIWSTerminalEvent(eventType),
		Decision:      providercore.UpstreamErrorDecision{Policy: providercore.ErrorPolicyNone},
	}
	if result.TerminalEvent != "response.failed" {
		return result
	}
	result.StatusCode = openAIWSErrorPolicyStatus(payload)
	if result.StatusCode != 0 {
		if result.StatusCode == http.StatusTooManyRequests {
			headers = nil
		}
		result.Decision = s.applyOpenAIWSEventErrorPolicy(ctx, provider, canonicalModel, result.StatusCode, headers, payload)
	}
	return result
}

// handleOpenAIWSErrorEventTransientFailure applies error-frame policy.
func (s *OpenAIWebSocketExecutor) handleOpenAIWSErrorEventTransientFailure(ctx context.Context, provider *gatewayprovider.ExecutionProvider, canonicalModel string, headers http.Header, payload []byte) providercore.UpstreamErrorDecision {
	eventType, _, _ := openai.ParseWSEventEnvelope(payload)
	if eventType != "error" {
		return providercore.UpstreamErrorDecision{Policy: providercore.ErrorPolicyNone}
	}
	status := openAIWSErrorPolicyStatus(payload)
	if status == http.StatusTooManyRequests {
		headers = nil
	}
	return s.applyOpenAIWSEventErrorPolicy(ctx, provider, canonicalModel, status, headers, payload)
}

// clientFailureFrame rewrites only the delivered copy, after the current
// turn has declined recovery. The upstream evidence remains available for
// policy and usage even when a rule changes the public status.
func clientFailureFrame(c *gin.Context, provider *gatewayprovider.ExecutionProvider, body []byte) []byte {
	if provider == nil || len(body) == 0 {
		return body
	}
	if hit, _, _ := upstreamopenai.DetectOpenAICyberPolicy(body); hit {
		return body
	}
	upstreamStatus := openAIWSErrorPolicyStatus(body)
	message := upstreamopenai.ExtractOpenAISSEErrorMessage(body)
	status, kind, text, matched := gatewayhttp.ApplyErrorPassthroughRule(c, provider.Record.Platform, upstreamStatus, body, upstreamStatus, errorpolicy.ClientType(upstreamStatus), message)
	if !matched && !errorpolicy.RequestRejection(status) {
		return body
	}
	path := "error"
	if gjson.GetBytes(body, "type").String() == "response.failed" {
		path = "response.error"
	}
	original := gjson.GetBytes(body, path)
	if !matched && original.Get("type").String() == kind {
		return body
	}
	fields := map[string]any{"type": kind, "code": kind, "status_code": status, "message": text}
	if status == upstreamStatus {
		if code := original.Get("code").String(); code != "" && original.Get("type").String() == kind {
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
		return buildOpenAIWSHTTPBridgeErrorEvent(status, text)
	}
	return out
}

// ClientFailure adapts a terminal event only after provider-side classification.
func (p *wsPassthroughAdapter) ClientFailure(body []byte) []byte {
	return clientFailureFrame(p.request, p.provider, body)
}

// markOpenAIWSClientVisibleFailure stores Ops error attributes for a delivered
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
func markOpenAIWSClientVisibleFailure(c *gin.Context, eventType string, payload []byte, upstreamStatus int) {
	eventType = strings.TrimSpace(eventType)
	if eventType != "error" && eventType != "response.failed" {
		return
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
	status := openAIWSErrorPolicyStatus(payload)
	if errType == "" {
		errType = "upstream_error"
	}
	if code == "" {
		code = strings.ReplaceAll(eventType, ".", "_")
	}
	if message == "" {
		message = "upstream websocket request failed"
	}
	failure := gatewayhttp.OpsStreamError{
		ErrType: errType, Code: code, Message: message,
		IntendedStatus: status, CountTowardsSLA: true,
	}
	if upstreamStatus > 0 {
		failure.WireUpstreamStatus = &upstreamStatus
	}
	gatewayhttp.RecordOpsStreamError(c, failure)
}

// handleOpenAIWSFailureProviderSideEffects applies health effects and reports
// whether a recognized provider failure was handled. Authentication, rate-
// limit, overload, and structured provider 403 failures use terminal effects;
// other transient failures use response-health policy. Callers retain the true
// result to suppress a paired event's duplicate effect.
func (s *OpenAIWebSocketExecutor) handleOpenAIWSFailureProviderSideEffects(ctx context.Context, provider *gatewayprovider.ExecutionProvider, canonicalModel string, headers http.Header, payload []byte) bool {
	message := upstreamopenai.ExtractOpenAISSEErrorMessage(payload)
	status := upstreamopenai.OpenAIStreamFailureStatus(payload, message)
	switch status {
	case http.StatusUnauthorized, http.StatusTooManyRequests, 529:
		s.Output.TerminalProviderEffects(nil, provider, payload, message, headers, canonicalModel)
		return true
	case http.StatusForbidden:
		if !upstreamopenai.OpenAIStream403ProviderFailure(payload, message) {
			return false
		}
		s.Output.TerminalProviderEffects(nil, provider, payload, message, headers, canonicalModel)
		return true
	}
	// Terminal-specific provider effects did not apply; classify a model-transient
	// observation while preserving explicit nontransient statuses from the event.
	status = openAIWSPayloadTransientStatus(payload)
	if status == 0 {
		return false
	}
	gatewayprovider.ApplyOpenAIResponseHealth(ctx, s.Output.Health, provider, status, headers, payload, false, canonicalModel)
	return true
}

// handleOpenAIWSDialTransientFailure applies provider policy from a
// WSDialError's handshake status, headers, and body. Other errors return
// ErrorPolicyNone, leaving connection-capacity and cancellation failures to
// the acquisition caller's close rules.
func (s *OpenAIWebSocketExecutor) handleOpenAIWSDialTransientFailure(ctx context.Context, provider *gatewayprovider.ExecutionProvider, canonicalModel string, err error) providercore.UpstreamErrorDecision {
	var dialErr *upstreamopenai.WSDialError
	if !errors.As(err, &dialErr) || dialErr == nil {
		return providercore.UpstreamErrorDecision{Policy: providercore.ErrorPolicyNone}
	}
	return s.applyOpenAIWSEventErrorPolicy(ctx, provider, canonicalModel, dialErr.StatusCode, dialErr.ResponseHeaders, dialErr.ResponseBody)
}

// applyOpenAIWSEventErrorPolicy returns provider health policy for a
// classified handshake or event failure. A zero status or
// OpenAIWSHTTPBridgeRequestScopedError match returns ErrorPolicyNone;
// otherwise the selected platform chooses Grok or OpenAI health handling. The
// caller separately gates failover using output progress and the returned
// decision.
func (s *OpenAIWebSocketExecutor) applyOpenAIWSEventErrorPolicy(
	ctx context.Context,
	provider *gatewayprovider.ExecutionProvider,
	canonicalModel string,
	statusCode int,
	headers http.Header,
	payload []byte,
) providercore.UpstreamErrorDecision {
	if statusCode == 0 || gatewayprovider.OpenAIWSHTTPBridgeRequestScopedError(provider, statusCode, upstream.ExtractErrorMessage(payload), payload) {
		return providercore.UpstreamErrorDecision{Policy: providercore.ErrorPolicyNone}
	}
	if provider != nil && provider.Record.Platform == capability.PlatformGrok {
		return gatewayprovider.ApplyGrokExecutionHealth(ctx, s.Output.GrokHealth, provider, statusCode, headers, payload, "", canonicalModel)
	}
	return gatewayprovider.ApplyOpenAIResponseHealth(ctx, s.Output.Health, provider, statusCode, headers, payload, false, canonicalModel)
}

// shouldFailoverOpenAIWSError reports the platform's default failover
// eligibility for a WS failure. Zero status returns false; Grok uses its
// Responses classifier and OpenAI receives the query-sanitized upstream
// message with the status and body.
func (s *OpenAIWebSocketExecutor) shouldFailoverOpenAIWSError(provider *gatewayprovider.ExecutionProvider, statusCode int, payload []byte) bool {
	if statusCode == 0 {
		return false
	}
	if provider != nil && provider.Record.Platform == capability.PlatformGrok {
		return gatewayprovider.ShouldFailoverGrokResponse(statusCode, payload)
	}
	upstreamMsg := logredact.SanitizeUpstreamQueries(strings.TrimSpace(upstream.ExtractErrorMessage(payload)))
	return gatewayprovider.ShouldFailoverOpenAIResponse(statusCode, upstreamMsg, payload)
}

// openAIWSGenericPolicyCloseError returns an internal-error close instruction
// retaining the provider status in GenericPolicyError. It constructs no
// transport action; the entry or relay controller presents the generic reason
// and closes the client when it receives this error.
func openAIWSGenericPolicyCloseError(statusCode int) error {
	return gatewayhttp.NewOpenAIWSClientCloseError(
		coderws.StatusInternalError,
		"Upstream gateway error", ws.NewGenericPolicyError(statusCode),
	)
}
