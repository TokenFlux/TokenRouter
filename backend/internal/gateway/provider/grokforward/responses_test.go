package grokforward

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	"github.com/TokenFlux/TokenRouter/internal/protocol/bridge"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
)

// stubGrokPorts records request patching, tool-mapping publication, and stream
// output while satisfying Ports and IRClientToolPorts for unit tests.
type stubGrokPorts struct {
	sentBody          []byte                            // request body captured at Build
	upstreamSSE       string                            // scripted SSE response payload
	streamedOut       string                            // bytes read by ReadStream after body wrapping
	legacyMapping     bridge.ResponsesClientToolMapping // published legacy mapping
	legacyCalls       int                               // ClientTools call count
	irToolMap         *convert.ToolMap                  // published IR ToolMap
	irMapCalls        int                               // ClientToolMap call count
	invalidReqMessage string                            // captured InvalidRequest message
	invalidReqParam   string                            // captured InvalidRequest parameter
}

// BillingModel returns model unchanged for unit tests.
func (*stubGrokPorts) BillingModel(m string) string { return m }

// UpstreamModel returns model unchanged for unit tests.
func (*stubGrokPorts) UpstreamModel(m string) string { return m }

// InvalidRequest records local rejection parameters.
func (s *stubGrokPorts) InvalidRequest(msg, param string) {
	s.invalidReqMessage = msg
	s.invalidReqParam = param
}

// SetError ignores diagnostic status recording in unit tests.
func (*stubGrokPorts) SetError(int, string, string) {}

// ClientTools records legacy client-tool mapping publication.
func (s *stubGrokPorts) ClientTools(m bridge.ResponsesClientToolMapping) {
	s.legacyCalls++
	s.legacyMapping = m
}

// ClientToolMap records IR ToolMap publication.
func (s *stubGrokPorts) ClientToolMap(tm *convert.ToolMap) {
	s.irMapCalls++
	s.irToolMap = tm.Clone()
}

// CacheIdentity returns a deterministic cache key for unit tests.
func (*stubGrokPorts) CacheIdentity([]byte, string) string { return "cache-1" }

// FreeCacheRoute returns body unchanged.
func (*stubGrokPorts) FreeCacheRoute(body, _ []byte, _ string) ([]byte, error) { return body, nil }

// Credential succeeds immediately in unit tests.
func (*stubGrokPorts) Credential(context.Context) error { return nil }

// Detach returns ctx and a no-op release callback.
func (*stubGrokPorts) Detach(ctx context.Context) (context.Context, func()) {
	return ctx, func() {}
}

// ResolveProxy is a no-op in unit tests.
func (*stubGrokPorts) ResolveProxy() {}

// Build captures body and constructs a synthetic HTTP request.
func (s *stubGrokPorts) Build(ctx context.Context, body []byte, _ string, _ bool) (*http.Request, error) {
	s.sentBody = bytes.Clone(body)
	return http.NewRequestWithContext(ctx, http.MethodPost, "https://api.x.ai/v1/responses", bytes.NewReader(body))
}

// Do returns an HTTP 200 event-stream carrying s.upstreamSSE.
func (s *stubGrokPorts) Do(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(s.upstreamSSE)),
	}, nil
}

// ReadError reads all error bytes from resp.Body.
func (*stubGrokPorts) ReadError(resp *http.Response) []byte {
	b, _ := io.ReadAll(resp.Body)
	return b
}

// Latency ignores timing metrics in unit tests.
func (*stubGrokPorts) Latency(int64) {}

// TransportError returns err unchanged.
func (*stubGrokPorts) TransportError(_ context.Context, err error) error { return err }

// ReplayNotice ignores replay logging in unit tests.
func (*stubGrokPorts) ReplayNotice(bool) {}

// ErrorMessage returns body as a string.
func (*stubGrokPorts) ErrorMessage(b []byte) string { return string(b) }

// Health returns a non-failover generic decision.
func (*stubGrokPorts) Health(context.Context, int, http.Header, []byte, string, bool) Decision {
	return Decision{Generic: true}
}

// Observe ignores failure notices in unit tests.
func (*stubGrokPorts) Observe(Notice) {}

// HandleError returns nil result and nil error for stubbed tests.
func (*stubGrokPorts) HandleError(context.Context, *http.Response, []byte, string) (*forwardcore.OpenAIResult, error) {
	return nil, nil
}

// ShouldMarkTeam returns false in unit tests.
func (*stubGrokPorts) ShouldMarkTeam(int, []byte) bool { return false }

// MarkTeam is a no-op in unit tests.
func (*stubGrokPorts) MarkTeam(string) {}

// RetryMetadata returns non-retryable metadata.
func (*stubGrokPorts) RetryMetadata(int, []byte) Retry { return Retry{} }

// Failure returns a generic error placeholder.
func (*stubGrokPorts) Failure(Failure) error { return io.ErrUnexpectedEOF }

// ObserveSuccess is a no-op in unit tests.
func (*stubGrokPorts) ObserveSuccess(context.Context, http.Header, int, string) {}

// ReadStream drains the wrapped resp.Body into s.streamedOut and reports usage.
func (s *stubGrokPorts) ReadStream(_ context.Context, resp *http.Response, _ time.Time, _, _ string) (upstream.ResponsesObservation, error) {
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return upstream.ResponsesObservation{}, err
	}
	s.streamedOut = string(b)
	return upstream.ResponsesObservation{
		ResponseID: "resp_stub",
		Usage:      &wire.ForwardUsage{InputTokens: 3, OutputTokens: 2},
		HasUsage:   true,
		Served:     true,
	}, nil
}

// ReadNonStream drains resp.Body and reports usage.
func (*stubGrokPorts) ReadNonStream(_ context.Context, resp *http.Response, _, _ string) (upstream.ResponsesObservation, error) {
	_, err := io.ReadAll(resp.Body)
	return upstream.ResponsesObservation{
		ResponseID: "resp_stub",
		Usage:      &wire.ForwardUsage{InputTokens: 3, OutputTokens: 2},
		HasUsage:   true,
		Served:     true,
	}, err
}

// Sink returns nil for stubbed reader tests.
func (*stubGrokPorts) Sink() upstream.OutputSink { return nil }

// Effort returns nil in unit tests.
func (*stubGrokPorts) Effort([]byte, string) *string { return nil }

// ReadBody reads all bytes from resp.Body.
func (*stubGrokPorts) ReadBody(resp *http.Response) ([]byte, error) { return io.ReadAll(resp.Body) }

// HasTokens reports whether usage has positive input or output tokens.
func (*stubGrokPorts) HasTokens(u *wire.ForwardUsage) bool {
	return u != nil && (u.InputTokens+u.OutputTokens) > 0
}

// TestForward_SwitchesBetweenLegacyAndIRClientToolsAndStreamRestorer verifies
// that Forward uses legacy PatchGrokResponsesBodyWithClientTools when
// UseIRConversion is false and switches to PatchGrokResponsesBodyWithToolMap
// plus NewResponsesToolStreamBody when UseIRConversion is true.
func TestForward_SwitchesBetweenLegacyAndIRClientToolsAndStreamRestorer(t *testing.T) {
	sse := strings.Join([]string{
		`: ping`,
		`data: {"type":"response.output_item.added","sequence_number":0,"output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"c1","name":"exec","status":"in_progress"}}`,
		``,
		`data: {"type":"response.function_call_arguments.done","sequence_number":1,"output_index":0,"item_id":"fc_1","name":"exec","arguments":"{\"input\":\"ls\"}"}`,
		``,
		`data: {"type":"response.output_item.done","sequence_number":2,"output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"c1","name":"exec","arguments":"{\"input\":\"ls\"}","status":"completed"}}`,
		``,
		`data: {"type":"response.completed","sequence_number":3,"response":{"id":"resp_stub","status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"c1","name":"exec","arguments":"{\"input\":\"ls\"}"}]}}`,
		``,
	}, "\n")
	body := []byte(`{"model":"grok-4.5","stream":true,"tools":[{"type":"custom","name":"exec"}],"input":"run ls"}`)
	in := Input{
		ProviderID:    7,
		ProviderName:  "grok",
		ProviderType:  "oauth",
		Platform:      "grok",
		OAuth:         true,
		HTTPPresent:   true,
		Body:          body,
		OriginalModel: "grok-4.5",
		Stream:        true,
		StartedAt:     time.Now(),
	}

	legacyPorts := &stubGrokPorts{upstreamSSE: sse}
	_, err := Forward(context.Background(), legacyPorts, Options{
		Codec:           grok.BodyCodec{NewID: uuid.NewString},
		UseIRConversion: false,
	}, in)
	require.NoError(t, err)
	require.Equal(t, 1, legacyPorts.legacyCalls)
	require.Zero(t, legacyPorts.irMapCalls)
	require.Equal(t, "function", gjson.GetBytes(legacyPorts.sentBody, "tools.0.type").String())
	require.Contains(t, legacyPorts.streamedOut, `"type":"custom_tool_call"`)

	irPorts := &stubGrokPorts{upstreamSSE: sse}
	_, err = Forward(context.Background(), irPorts, Options{
		Codec:           grok.BodyCodec{NewID: uuid.NewString},
		UseIRConversion: true,
		ResolveDialect: func(context.Context, string, []byte) convert.Dialect {
			return convert.Dialect{Tools: ir.ToolSupportFunction | ir.ToolSupportHostedWebSearch}
		},
	}, in)
	require.NoError(t, err)
	require.Zero(t, irPorts.legacyCalls)
	require.Equal(t, 2, irPorts.irMapCalls) // initial clear + published ToolMap
	require.NotNil(t, irPorts.irToolMap)
	require.True(t, irPorts.irToolMap.HasRestorations())
	require.Equal(t, "function", gjson.GetBytes(irPorts.sentBody, "tools.0.type").String())
	require.Contains(t, irPorts.streamedOut, `"type":"custom_tool_call"`)
	require.Contains(t, irPorts.streamedOut, `"input":"ls"`)
}
