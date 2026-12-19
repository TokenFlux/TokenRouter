package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"

	coderws "github.com/coder/websocket"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	upstreamopenai "github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// ws_diagnostics.go summarizes WebSocket events, payloads, and errors for
// bounded diagnostic logging.
// WebSocket diagnostics retain selected event, header, close, and payload-size
// evidence while bounding common log values. Event sampling keeps initial and
// periodic observations, with terminal and error events retained on the
// ordinary event path; buffered-event sampling follows its separate allowance.
//
// Payload summaries count recognized text and image URL bytes without
// downloading content. Recursive size estimates use scalar heuristics and
// bounded traversal, marking unavailable values with -1 rather than promising
// actual wire size. Normalized tokens can abbreviate substrings, byte
// truncation can split UTF-8, and ellipses extend the output beyond the
// selected prefix. Error summaries prefer structured context/network/close
// evidence before message matching.

// These limits bound diagnostic field bytes, initial/periodic event samples,
// and recursive payload estimates so WS logging retains selected evidence during large turns.
const (
	OpenAIWSLogValueMaxLen              = 160       // diagnostic string bytes
	OpenAIWSHeaderValueMaxLen           = 120       // diagnostic header bytes
	OpenAIWSIDValueMaxLen               = 64        // diagnostic identifier bytes
	openAIWSEventLogHeadLimit           = 20        // initial stream event allowance
	openAIWSEventLogEveryN              = 50        // later event sampling interval
	openAIWSBufferLogHeadLimit          = 8         // initial buffered event allowance
	openAIWSBufferLogEveryN             = 20        // later buffer sampling interval
	openAIWSPayloadSizeEstimateDepth    = 3         // available recursive estimate depth
	openAIWSPayloadSizeEstimateMaxBytes = 64 * 1024 // container estimate byte allowance
	openAIWSPayloadSizeEstimateMaxItems = 16        // inspected container item allowance
)

// openAIWSLogValueReplacer abbreviates recurring diagnostic words during WS
// log normalization, applying replacements to substrings before optional byte truncation.
var openAIWSLogValueReplacer = strings.NewReplacer(
	"error", "err",
	"fallback", "fb",
	"warning", "warnx",
	"failed", "fail",
)

// NormalizeOpenAIWSLogValue trims a log value and applies the diagnostic token
// replacer. Empty text becomes a dash placeholder; substitution can change
// words inside larger strings, so this is diagnostic text normalization.
func NormalizeOpenAIWSLogValue(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "-"
	}
	return openAIWSLogValueReplacer.Replace(trimmed)
}

// TruncateOpenAIWSLogValue normalizes diagnostic text and then byte-truncates
// it with an ellipsis. Nonpositive maxLen disables truncation, and the byte
// cut can split UTF-8; the appended ellipsis is additional output.
func TruncateOpenAIWSLogValue(value string, maxLen int) string {
	normalized := NormalizeOpenAIWSLogValue(value)
	if normalized == "-" || maxLen <= 0 {
		return normalized
	}
	if len(normalized) <= maxLen {
		return normalized
	}
	// The cap applies before the diagnostic ellipsis is appended.
	return normalized[:maxLen] + "..."
}

// OpenAIWSHeaderValueForLog returns a normalized bounded header value for
// diagnostics. Nil headers produce the dash placeholder, and the fixed byte
// cap is applied before adding any truncation ellipsis.
func OpenAIWSHeaderValueForLog(headers http.Header, key string) string {
	if headers == nil {
		return "-"
	}
	return TruncateOpenAIWSLogValue(headers.Get(key), OpenAIWSHeaderValueMaxLen)
}

// SummarizeOpenAIWSErrorEventFieldsFromRaw normalizes and byte-bounds the
// supplied error code, type, and message for logging. Missing values become
// dash placeholders, and each field receives its own diagnostic cap.
func SummarizeOpenAIWSErrorEventFieldsFromRaw(codeRaw, errTypeRaw, errMessageRaw string) (code string, errType string, errMessage string) {
	code = TruncateOpenAIWSLogValue(codeRaw, OpenAIWSLogValueMaxLen)
	errType = TruncateOpenAIWSLogValue(errTypeRaw, OpenAIWSLogValueMaxLen)
	errMessage = TruncateOpenAIWSLogValue(errMessageRaw, OpenAIWSLogValueMaxLen)
	return code, errType, errMessage
}

// LogOpenAIWSModeInfo writes a formatted message under the OpenAI WS-mode
// component marker.
func LogOpenAIWSModeInfo(format string, args ...any) {
	logging.LegacyPrintf("service.openai_gateway", "[OpenAI WS Mode][openai_ws_mode=true] "+format, args...)
}

// IsOpenAIWSModeDebugEnabled reports whether the current logger accepts
// debug-level entries.
func IsOpenAIWSModeDebugEnabled() bool {
	return logging.L().Core().Enabled(zap.DebugLevel)
}

// LogOpenAIWSModeDebug writes the WS-mode debug marker when the current logger
// enables DebugLevel. Disabled debug returns immediately, leaving message
// emission to the same legacy logging component used by other WS diagnostics.
func LogOpenAIWSModeDebug(format string, args ...any) {
	if !IsOpenAIWSModeDebugEnabled() {
		return
	}
	logging.LegacyPrintf("service.openai_gateway", "[debug] [OpenAI WS Mode][openai_ws_mode=true] "+format, args...)
}

// LogOpenAIWSBindResponseProviderWarn records a failed response-to-provider
// binding with group and provider IDs. Nil errors are ignored, and response
// identity is normalized and byte-bounded for the diagnostic entry.
func LogOpenAIWSBindResponseProviderWarn(groupID, providerID int64, responseID string, err error) {
	if err == nil {
		return
	}
	logging.L().Warn(
		"openai.ws_bind_response_provider_failed",
		zap.Int64("group_id", groupID),
		zap.Int64("provider_id", providerID),
		zap.String("response_id", TruncateOpenAIWSLogValue(responseID, OpenAIWSIDValueMaxLen)),
		zap.Error(err),
	)
}

// SummarizeOpenAIWSReadCloseError extracts a websocket close status and reason
// from the error chain. Missing close status returns dash placeholders; a
// recognized status is formatted and normalized, with a reason from CloseError
// when present.
func SummarizeOpenAIWSReadCloseError(err error) (status string, reason string) {
	if err == nil {
		return "-", "-"
	}
	statusCode := coderws.CloseStatus(err)
	if statusCode == -1 {
		return "-", "-"
	}
	closeStatus := fmt.Sprintf("%d(%s)", int(statusCode), statusCode.String())
	closeReason := "-"
	if closeErr, ok := errors.AsType[coderws.CloseError](err); ok {
		reasonText := strings.TrimSpace(closeErr.Reason)
		if reasonText != "" {
			closeReason = NormalizeOpenAIWSLogValue(reasonText)
		}
	}
	return NormalizeOpenAIWSLogValue(closeStatus), closeReason
}

// IsOpenAIWSPreExecutionReadError reports whether a first-frame upstream read
// failure occurred before the upstream server accepted and started executing the
// turn.
//
// Explicit drain or restart close codes (1000, 1001, 1012, 1013) and 1008 close
// reasons reporting a missing first response.create or idle timeout prove that
// upstream closed without running the turn. Other WebSocket close statuses
// (including 1011 internal errors and payload rejections) return false because
// upstream received the frame. Raw transport EOF or reset without a close frame
// returns true only when hadIdleGap indicates a reused or multi-turn idle window
// where local WriteJSON could buffer bytes before observing an idle peer close.
func IsOpenAIWSPreExecutionReadError(err error, hadIdleGap bool) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	statusCode := coderws.CloseStatus(err)
	if statusCode != -1 {
		switch statusCode {
		case coderws.StatusNormalClosure,
			coderws.StatusGoingAway,
			coderws.StatusServiceRestart,
			coderws.StatusTryAgainLater:
			return true
		case coderws.StatusPolicyViolation:
			if closeErr, ok := errors.AsType[coderws.CloseError](err); ok {
				reason := strings.ToLower(strings.TrimSpace(closeErr.Reason))
				return strings.Contains(reason, "missing first response.create") ||
					strings.Contains(reason, "idle timeout")
			}
			return false
		default:
			return false
		}
	}
	return hadIdleGap
}

// unwrapOpenAIWSDialBaseError exposes a nonnil WSDialError cause when
// available, otherwise the supplied error. Nil input remains nil, letting
// callers share classification across wrapped and ordinary dial failures.
func unwrapOpenAIWSDialBaseError(err error) error {
	if err == nil {
		return nil
	}
	var dialErr *upstreamopenai.WSDialError
	if errors.As(err, &dialErr) && dialErr != nil && dialErr.Err != nil {
		return dialErr.Err
	}
	return err
}

// openAIWSDialRespHeaderForLog extracts a response header from a recognized
// WSDialError and applies its diagnostic cap. Missing error metadata or
// headers returns a dash, keeping absent handshake evidence distinguishable.
func openAIWSDialRespHeaderForLog(err error, key string) string {
	var dialErr *upstreamopenai.WSDialError
	if !errors.As(err, &dialErr) || dialErr == nil || dialErr.ResponseHeaders == nil {
		return "-"
	}
	return TruncateOpenAIWSLogValue(dialErr.ResponseHeaders.Get(key), OpenAIWSHeaderValueMaxLen)
}

// classifyOpenAIWSDialError classifies the underlying dial cause for
// diagnostic tokens. Context, network timeout, and websocket close evidence
// precede message-pattern matching; unknown nonnil causes return dial_error
// and nil causes return a dash.
func classifyOpenAIWSDialError(err error) string {
	if err == nil {
		return "-"
	}
	baseErr := unwrapOpenAIWSDialBaseError(err)
	if baseErr == nil {
		return "-"
	}
	if errors.Is(baseErr, context.DeadlineExceeded) {
		return "ctx_deadline_exceeded"
	}
	if errors.Is(baseErr, context.Canceled) {
		return "ctx_canceled"
	}
	var netErr net.Error
	if errors.As(baseErr, &netErr) && netErr.Timeout() {
		return "net_timeout"
	}
	if status := coderws.CloseStatus(baseErr); status != -1 {
		return NormalizeOpenAIWSLogValue(fmt.Sprintf("ws_close_%d", int(status)))
	}
	message := strings.ToLower(strings.TrimSpace(baseErr.Error()))
	switch {
	case strings.Contains(message, "handshake not finished"):
		return "handshake_not_finished"
	case strings.Contains(message, "bad handshake"):
		return "bad_handshake"
	case strings.Contains(message, "connection refused"):
		return "connection_refused"
	case strings.Contains(message, "no such host"):
		return "dns_not_found"
	case strings.Contains(message, "tls"):
		return "tls_error"
	case strings.Contains(message, "i/o timeout"):
		return "io_timeout"
	case strings.Contains(message, "context deadline exceeded"):
		return "ctx_deadline_exceeded"
	default:
		return "dial_error"
	}
}

// SummarizeOpenAIWSDialError combines status, bounded handshake headers, dial
// classification, and close observations. Absent evidence uses dash
// placeholders and zero status; structured WSDialError data supplies headers
// while its underlying cause supplies classification.
func SummarizeOpenAIWSDialError(err error) (
	statusCode int,
	dialClass string,
	closeStatus string,
	closeReason string,
	respServer string,
	respVia string,
	respCFRay string,
	respRequestID string,
) {
	dialClass = "-"
	closeStatus = "-"
	closeReason = "-"
	respServer = "-"
	respVia = "-"
	respCFRay = "-"
	respRequestID = "-"
	if err == nil {
		return
	}
	var dialErr *upstreamopenai.WSDialError
	if errors.As(err, &dialErr) && dialErr != nil {
		statusCode = dialErr.StatusCode
		respServer = openAIWSDialRespHeaderForLog(err, "server")
		respVia = openAIWSDialRespHeaderForLog(err, "via")
		respCFRay = openAIWSDialRespHeaderForLog(err, "cf-ray")
		respRequestID = openAIWSDialRespHeaderForLog(err, "x-request-id")
	}
	dialClass = NormalizeOpenAIWSLogValue(classifyOpenAIWSDialError(err))
	closeStatus, closeReason = SummarizeOpenAIWSReadCloseError(unwrapOpenAIWSDialBaseError(err))
	return
}

// IsOpenAIWSClientDisconnectError recognizes EOF, closed/cancelled contexts,
// selected close statuses, and common socket termination text. Nil and
// unmatched errors return false; this classifier describes disconnect evidence
// rather than provider recovery eligibility.
func IsOpenAIWSClientDisconnectError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, context.Canceled) {
		return true
	}
	switch coderws.CloseStatus(err) {
	case coderws.StatusNormalClosure, coderws.StatusGoingAway, coderws.StatusNoStatusRcvd, coderws.StatusAbnormalClosure:
		return true
	}
	message := strings.ToLower(strings.TrimSpace(err.Error()))
	if message == "" {
		return false
	}
	return strings.Contains(message, "failed to read frame header: eof") ||
		strings.Contains(message, "unexpected eof") ||
		strings.Contains(message, "use of closed network connection") ||
		strings.Contains(message, "connection reset by peer") ||
		strings.Contains(message, "broken pipe") ||
		strings.Contains(message, "an existing connection was forcibly closed by the remote host") ||
		strings.Contains(message, "an established connection was aborted")
}
