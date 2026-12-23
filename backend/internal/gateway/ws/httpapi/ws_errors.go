package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	gatewayws "github.com/TokenFlux/TokenRouter/internal/gateway/ws"
)

// ws_errors.go presents Responses WebSocket failures as error events or close
// instructions and records their intended HTTP status.
// An upgraded Responses connection cannot receive a new HTTP status line when
// execution fails. Errors become protocol text events or WebSocket close
// instructions, while Ops records the intended HTTP status separately;
// permission, capacity and service failures retain distinct presentation.
//
// Credential failures take precedence over upstream status when choosing the
// final close instruction. Otherwise rate limits and temporary server failures
// request a later retry, while authentication statuses select a policy
// violation. Moderation and session-isolation paths write bounded-time text
// events on an existing connection. The termination classifier considers
// explicit normal closure and cancellation separately from error presentation
// so ingress can attribute the connection ending.

// CloseResponsesWSFailure projects a terminal upstream rejection once and
// records its logical status before the socket begins its closing handshake.
func CloseResponsesWSFailure(c *gin.Context, conn *coderws.Conn, failure *failover.UpstreamFailoverError) {
	out := errorpolicy.Response{Status: http.StatusBadGateway, Type: "upstream_error", Message: "upstream websocket proxy failed"}
	code := "upstream_ws_failover_exhausted"
	closeStatus := coderws.StatusInternalError
	if failure != nil {
		if reason := strings.TrimSpace(string(failure.Reason)); reason != "" {
			code = reason
		}
		display := gatewayhttp.FailurePresentation(failure)
		if failure.IsCredentialFailure() {
			out = errorpolicy.Response{Status: http.StatusServiceUnavailable, Type: "api_error", Message: display.Message}
			closeStatus = coderws.StatusTryAgainLater
		} else {
			status := failure.StatusCode
			if errorpolicy.RequestRejection(status) || status == http.StatusNotFound {
				out = errorpolicy.Rejection(status)
				code = out.Type
			}
			if errorpolicy.ValidStatus(display.Status) && display.Message != "" {
				out = display
				out.Type = errorpolicy.ClientType(display.Status)
			}
			switch status {
			case http.StatusTooManyRequests:
				out = errorpolicy.Response{Status: status, Type: "rate_limit_error", Message: "upstream rate limit exceeded, please retry later"}
			case 529, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				out.Status = status
				out.Message = "upstream service temporarily unavailable"
			case http.StatusUnauthorized, http.StatusForbidden:
				out = errorpolicy.Response{Status: status, Type: "authentication_error", Message: "upstream websocket authentication failed"}
			}
			closeStatus = responsesWSCloseStatus(out.Status, closeStatus)
			selected, rule := gatewayhttp.SelectFailure(c, gatewayhttp.BoundErrorPassthroughService(c), failure.Platform, status, failure.ResponseBody, out)
			if rule != nil {
				if selected.Status != out.Status {
					code = selected.Type
				}
				out = selected
				closeStatus = responsesWSCloseStatus(out.Status, closeStatus)
				gatewayhttp.ApplyOpsErrorRuleObservation(c, rule)
			}
		}
	}
	gatewayhttp.MarkOpsStreamFailure(c, out.Type, code, out.Message, out.Status)
	CloseResponsesWS(conn, closeStatus, out.Message)
}

// responsesWSCloseStatus maps a resolved HTTP status to a WebSocket close code,
// preserving fallback for statuses without a specific mapping.
func responsesWSCloseStatus(status int, fallback coderws.StatusCode) coderws.StatusCode {
	switch status {
	case http.StatusTooManyRequests, 529,
		http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return coderws.StatusTryAgainLater
	default:
		if status >= http.StatusBadRequest && status < http.StatusInternalServerError {
			return coderws.StatusPolicyViolation
		}
		return fallback
	}
}

// writeEntryError uses one bounded write for local policy, isolation and
// cost failures. Only cost rejections carry a numeric status on this wire.
func writeEntryError(ctx context.Context, conn *coderws.Conn, event string, status int, kind, code, message string) {
	if conn == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	envelope := gin.H{"event_id": event, "type": "error", "error": gin.H{"type": kind, "code": code, "message": message}}
	if status != 0 {
		envelope["status"] = status
	}
	// The fields are fixed strings and an optional integer.
	payload, _ := json.Marshal(envelope)
	writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = conn.Write(writeCtx, coderws.MessageText, payload)
}

// isolationError keeps the denial event and its public close reason together.
func (p *openAIWSEntryAdapter) isolationError(ctx context.Context, err error) *gatewayws.ClientCloseError {
	if errors.Is(err, session.ErrSessionIsolationConflict) {
		writeEntryError(ctx, p.conn, "evt_session_isolation_blocked", 0, "permission_error", "permission_error", session.SessionIsolationConflictMessage)
		return gatewayws.NewClientCloseError(1008, session.SessionIsolationConflictMessage, err)
	}
	writeEntryError(ctx, p.conn, "evt_session_isolation_cache_failed", 0, "api_error", "service_unavailable", "Service temporarily unavailable")
	return gatewayws.NewClientCloseError(1008, "session isolation check failed", err)
}

// ResponsesWSEndedByClient attributes nil errors, normal-close evidence or
// wrapped cancellation to a client end. It accepts both gateway close
// information and library close codes; abnormal closure alone and deadline
// expiry without normal-close evidence remain failures.
func ResponsesWSEndedByClient(err error, info gatewayws.EntryClose) bool {
	if err == nil {
		return true
	}
	if info.Present && info.Status == int(coderws.StatusNormalClosure) {
		return true
	}
	if coderws.CloseStatus(err) == coderws.StatusNormalClosure {
		return true
	}
	return errors.Is(err, context.Canceled)
}
