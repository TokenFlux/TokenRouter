package httpapi

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
)

// ws_failure_frame_test.go covers terminal field selection and original evidence.

// TestWebSocketFailureProjection keeps public identity while removing aliases,
// private diagnostics and machine details invalidated by a rule.
func TestWebSocketFailureProjection(t *testing.T) {
	raw := []byte(`{"type":"response.failed","sequence_number":4,"message":"projects/private","code":"rate_limit_exceeded","response":{"id":"resp_1","status":"failed","instructions":"private","error":{"status_code":413,"type":"invalid_request_error","code":"request_too_large","param":"input[0]","message":"Request exceeds 20 MiB. projects/private"}}}`)
	rules := gatewaytestkit.ErrorRules([]*errorpolicy.ErrorPassthroughRule{gatewaytestkit.NonFailoverRule(413, "projects/private", 429, "Try later")})
	t.Cleanup(rules.Stop)
	for _, tc := range []struct {
		name                 string
		service              *errorpolicy.ErrorPassthroughService
		status               int
		code, message, param string
	}{
		{"builtin", nil, 413, "request_too_large", "Request payload exceeds the 20 MiB limit.", "input[0]"},
		{"rule", rules, 429, "rate_limit_error", "Try later", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame, observed := ProjectWebSocketFailure(tc.service, "openai", raw)
			require.NotContains(t, string(frame), "private")
			require.NotContains(t, string(frame), "rate_limit_exceeded")
			require.Equal(t, int64(4), gjson.GetBytes(frame, "sequence_number").Int())
			require.Equal(t, "resp_1", gjson.GetBytes(frame, "response.id").String())
			require.Equal(t, "failed", gjson.GetBytes(frame, "response.status").String())
			failure := gjson.GetBytes(frame, "response.error")
			require.Equal(t, int64(tc.status), failure.Get("status_code").Int())
			require.Equal(t, tc.code, failure.Get("code").String())
			require.Equal(t, tc.message, failure.Get("message").String())
			require.Equal(t, tc.param, failure.Get("param").String())
			require.Equal(t, 413, observed.EventStatus)
			require.Equal(t, tc.status, observed.IntendedStatus)
			require.Equal(t, tc.message, observed.Message)
			require.Contains(t, string(raw), "projects/private")
		})
	}
}

// Symbolic errors can contain request echoes even when the public message is clean.
func TestWebSocketSymbolicFailureDiagnostics(t *testing.T) {
	for _, raw := range []string{
		`{"type":"response.failed","response":{"id":"resp_1","instructions":"private","error":{"code":"server_error","message":"busy"}}}`,
		`{"type":"error","error":{"code":"server_error","message":"busy","details":"private"}}`,
		`{"type":"error","error":{"code":"server_error","message":"busy","param":"projects/private"}}`,
	} {
		frame, f := ProjectWebSocketFailure(nil, "openai", []byte(raw))
		require.Zero(t, f.EventStatus)
		require.NotContains(t, string(frame), "private")
		require.Contains(t, string(frame), "busy")
	}
}
