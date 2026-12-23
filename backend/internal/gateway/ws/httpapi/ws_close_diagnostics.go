package httpapi

import (
	"errors"
	"fmt"
	"strings"

	coderws "github.com/coder/websocket"

	gatewayws "github.com/TokenFlux/TokenRouter/internal/gateway/ws"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
)

// ws_close_diagnostics.go extracts WebSocket close evidence for diagnostic
// logs and ingress termination attribution.
// WebSocket diagnostics and termination attribution read two kinds of close
// evidence. Network-library close errors supply numeric log status, while
// gateway control errors retain the selected instruction and cancellation cause
// for the ingress classification path.

// SummarizeWSCloseErrorForLog returns the library close code and trimmed reason
// for diagnostics. Missing library close evidence yields two dashes; a blank
// reason keeps its dash even when a code is present. Gateway close instructions
// are read separately by ResponsesWSCloseInfo.
func SummarizeWSCloseErrorForLog(err error) (string, string) {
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
		reason := strings.TrimSpace(closeErr.Reason)
		if reason != "" {
			closeReason = reason
		}
	}
	return closeStatus, closeReason
}

// ResponsesWSCloseInfo extracts the gateway-selected client close instruction
// through wrapped errors. Present is true only for gatewayws.ClientCloseError;
// other error types return empty information and may still contain
// network-library close evidence.
func ResponsesWSCloseInfo(err error) gatewayws.EntryClose {
	if closed, ok := errors.AsType[*gatewayws.ClientCloseError](err); ok && closed != nil {
		return gatewayws.EntryClose{Status: closed.Status, Reason: closed.Reason, Present: true}
	}
	return gatewayws.EntryClose{}
}

// CloseResponsesWS attempts a close handshake with a trimmed reason capped at
// 120 bytes. Nil connections are ignored. It discards handshake errors and
// invokes immediate closure afterward. The bounded reason ends on a UTF-8 boundary.
func CloseResponsesWS(conn *coderws.Conn, status coderws.StatusCode, reason string) {
	if conn == nil {
		return
	}
	reason = logredact.TruncateUTF8Value(reason, 120)
	// Attempt the protocol close first, then immediate closure even after
	// handshake failure so teardown does not depend on peer cooperation.
	_ = conn.Close(status, reason)
	_ = conn.CloseNow()
}
