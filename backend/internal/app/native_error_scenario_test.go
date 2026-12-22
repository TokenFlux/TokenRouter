package app

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
)

// TestProtocolLabGatewayNativeRejections exercises the gateway's native
// readers with actual HTTP 200 response headers and explicit failure evidence.
func TestProtocolLabGatewayNativeRejections(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		stream       bool
		body         string
	}{
		{"chat_json", "openai_chat", false, `{"error":{"type":"invalid_request_error","status_code":413,"message":"too large"}}`},
		{"chat_sse", "openai_chat", true, "data: " + `{"error":{"type":"invalid_request_error","status_code":413,"message":"too large"}}` + "\n\n"},
		{"messages_json", "anthropic", false, `{"type":"error","error":{"type":"request_too_large","message":"too large"}}`},
		{"messages_sse", "anthropic", true, "event: error\ndata: " + `{"type":"error","error":{"type":"request_too_large","message":"too large"}}` + "\n\n"},
		{"responses_json", "openai", false, `{"id":"resp_1","object":"response","status":"failed","error":{"status_code":413,"type":"invalid_request_error","message":"too large"}}`},
		{"responses_buffered", "openai", false, "data: " + `{"type":"response.failed","response":{"status":"failed","error":{"status_code":413,"code":"context_length_exceeded","message":"maximum context length exceeded"}}}` + "\n\n"},
		{"responses_bare", "openai", false, "data: " + `{"type":"error","status_code":413,"error":{"type":"invalid_request_error","message":"too large"}}` + "\n\n"},
		{"responses_stream", "openai", true, "data: " + `{"type":"response.failed","response":{"status":"failed","error":{"status_code":413,"type":"invalid_request_error","message":"too large"}}}` + "\n\n"},
		{"gemini_json", "gemini", false, `{"error":{"code":413,"message":"too large","status":"RESOURCE_EXHAUSTED"}}`},
	} {
		spec := findLabProviderKind(tc.target)
		row := conversionRouteEntry{ClientProtocol: spec.upstreamProtocol, Platform: spec.platform, ProviderType: spec.providerType, UpstreamProtocol: spec.upstreamProtocol}
		t.Run(tc.name, func(t *testing.T) { checkGatewayError(t, row, tc.stream, 200, tc.body, nil, 413) })
		t.Run(tc.name+"_override", func(t *testing.T) {
			rule := &errorpolicy.ErrorPassthroughRule{Enabled: true, MatchMode: errorpolicy.MatchModeAll, ErrorCodes: []int{413}, ResponseCode: new(429), CustomMessage: new("Mapped for this client")}
			checkGatewayError(t, row, tc.stream, 200, tc.body, []*errorpolicy.ErrorPassthroughRule{rule}, 429)
		})
	}
}

// assertUnbilledRejection checks the actual selected provider and both
// settlement stores, including commands that would have charged zero.
func assertUnbilledRejection(t *testing.T, lab *protocolLabRouter) {
	t.Helper()
	rec, ok := lab.ProviderRecord(701)
	require.True(t, ok)
	require.True(t, rec.Schedulable, rec.Status)
	require.Zero(t, lab.FeedbackSnapshot(701).ErrorRate)
	lab.settlements.mu.Lock()
	defer lab.settlements.mu.Unlock()
	require.Empty(t, lab.settlements.commands)
}

// TestProtocolLabGatewayMessageStatus prevents the native event path from
// attributing ordinary input failures to provider credentials.
func TestProtocolLabGatewayMessageStatus(t *testing.T) {
	spec := findLabProviderKind("anthropic")
	row := conversionRouteEntry{ClientProtocol: spec.upstreamProtocol, Platform: spec.platform, ProviderType: spec.providerType, UpstreamProtocol: spec.upstreamProtocol}
	for _, tc := range []struct {
		kind string
		want int
	}{
		{"invalid_request_error", 400}, {"not_found_error", 404}, {"rate_limit_error", 429},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			checkGatewayError(t, row, true, 200, "event: error\ndata: "+`{"type":"error","error":{"type":"`+tc.kind+`","message":"request rejected"}}`+"\n\n", nil, tc.want)
		})
	}
}
