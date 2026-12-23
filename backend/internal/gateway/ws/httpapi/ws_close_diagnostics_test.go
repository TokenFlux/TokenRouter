package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"

	gatewayws "github.com/TokenFlux/TokenRouter/internal/gateway/ws"
)

// TestOpenAIWSIngressEndedByClient_MatchesCloseCodeReportedInLog includes bare,
// wrapped and gateway control errors in close diagnostics. Whenever logging
// reports normal closure, termination classification must attribute the
// connection to the client.
func TestOpenAIWSIngressEndedByClient_MatchesCloseCodeReportedInLog(t *testing.T) {
	errs := []error{
		coderws.CloseError{Code: coderws.StatusNormalClosure, Reason: "client done"},
		fmt.Errorf("ingress turn 3: %w", coderws.CloseError{Code: coderws.StatusNormalClosure}), gatewayws.NewClientCloseError(int(coderws.StatusNormalClosure), "websocket idle timeout", context.DeadlineExceeded), gatewayws.NewClientCloseError(int(coderws.StatusGoingAway), "websocket request canceled", context.Canceled),
		coderws.CloseError{Code: coderws.StatusAbnormalClosure, Reason: "connection reset"},
		errors.New("upstream websocket read failed"),
	}

	for _, err := range errs {
		t.Run(err.Error(), func(t *testing.T) {
			closeStatus, _ := SummarizeWSCloseErrorForLog(err)
			if closeStatus == "1000(StatusNormalClosure)" {
				require.True(t, ResponsesWSEndedByClient(err, ResponsesWSCloseInfo(err)),
					"日志按 1000 归类为正常关闭，归因侧不得同时判为提供商故障")
			}
		})
	}
}

// TestCloseResponsesWSBoundsUnicodeReason checks the real close frame when
// the control-frame budget falls inside a multi-byte character.
func TestCloseResponsesWSBoundsUnicodeReason(t *testing.T) {
	reason := "a" + strings.Repeat("限", 41)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		CloseResponsesWS(conn, coderws.StatusPolicyViolation, reason)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	conn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	_, _, err = conn.Read(ctx)
	var closed coderws.CloseError
	require.ErrorAs(t, err, &closed)
	require.Equal(t, coderws.StatusPolicyViolation, closed.Code)
	require.Equal(t, "a"+strings.Repeat("限", 39), closed.Reason)
}
