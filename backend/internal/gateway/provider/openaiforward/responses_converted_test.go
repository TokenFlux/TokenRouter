package openaiforward

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// fakeConvertedPorts provides controllable in-memory stubs for RunConvertedResponses unit tests.
type fakeConvertedPorts struct {
	msgProfile          MessagesProfile  // returned by PrepareMessages
	msgRoute            Dispatch         // returned by PrepareMessages
	chatProfile         ChatProfile      // returned by PrepareChat
	dispatchedRoute     Dispatch         // recorded DispatchChat/DispatchMessages target
	dispatchedBody      []byte           // recorded body passed to DispatchChat/DispatchMessages
	cursorConverted     bool             // true when ConvertCursorResponsesToChat ran
	sentBodies          [][]byte         // outbound HTTP request bodies sent via Send
	responses           []*http.Response // queued HTTP responses returned by Send
	sinkBuf             bytes.Buffer     // downstream bytes captured by Sink
	sinkStatus          int              // committed HTTP status on Sink
	boundResponseID     string           // last ResponseID bound after success
	boundDigestChain    string           // last Anthropic digest chain bound after success
	deletedContinuation bool             // true when DeleteResponseID ran on recovery
	prevResponseID      string           // simulated saved previous_response_id
	continuationEnabled bool             // simulated ContinuationEnabled flag
}

// testForwardSink implements upstream.OutputSink over fakeConvertedPorts.
type testForwardSink struct {
	owner *fakeConvertedPorts // owning test port stub
}

// Begin records the HTTP status code on the owning stub.
func (s *testForwardSink) Begin(head upstream.OutputHead) error {
	s.owner.sinkStatus = head.Status
	return nil
}

// Emit appends payload bytes onto the owning stub's buffer.
func (s *testForwardSink) Emit(ev upstream.OutputEvent) error {
	if len(ev.Data) > 0 {
		_, _ = s.owner.sinkBuf.Write(ev.Data)
	}
	return nil
}

// PrepareMessages returns configured Messages profile and route.
func (f *fakeConvertedPorts) PrepareMessages(context.Context) (MessagesProfile, Dispatch, error) {
	return f.msgProfile, f.msgRoute, nil
}

// DispatchMessages records delegated route and body.
func (f *fakeConvertedPorts) DispatchMessages(_ context.Context, r Dispatch, body []byte, _, _ string) (*Result, error) {
	f.dispatchedRoute = r
	f.dispatchedBody = bytes.Clone(body)
	return &Result{Model: "delegated"}, nil
}

// PrepareChat returns configured Chat profile.
func (f *fakeConvertedPorts) PrepareChat(context.Context) (ChatProfile, error) {
	return f.chatProfile, nil
}

// DispatchChat records delegated route and body.
func (f *fakeConvertedPorts) DispatchChat(_ context.Context, r Dispatch, body []byte, _, _ string) (*Result, error) {
	f.dispatchedRoute = r
	f.dispatchedBody = bytes.Clone(body)
	return &Result{Model: "delegated"}, nil
}

// DefaultChat returns false in unit stubs unless RawChat is set on profile.
func (f *fakeConvertedPorts) DefaultChat() bool { return false }

// ClientAllowed admits all test requests.
func (f *fakeConvertedPorts) ClientAllowed(context.Context, []byte) bool { return true }

// PolicyDenied is a no-op stub.
func (f *fakeConvertedPorts) PolicyDenied() {}

// Reject records rejection status on sinkStatus.
func (f *fakeConvertedPorts) Reject(status int, _, _ string) { f.sinkStatus = status }

// SourceError records error status on sinkStatus.
func (f *fakeConvertedPorts) SourceError(_ protocol.ProtocolID, status int, _, _ string) {
	f.sinkStatus = status
}

// BillingModel returns model or fallback when blank.
func (f *fakeConvertedPorts) BillingModel(model, fallback string) string {
	if model != "" {
		return model
	}
	return fallback
}

// UpstreamModel maps claude-sonnet-4-5 to gpt-5.4 and preserves other names.
func (f *fakeConvertedPorts) UpstreamModel(model string) string {
	if model == "claude-sonnet-4-5" {
		return "gpt-5.4"
	}
	return model
}

// APIKeyID returns a fixed test key ID.
func (f *fakeConvertedPorts) APIKeyID() int64 { return 7 }

// IsolateCacheKey prefixes key with tenant scope.
func (f *fakeConvertedPorts) IsolateCacheKey(key string) string { return "k7:" + key }

// ClaudeSession returns empty so metadata or digest derivation runs.
func (f *fakeConvertedPorts) ClaudeSession([]byte) string { return "" }

// FindDigestKey returns no cached match by default.
func (f *fakeConvertedPorts) FindDigestKey(int64, string) (string, string) { return "", "" }

// ContinuationEnabled returns configured continuation support.
func (f *fakeConvertedPorts) ContinuationEnabled(string) bool { return f.continuationEnabled }

// ResponseID returns any configured previous_response_id.
func (f *fakeConvertedPorts) ResponseID(context.Context, string) string { return f.prevResponseID }

// ContinuationDisabled returns false.
func (f *fakeConvertedPorts) ContinuationDisabled(context.Context, string) bool { return false }

// ResolveResponsesDialect returns an OpenAI API Key dialect supporting web_search.
func (f *fakeConvertedPorts) ResolveResponsesDialect(string, []byte) (convert.Dialect, error) {
	return convert.Dialect{
		Tools:        convert.ToolSupportFunction | convert.ToolSupportHostedWebSearch,
		ReplayScheme: "openai",
		ProviderID:   11,
	}, nil
}

// ConversionRuntime returns convert.DefaultRuntime.
func (f *fakeConvertedPorts) ConversionRuntime() convert.Runtime { return convert.DefaultRuntime() }

// ConvertCursorResponsesToChat converts an input-shaped Chat body via convert.NewExchange.
func (f *fakeConvertedPorts) ConvertCursorResponsesToChat(body []byte) ([]byte, error) {
	f.cursorConverted = true
	ex, err := convert.NewExchange(body, convert.Options{
		Route: convert.Route{
			Client:   protocol.ProtocolOpenAIChatCompletions,
			Upstream: protocol.ProtocolOpenAIChatCompletions,
		},
	})
	if err != nil {
		return nil, err
	}
	return ex.UpstreamRequest()
}

// BetaFast returns false.
func (f *fakeConvertedPorts) BetaFast() bool { return false }

// MessagesEffortValue returns convertedEffort unchanged.
func (f *fakeConvertedPorts) MessagesEffortValue(_, _, convertedEffort string) string {
	return convertedEffort
}

// ToolNameReverse is a no-op stub.
func (f *fakeConvertedPorts) ToolNameReverse(map[string]string) {}

// ForcedTemplate returns empty.
func (f *fakeConvertedPorts) ForcedTemplate() string { return "" }

// ForcedInstructions returns unchanged.
func (f *fakeConvertedPorts) ForcedInstructions(map[string]any, string, TemplateData) (bool, error) {
	return false, nil
}

// ProviderIdentity is a no-op stub.
func (f *fakeConvertedPorts) ProviderIdentity(map[string]any, int64) {}

// TurnState returns empty.
func (f *fakeConvertedPorts) TurnState(context.Context, string) string { return "" }

// ApplyEffort returns body unchanged.
func (f *fakeConvertedPorts) ApplyEffort(_ context.Context, body []byte) ([]byte, bool, error) {
	return body, false, nil
}

// ApplyFast returns body unchanged.
func (f *fakeConvertedPorts) ApplyFast(_ context.Context, _ string, body []byte) ([]byte, error) {
	return body, nil
}

// ApplyChatFast returns body unchanged.
func (f *fakeConvertedPorts) ApplyChatFast(_ context.Context, _ string, body []byte) ([]byte, error) {
	return body, nil
}

// ResolvedServiceTier returns tier unchanged.
func (f *fakeConvertedPorts) ResolvedServiceTier(tier *string) *string { return tier }

// GrokCacheIdentity returns key.
func (f *fakeConvertedPorts) GrokCacheIdentity(_ []byte, key, _ string) string { return key }

// PatchGrokBody returns body unchanged.
func (f *fakeConvertedPorts) PatchGrokBody(body []byte, _ string) ([]byte, error) { return body, nil }

// GrokFreeToolRoute returns body unchanged.
func (f *fakeConvertedPorts) GrokFreeToolRoute(body, _ []byte, _ string) ([]byte, error) {
	return body, nil
}

// Credential returns a synthetic bearer token.
func (f *fakeConvertedPorts) Credential(context.Context) (string, error) { return "tok", nil }

// AccessToken returns a synthetic bearer token.
func (f *fakeConvertedPorts) AccessToken(context.Context) (string, error) { return "tok", nil }

// BindMessagesBridge is a no-op stub.
func (f *fakeConvertedPorts) BindMessagesBridge(bool) {}

// Build constructs an HTTP POST carrying body.
func (f *fakeConvertedPorts) Build(_ context.Context, ctx context.Context, body []byte, _ string, _ bool, _, _ string) (*http.Request, error) {
	return http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.test/v1/responses", bytes.NewReader(body))
}

// BuildChat constructs an HTTP POST carrying body.
func (f *fakeConvertedPorts) BuildChat(ctx context.Context, body []byte, _, _ string) (*http.Request, error) {
	return http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.test/v1/responses", bytes.NewReader(body))
}

// IsolatedSessionID returns a deterministic test session UUID.
func (f *fakeConvertedPorts) IsolatedSessionID(_ int64, cache string) string { return "sess-" + cache }

// UpstreamSessionKey returns key.
func (f *fakeConvertedPorts) UpstreamSessionKey(_ int64, key string) string { return key }

// Header returns empty.
func (f *fakeConvertedPorts) Header(string) string { return "" }

// PrepareTransport is a no-op stub.
func (f *fakeConvertedPorts) PrepareTransport() {}

// Send records the outbound request body and pops the next queued HTTP response.
func (f *fakeConvertedPorts) Send(r *http.Request) (*http.Response, error) {
	raw, _ := io.ReadAll(r.Body)
	f.sentBodies = append(f.sentBodies, raw)
	resp := f.responses[0]
	f.responses = f.responses[1:]
	return resp, nil
}

// TransportError returns err unchanged.
func (f *fakeConvertedPorts) TransportError(_ context.Context, err error) error { return err }

// ReadErrorBody reads all bytes from r.Body.
func (f *fakeConvertedPorts) ReadErrorBody(r *http.Response) []byte {
	b, _ := io.ReadAll(r.Body)
	return b
}

// ReadUpstreamError reads all bytes from r.Body.
func (f *fakeConvertedPorts) ReadUpstreamError(r *http.Response) ([]byte, string) {
	b, _ := io.ReadAll(r.Body)
	return b, string(b)
}

// IsAgentIdentity returns false.
func (f *fakeConvertedPorts) IsAgentIdentity(context.Context) bool { return false }

// RecoverAgentTask returns nil.
func (f *fakeConvertedPorts) RecoverAgentTask(context.Context) error { return nil }

// RedactErrorBody returns body unchanged.
func (f *fakeConvertedPorts) RedactErrorBody(_ context.Context, body []byte) []byte { return body }

// DisableContinuation clears prevResponseID.
func (f *fakeConvertedPorts) DisableContinuation(context.Context, string) { f.prevResponseID = "" }

// DeleteResponseID clears prevResponseID and records deletion.
func (f *fakeConvertedPorts) DeleteResponseID(context.Context, string) {
	f.deletedContinuation = true
	f.prevResponseID = ""
}

// FailoverHTTP returns nil.
func (f *fakeConvertedPorts) FailoverHTTP(context.Context, *http.Response, []byte, string, string) error {
	return nil
}

// SourceErrorResponse returns a basic HTTP error.
func (f *fakeConvertedPorts) SourceErrorResponse(_ protocol.ProtocolID, r *http.Response, _ string) (*Result, error) {
	return nil, io.ErrUnexpectedEOF
}

// UpdateGrokUsage is a no-op stub.
func (f *fakeConvertedPorts) UpdateGrokUsage(context.Context, string, http.Header, int) {}

// BindTurnState is a no-op stub.
func (f *fakeConvertedPorts) BindTurnState(context.Context, string, string) {}

// Sink returns a testForwardSink writing onto f.
func (f *fakeConvertedPorts) Sink() upstream.OutputSink { return &testForwardSink{owner: f} }

// ConvertedResponseOptions returns default ConvertedResponseOptions.
func (f *fakeConvertedPorts) ConvertedResponseOptions(*http.Response, protocol.ProtocolID, string, string, string, int) openai.ConvertedResponseOptions {
	return openai.ConvertedResponseOptions{}
}

// CyberPolicy returns false.
func (f *fakeConvertedPorts) CyberPolicy() bool { return false }

// BindResponseID records the bound response ID.
func (f *fakeConvertedPorts) BindResponseID(_ context.Context, _, id string) { f.boundResponseID = id }

// BindDigestKey records the bound digest chain.
func (f *fakeConvertedPorts) BindDigestKey(_ int64, chain, _, _ string) { f.boundDigestChain = chain }

// UpdateCodexUsage is a no-op stub.
func (f *fakeConvertedPorts) UpdateCodexUsage(context.Context, http.Header) {}

// TestRunConvertedResponses_MessagesRecoversPreviousResponseIDAndBindsDigest
// sends a Messages request with a stale previous_response_id that receives HTTP
// 400 previous_response_not_found on Attempt 1 and succeeds on Attempt 2. The
// runner deletes the stale ID, replays full history with the todo guard, and
// binds the new ResponseID and digest chain.
func TestRunConvertedResponses_MessagesRecoversPreviousResponseIDAndBindsDigest(t *testing.T) {
	okSSE := "event: response.created\n" +
		"data: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_new_2\",\"status\":\"in_progress\",\"model\":\"gpt-5.4-snap\"}}\n\n" +
		"event: response.output_item.done\n" +
		"data: {\"type\":\"response.output_item.done\",\"sequence_number\":1,\"output_index\":0,\"item\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"done\"}]}}\n\n" +
		"event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":{\"id\":\"resp_new_2\",\"status\":\"completed\",\"model\":\"gpt-5.4-snap\",\"output\":[],\"usage\":{\"input_tokens\":15,\"output_tokens\":3}}}\n\n"

	ports := &fakeConvertedPorts{
		msgProfile: MessagesProfile{
			Profile:               Profile{Platform: "openai", Type: "apikey"},
			ID:                    11,
			ContinuationSupported: true,
		},
		msgRoute:            DispatchResponses,
		continuationEnabled: true,
		prevResponseID:      "resp_stale_1",
		responses: []*http.Response{
			{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"previous_response_not_found","message":"Previous response not found"}}`)),
			},
			{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(okSSE)),
			},
		},
	}

	reqBody := []byte(`{` +
		`"model":"claude-sonnet-4-5",` +
		`"max_tokens":256,` +
		`"stream":false,` +
		`"tools":[{"type":"web_search_20250305","name":"web_search"}],` +
		`"messages":[` +
		`{"role":"user","content":"turn-1"},` +
		`{"role":"assistant","content":"reply-1"},` +
		`{"role":"user","content":"turn-2"}` +
		`]` +
		`}`)

	res, err := RunConvertedResponses(t.Context(), protocol.ProtocolAnthropicMessages, reqBody, "", "", false, ports)
	require.NoError(t, err)
	require.NotNil(t, res)
	require.True(t, ports.deletedContinuation)
	require.Len(t, ports.sentBodies, 2)
	require.Contains(t, string(ports.sentBodies[0]), `"previous_response_id":"resp_stale_1"`)
	require.NotContains(t, string(ports.sentBodies[0]), `"turn-1"`, "Attempt 1 continuation must trim to latest turn")
	require.NotContains(t, string(ports.sentBodies[1]), `"previous_response_id"`)
	require.Contains(t, string(ports.sentBodies[1]), `"turn-1"`, "Attempt 2 fallback must replay full history")
	require.Contains(t, string(ports.sentBodies[1]), `"type":"web_search"`)
	require.Equal(t, "resp_new_2", ports.boundResponseID)
	require.NotEmpty(t, ports.boundDigestChain)
	require.Equal(t, "gpt-5.4-snap", res.UpstreamResponseModel)
}

// TestRunConvertedResponses_CursorInputShapedChatHandlesResponsesAndNonResponses
// verifies both Cursor /v1/chat/completions branches lacking messages: targeting
// Responses upstream keeps native input while converting SSE back to Chat, and
// targeting a non-Responses route converts input to Chat messages via Exchange.
func TestRunConvertedResponses_CursorInputShapedChatHandlesResponsesAndNonResponses(t *testing.T) {
	cursorBody := []byte(`{` +
		`"model":"gpt-5.4",` +
		`"stream":false,` +
		`"prompt_cache_retention":"24h",` +
		`"stream_options":{"include_usage":true},` +
		`"input":[{"type":"message","role":"user","content":"cursor prompt","custom_cursor":9007199254740993}]` +
		`}`)

	okSSE := "event: response.created\n" +
		"data: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_cur\",\"status\":\"in_progress\",\"model\":\"gpt-5.4\"}}\n\n" +
		"event: response.output_item.done\n" +
		"data: {\"type\":\"response.output_item.done\",\"sequence_number\":1,\"output_index\":0,\"item\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"cursor reply\"}]}}\n\n" +
		"event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":{\"id\":\"resp_cur\",\"status\":\"completed\",\"model\":\"gpt-5.4\",\"output\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":2}}}\n\n"

	respPorts := &fakeConvertedPorts{
		chatProfile: ChatProfile{
			MessagesProfile:      MessagesProfile{Profile: Profile{Platform: "openai", Type: "apikey"}, ID: 21},
			Protocol:             protocol.ProtocolOpenAIResponses,
			ProtocolSlotDefaults: true,
			OpenAIAPIKey:         true,
		},
		responses: []*http.Response{{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(okSSE)),
		}},
	}
	res1, err1 := RunConvertedResponses(t.Context(), protocol.ProtocolOpenAIChatCompletions, cursorBody, "", "", false, respPorts)
	require.NoError(t, err1)
	require.NotNil(t, res1)
	require.False(t, respPorts.cursorConverted)
	require.Len(t, respPorts.sentBodies, 1)
	sentStr := string(respPorts.sentBodies[0])
	require.Contains(t, sentStr, `"custom_cursor":9007199254740993`)
	require.NotContains(t, sentStr, `"prompt_cache_retention"`)
	require.NotContains(t, sentStr, `"stream_options"`)
	require.Contains(t, respPorts.sinkBuf.String(), `"object":"chat.completion"`)
	require.Contains(t, respPorts.sinkBuf.String(), `"cursor reply"`)

	rawChatPorts := &fakeConvertedPorts{
		chatProfile: ChatProfile{
			MessagesProfile: MessagesProfile{Profile: Profile{Platform: "deepseek", Type: "apikey", RawChat: true}, ID: 22},
			Protocol:        protocol.ProtocolOpenAIChatCompletions,
		},
	}
	res2, err2 := RunConvertedResponses(t.Context(), protocol.ProtocolOpenAIChatCompletions, cursorBody, "", "", false, rawChatPorts)
	require.NoError(t, err2)
	require.NotNil(t, res2)
	require.True(t, rawChatPorts.cursorConverted)
	require.Equal(t, DispatchRawChat, rawChatPorts.dispatchedRoute)
	require.Contains(t, string(rawChatPorts.dispatchedBody), `"messages":[`)
	require.Contains(t, string(rawChatPorts.dispatchedBody), `"cursor prompt"`)
}
