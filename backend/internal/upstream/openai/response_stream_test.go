package openai

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// response_stream_test.go verifies CodexToolCorrector gating on
// ReadStreamingResponse (enabled only for CodexFailureTerminal on
// non-"response." events) and the OpenAI Responses RestoreClientTools error prefix.

type streamTestSink struct {
	buf bytes.Buffer
}

func (*streamTestSink) Begin(upstream.OutputHead) error { return nil }

func (s *streamTestSink) Emit(ev upstream.OutputEvent) error {
	_, _ = s.buf.Write(ev.Data)
	return nil
}

func newBaseStreamOptions(corrector *CodexToolCorrector, codex bool) StreamOptions {
	committed := false
	return StreamOptions{
		CodexFailureTerminal: codex,
		MaxLineSize:          1024 * 1024,
		Observe:              func([]byte, string) {},
		Logf:                 func(string, ...any) {},
		PrepareHeaders: func(_ http.Header, _ bool, _ http.Header) http.Header {
			return nil
		},
		WriteLocalStreamError: func([]byte) (int, error) { return 0, nil },
		IsCommitted:           func() bool { return committed },
		WriteRejection:        func(int, string, string) { committed = true },
		ClientOutputStarted:   func(started bool) bool { return started },
		ClearDisconnect:       func() {},
		RecordDisconnect:      func(error, string) {},
		TerminalSideEffects:   func([]byte, string, http.Header, string) {},
		Failover:              func(string, []byte, string) error { return nil },
		FailoverWithModel:     func(string, []byte, string, string, http.Header) error { return nil },
		MarkSafeFailover:      func(error) {},
		RecordError:           func(string, string, []byte, string) {},
		CompactFallback:       func([]byte, string) error { return nil },
		ErrorRule:             func([]byte, string) (int, string, string, bool) { return 0, "", "", false },
		CapacitySuppressed:    func(string, string) {},
		MarkCyber:             func(CyberObservation) {},
		ToolCorrector:         corrector,
		RestoreClientTools:    func(b []byte) ([]byte, error) { return b, nil },
		RestoreNamespace:      func(b []byte) ([]byte, error) { return b, nil },
		RestoreToolNames:      func(b []byte, _ string) []byte { return b },
		EmptyCompleted:        func(string) error { return nil },
		StreamTimeout:         func(string) {},
		IdleCooldown:          func() {},
		IdleFailover:          func(time.Duration) error { return nil },
		FirstOutputError:      func(time.Time, string, string, time.Duration, string, http.Header) error { return nil },
		BuildOpenAIResponseFailedSSE: func(string, string, []byte, string) string {
			return ""
		},
		WrapOpenAIUpstreamWarningIfCyber: func(_ int, _ []byte, _ string, err error) error {
			return err
		},
		TruncateString:                      func(s string, _ int) string { return s },
		OpenAIStreamEventIsTerminalWithType: wire.OpenAIStreamEventIsTerminalWithType,
	}
}

func TestReadStreamingResponse_ToolCorrectorGating(t *testing.T) {
	chatShapedSSE := "data: {\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"execute_bash\",\"arguments\":\"{}\"}}]}\n\n" +
		"event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\"}}\n\n"

	// Non-Codex stream must not invoke CodexToolCorrector even on Chat-shaped payload.
	corrector := NewCodexToolCorrector()
	sink := &streamTestSink{}
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(chatShapedSSE))}
	_, err := ReadStreamingResponse(t.Context(), resp, upstream.NewOutputContext(sink), newBaseStreamOptions(corrector, false), time.Now(), "gpt-5", "gpt-5", "")
	require.NoError(t, err)
	require.Zero(t, corrector.totalCorrected.Load())
	require.Contains(t, sink.buf.String(), `"name":"execute_bash"`)

	// Codex stream must skip standard response.* events.
	responsesShapedSSE := "event: response.output_item.added\n" +
		"data: {\"type\":\"response.output_item.added\",\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"execute_bash\",\"arguments\":\"{}\"}}]}\n\n" +
		"event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_2\",\"status\":\"completed\"}}\n\n"
	corrector2 := NewCodexToolCorrector()
	sink2 := &streamTestSink{}
	resp2 := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(responsesShapedSSE))}
	_, err = ReadStreamingResponse(t.Context(), resp2, upstream.NewOutputContext(sink2), newBaseStreamOptions(corrector2, true), time.Now(), "gpt-5", "gpt-5", "")
	require.NoError(t, err)
	require.Zero(t, corrector2.totalCorrected.Load())
	require.Contains(t, sink2.buf.String(), `"name":"execute_bash"`)

	// Codex stream applies CodexToolCorrector on non-response.* Chat-shaped events.
	corrector3 := NewCodexToolCorrector()
	sink3 := &streamTestSink{}
	resp3 := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(chatShapedSSE))}
	_, err = ReadStreamingResponse(t.Context(), resp3, upstream.NewOutputContext(sink3), newBaseStreamOptions(corrector3, true), time.Now(), "gpt-5", "gpt-5", "")
	require.NoError(t, err)
	require.Equal(t, int64(1), corrector3.totalCorrected.Load())
	require.Contains(t, sink3.buf.String(), `"name":"bash"`)

	// Nil ToolCorrector with CodexFailureTerminal=true must not panic.
	sink4 := &streamTestSink{}
	resp4 := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(chatShapedSSE))}
	_, err = ReadStreamingResponse(t.Context(), resp4, upstream.NewOutputContext(sink4), newBaseStreamOptions(nil, true), time.Now(), "gpt-5", "gpt-5", "")
	require.NoError(t, err)
}

func TestReadStreamingResponse_RestoreClientToolsErrorMessage(t *testing.T) {
	sseBody := "event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_3\",\"status\":\"completed\"}}\n\n"
	opts := newBaseStreamOptions(nil, false)
	opts.RestoreClientTools = func([]byte) ([]byte, error) {
		return nil, errors.New("boom")
	}
	sink := &streamTestSink{}
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(sseBody))}
	_, err := ReadStreamingResponse(t.Context(), resp, upstream.NewOutputContext(sink), opts, time.Now(), "gpt-5", "gpt-5", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "restore OpenAI Responses client tool response: boom")
	require.NotContains(t, err.Error(), "Grok")
}
