package ops

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestParseOpsErrorResponseAndInferStreamStatus checks SSE precedence over JSON,
// response.failed precedence over generic error frames, and status inference.
func TestParseOpsErrorResponseAndInferStreamStatus(t *testing.T) {
	sse := "event: error\n" +
		`data: {"type":"error","error":{"code":"rate_limit_exceeded","message":"first warning"}}` + "\n\n" +
		"event: response.failed\n" +
		`data: {"type":"response.failed","response":{"error":{"code":"server_is_overloaded","message":"capacity exhausted"}}}` + "\n\n"

	parsed := ParseOpsErrorResponse([]byte(sse))
	require.True(t, parsed.StreamFailure)
	require.Equal(t, "overloaded_error", parsed.ErrorType)
	require.Equal(t, "server_is_overloaded", parsed.Code)
	require.Equal(t, "capacity exhausted", parsed.Message)
	require.Equal(t, 503, InferStreamFailureStatus(parsed))

	jsonErr := ParseOpsErrorResponse([]byte(`{"error":{"type":"permission_error","code":"GROUP_DELETED","message":"deleted"}}`))
	require.False(t, jsonErr.StreamFailure)
	require.Equal(t, "permission_error", jsonErr.ErrorType)
	require.Equal(t, "GROUP_DELETED", jsonErr.Code)
	require.Equal(t, "deleted", jsonErr.Message)
}

// TestSanitizeOpsSSEDataForPersistenceRedactsAndMarksTruncatedJSON checks that
// complete JSON frames are redacted while truncated JSON fragments are replaced.
func TestSanitizeOpsSSEDataForPersistenceRedactsAndMarksTruncatedJSON(t *testing.T) {
	truncated := []byte("event: response.failed\r\ndata: {\"api_key\":\"sk-secret-value")
	got := SanitizeOpsSSEDataForPersistence(truncated)
	require.Contains(t, got, `data: {"payload_truncated":true}`)
	require.NotContains(t, got, "sk-secret-value")
}

// TestShouldSkipMonitoringAndAdvancedErrorFilters checks final-event skip
// precedence and category-specific advanced log filters.
func TestShouldSkipMonitoringAndAdvancedErrorFilters(t *testing.T) {
	events := []*OpsUpstreamErrorEvent{
		{ProviderID: 1, SkipMonitoring: true},
		{ProviderID: 2, SkipMonitoring: false},
	}
	require.False(t, ShouldSkipMonitoringFromUpstreamEvents(false, events))
	require.True(t, ShouldSkipMonitoringFromUpstreamEvents(true, events))
	require.True(t, ShouldSkipMonitoringFromUpstreamEvents(false, events[:1]))

	settings := OpsAdvancedSettings{
		IgnoreCountTokensErrors:         true,
		IgnoreContextCanceled:           true,
		IgnoreInsufficientBalanceErrors: true,
	}
	require.True(t, ShouldSkipOpsErrorLog(settings, "failed", "", "/v1/messages/count_tokens"))
	require.True(t, ShouldSkipOpsErrorLog(settings, "Context Canceled", "", "/v1/responses"))
	require.True(t, ShouldSkipOpsErrorLog(settings, "", `{"error":"insufficient_quota"}`, "/v1/responses"))
	require.False(t, ShouldSkipOpsErrorLog(settings, "upstream 502", "bad gateway", "/v1/responses"))
}

// TestShouldSkipSLAFromUpstreamEvents verifies that explicit request flags
// always exclude SLA and that attempt lists consult only the last non-nil
// upstream event so earlier failover attempts cannot hide a later failure.
func TestShouldSkipSLAFromUpstreamEvents(t *testing.T) {
	events := []*OpsUpstreamErrorEvent{
		{ProviderID: 1, SkipSLA: true},
		{ProviderID: 2, SkipSLA: false},
	}
	require.False(t, ShouldSkipSLAFromUpstreamEvents(false, events))
	require.True(t, ShouldSkipSLAFromUpstreamEvents(true, events))
	require.True(t, ShouldSkipSLAFromUpstreamEvents(false, events[:1]))
	require.True(t, ShouldSkipSLAFromUpstreamEvents(false, []*OpsUpstreamErrorEvent{
		{ProviderID: 1, SkipSLA: false},
		{ProviderID: 2, SkipSLA: true},
		nil,
	}))
	require.False(t, ShouldSkipSLAFromUpstreamEvents(false, nil))
}

// A later local refusal can occur before its own upstream dispatch. It must
// not inherit rule flags from a provider that has already been left.
func TestRecoveredAttemptDoesNotSuppressLocalFailure(t *testing.T) {
	events := []*OpsUpstreamErrorEvent{{SkipMonitoring: true, SkipSLA: true, RecoveryAction: "switch"}}
	require.False(t, ShouldSkipMonitoringFromUpstreamEvents(false, events))
	require.False(t, ShouldSkipSLAFromUpstreamEvents(false, events))
}
