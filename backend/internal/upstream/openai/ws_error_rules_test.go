package openai

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// TestClassifyOpenAIWSAcquireError supplies handshake statuses, local
// queue/continuation failures, a deadline, nil, and an unknown error. It checks
// the corresponding acquisition reason for each observed failure shape.
func TestClassifyOpenAIWSAcquireError(t *testing.T) {
	t.Run("dial_426_upgrade_required", func(t *testing.T) {
		err := &WSDialError{StatusCode: 426, Err: errors.New("upgrade required")}
		require.Equal(t, "upgrade_required", ClassifyWSAcquireError(err))
	})

	t.Run("queue_full", func(t *testing.T) {
		require.Equal(t, "conn_queue_full", ClassifyWSAcquireError(ErrOpenAIWSConnQueueFull))
	})

	t.Run("preferred_conn_unavailable", func(t *testing.T) {
		require.Equal(t, "preferred_conn_unavailable", ClassifyWSAcquireError(ErrOpenAIWSPreferredConnUnavailable))
	})

	t.Run("acquire_timeout", func(t *testing.T) {
		require.Equal(t, "acquire_timeout", ClassifyWSAcquireError(context.DeadlineExceeded))
	})

	t.Run("auth_failed_401", func(t *testing.T) {
		err := &WSDialError{StatusCode: 401, Err: errors.New("unauthorized")}
		require.Equal(t, "auth_failed", ClassifyWSAcquireError(err))
	})

	t.Run("upstream_rate_limited", func(t *testing.T) {
		err := &WSDialError{StatusCode: 429, Err: errors.New("rate limited")}
		require.Equal(t, "upstream_rate_limited", ClassifyWSAcquireError(err))
	})

	t.Run("upstream_5xx", func(t *testing.T) {
		err := &WSDialError{StatusCode: 502, Err: errors.New("bad gateway")}
		require.Equal(t, "upstream_5xx", ClassifyWSAcquireError(err))
	})

	t.Run("dial_failed_other_status", func(t *testing.T) {
		err := &WSDialError{StatusCode: 418, Err: errors.New("teapot")}
		require.Equal(t, "dial_failed", ClassifyWSAcquireError(err))
	})

	t.Run("other", func(t *testing.T) {
		require.Equal(t, "acquire_conn", ClassifyWSAcquireError(errors.New("x")))
	})

	t.Run("nil", func(t *testing.T) {
		require.Equal(t, "acquire_conn", ClassifyWSAcquireError(nil))
	})
}

// TestClassifyOpenAIWSErrorEvent supplies explicit upgrade and
// previous-response error codes in JSON frames. It checks their reason labels
// and true eligibility flags for the outer recovery policy.
func TestClassifyOpenAIWSErrorEvent(t *testing.T) {
	reason, recoverable := ClassifyWSErrorEventFromRaw(protocolopenai.ParseWSErrorEventFields([]byte(`{"type":"error","error":{"code":"upgrade_required","message":"Upgrade required"}}`)))
	require.Equal(t, "upgrade_required", reason)
	require.True(t, recoverable)

	reason, recoverable = ClassifyWSErrorEventFromRaw(protocolopenai.ParseWSErrorEventFields([]byte(`{"type":"error","error":{"code":"previous_response_not_found","message":"not found"}}`)))
	require.Equal(t, "previous_response_not_found", reason)
	require.True(t, recoverable)
}

// TestOpenAIWSErrorHTTPStatus supplies invalid-input, authentication,
// permission, rate-limit, and server-error frames. It protects the HTTP status
// mapping used when the gateway reports those event failures.
func TestOpenAIWSErrorHTTPStatus(t *testing.T) {
	require.Equal(t, http.StatusBadRequest, WSErrorHTTPStatus([]byte(`{"type":"error","error":{"type":"invalid_request_error","code":"invalid_request","message":"invalid input"}}`)))
	require.Equal(t, http.StatusUnauthorized, WSErrorHTTPStatus([]byte(`{"type":"error","error":{"type":"authentication_error","code":"invalid_api_key","message":"auth failed"}}`)))
	require.Equal(t, http.StatusForbidden, WSErrorHTTPStatus([]byte(`{"type":"error","error":{"type":"permission_error","code":"forbidden","message":"forbidden"}}`)))
	require.Equal(t, http.StatusTooManyRequests, WSErrorHTTPStatus([]byte(`{"type":"error","error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"rate limited"}}`)))
	require.Equal(t, http.StatusBadGateway, WSErrorHTTPStatus([]byte(`{"type":"error","error":{"type":"server_error","code":"server_error","message":"server"}}`)))
}

// TestOpenAIWSErrorEventHelpers_ConsistentWithWrapper parses one invalid-input
// event and compares raw helpers with JSON wrappers. Reason, eligibility, and
// HTTP status must agree, including the expected BadRequest status.
func TestOpenAIWSErrorEventHelpers_ConsistentWithWrapper(t *testing.T) {
	message := []byte(`{"type":"error","error":{"type":"invalid_request_error","code":"invalid_request","message":"invalid input"}}`)
	codeRaw, errTypeRaw, errMsgRaw := protocolopenai.ParseWSErrorEventFields(message)

	rawReason, rawRecoverable := ClassifyWSErrorEventFromRaw(codeRaw, errTypeRaw, errMsgRaw)
	require.Equal(t, "event_error", rawReason)
	require.False(t, rawRecoverable)

	wrappedStatus := WSErrorHTTPStatus(message)
	rawStatus := WSErrorHTTPStatusFromRaw(codeRaw, errTypeRaw)
	require.Equal(t, wrappedStatus, rawStatus)
	require.Equal(t, http.StatusBadRequest, rawStatus)
}

// TestOpenAIWSErrorHTTPStatusFromRaw_UsageLimitReachedIs429 supplies
// usage-limit type and rate-limit code independently. Each field alone must
// yield TooManyRequests, protecting both raw event evidence forms.
func TestOpenAIWSErrorHTTPStatusFromRaw_UsageLimitReachedIs429(t *testing.T) {
	require.Equal(t, http.StatusTooManyRequests, WSErrorHTTPStatusFromRaw("", "usage_limit_reached"))
	require.Equal(t, http.StatusTooManyRequests, WSErrorHTTPStatusFromRaw("rate_limit_exceeded", ""))
}
