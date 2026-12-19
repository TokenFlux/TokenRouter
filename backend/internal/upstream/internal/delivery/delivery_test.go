package delivery

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// delivery_test.go verifies ConvertedDelivery header deferral, staging release,
// disconnect tracking, closing/terminal error routing, Failure normalization,
// loss reporting, and ScanSSEFrames synchronous and idle-timeout behavior.

// recordingSink captures OutputHead metadata, payload writes, and flush counts.
type recordingSink struct {
	mu          sync.Mutex
	head        upstream.OutputHead
	beginCount  int
	writes      []string
	flushCount  int
	failOnWrite int
	writeErr    error
	completeCnt int
}

// blockingReader blocks Read until Close is invoked, reporting closure once.
type blockingReader struct {
	closed chan struct{}
	once   sync.Once
}

func (s *recordingSink) Begin(head upstream.OutputHead) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.beginCount++
	s.head = head
	return nil
}

func (s *recordingSink) Emit(ev upstream.OutputEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(ev.Data) > 0 {
		if s.failOnWrite > 0 && len(s.writes)+1 >= s.failOnWrite {
			if s.writeErr != nil {
				return s.writeErr
			}
			return errors.New("client write failed")
		}
		s.writes = append(s.writes, string(ev.Data))
	}
	if ev.Flush {
		s.flushCount++
	}
	return nil
}

func (s *recordingSink) Complete() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completeCnt++
	return nil
}

func (s *recordingSink) body() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.writes, "")
}

func (r *blockingReader) Read([]byte) (int, error) {
	<-r.closed
	return 0, io.ErrClosedPipe
}

func (r *blockingReader) Close() error {
	r.once.Do(func() { close(r.closed) })
	return nil
}

func newTestExchange(t *testing.T, client, upstreamProto protocol.ProtocolID) *convert.Exchange {
	t.Helper()
	ex, err := convert.NewExchange(
		[]byte(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		convert.Options{
			Route: convert.Route{
				Client:   client,
				Upstream: upstreamProto,
				Dialect: convert.Dialect{
					Name:         "anthropic",
					ReplayScheme: ir.SchemeAnthropic,
				},
			},
			ClientModel: "gpt-5",
			Runtime:     convert.DefaultRuntime(),
		},
	)
	require.NoError(t, err)
	_, err = ex.UpstreamRequest()
	require.NoError(t, err)
	return ex
}

func TestFailureNormalizeAndStreamError(t *testing.T) {
	failover := errors.New("retry")
	fo := Failure{Failover: failover}.Normalize(http.StatusBadGateway, "api_error", "fallback")
	require.Equal(t, failover, fo.Failover)
	require.Zero(t, fo.Status)

	norm := Failure{Code: "upstream_500"}.Normalize(0, "api_error", "default msg")
	require.Equal(t, http.StatusBadGateway, norm.Status)
	require.Equal(t, "api_error", norm.Type)
	require.Equal(t, "default msg", norm.Message)
	require.Equal(t, "upstream_500", norm.Code)

	se := norm.StreamError()
	require.Equal(t, norm.Status, se.Status)
	require.Equal(t, norm.Type, se.Type)
	require.Equal(t, norm.Code, se.Code)
	require.Equal(t, norm.Message, se.Message)
}

func TestWriteStandardSSEHeadersAndWrapRawTerminal(t *testing.T) {
	sink := &recordingSink{}
	out := upstream.NewDeferredOutputContext(sink)
	WriteStandardSSEHeaders(out, "req-1", true, func(h http.Header) {
		h.Set("Cache-Control", "private")
		h.Set("X-Request-Id", "req-upstream")
	})
	out.Writer.WriteHeaderNow()
	require.Equal(t, "text/event-stream", sink.head.Header.Get("Content-Type"))
	require.Equal(t, "private", sink.head.Header.Get("Cache-Control"))
	require.Equal(t, "keep-alive", sink.head.Header.Get("Connection"))
	require.Equal(t, "no", sink.head.Header.Get("X-Accel-Buffering"))
	require.Equal(t, "req-upstream", sink.head.Header.Get("X-Request-Id"))

	sink2 := &recordingSink{}
	out2 := upstream.NewDeferredOutputContext(sink2)
	WriteStandardSSEHeaders(out2, "req-2", false, func(h http.Header) {
		h.Set("Cache-Control", "private")
	})
	out2.Writer.WriteHeaderNow()
	require.Equal(t, "no-cache", sink2.head.Header.Get("Cache-Control"))
	require.Equal(t, "req-2", sink2.head.Header.Get("X-Request-Id"))

	require.Nil(t, WrapRawTerminalSSE(nil))
	var got []byte
	wrapped := WrapRawTerminalSSE(func(data []byte) bool {
		got = append([]byte(nil), data...)
		return true
	})
	require.True(t, wrapped(http.StatusBadGateway, "api_error", "c", "m", []byte("data: err\n\n")))
	require.Equal(t, "data: err\n\n", string(got))
}

func TestStageReleaseHeadersOnceAndDisconnect(t *testing.T) {
	sink := &recordingSink{}
	out := upstream.NewDeferredOutputContext(sink)
	ex := newTestExchange(t, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolAnthropicMessages)
	stream := ex.Stream()

	headerCalls := 0
	semanticCalls := 0
	allowRelease := false
	var disconnectErr error

	d := New(out, ex, stream, Options{
		DefaultErrorType: "api_error",
		PrepareHeaders: func() {
			headerCalls++
			WriteStandardSSEHeaders(out, "req-stage", false, nil)
		},
		OnSemantic: func() { semanticCalls++ },
		ShouldRelease: func(_ sse.Frame, hasSemantic bool) bool {
			return hasSemantic && allowRelease
		},
		OnDisconnect: func(err error) { disconnectErr = err },
	})

	d.StageOrWrite([]sse.Frame{
		{Event: "preamble", Data: []byte(`{"role":"assistant"}`)},
		{Event: "delta", Data: []byte(`{"text":"hi"}`), Semantic: true},
	})
	require.Equal(t, 1, semanticCalls)
	require.True(t, d.HasStaged())
	require.False(t, d.Started())
	require.Zero(t, headerCalls)

	allowRelease = true
	d.StageOrWrite([]sse.Frame{{Event: "delta", Data: []byte(`{"text":"!"}`), Semantic: true}})
	require.Equal(t, 2, semanticCalls)
	require.False(t, d.HasStaged())
	require.True(t, d.Started())
	require.True(t, d.IsContentWritten())
	require.Equal(t, 1, headerCalls)
	require.Equal(t, 1, sink.flushCount)
	require.Contains(t, sink.body(), `{"role":"assistant"}`)
	require.Contains(t, sink.body(), `{"text":"!"}`)

	sink.failOnWrite = len(sink.writes) + 1
	sink.writeErr = errors.New("broken pipe")
	d.StageOrWrite([]sse.Frame{{Event: "delta", Data: []byte(`{"text":"lost"}`), Semantic: true}})
	require.True(t, d.Disconnected())
	require.EqualError(t, disconnectErr, "broken pipe")
	require.Equal(t, 1, headerCalls)
}

func TestDiscardAndCommitForKeepaliveStop(t *testing.T) {
	sink := &recordingSink{}
	out := upstream.NewDeferredOutputContext(sink)
	d := New(out, nil, nil, Options{
		PrepareHeaders: func() { WriteStandardSSEHeaders(out, "", false, nil) },
	})
	d.StageOrWrite([]sse.Frame{{Data: []byte(`{"preamble":true}`)}})
	require.True(t, d.HasStaged())
	d.DiscardStaged()
	require.False(t, d.HasStaged())

	d.CommitForKeepaliveStop()
	require.Equal(t, 1, sink.beginCount)
	require.Equal(t, http.StatusOK, sink.head.Status)
}

func TestWriteClosingErrorFramesRawAndFallback(t *testing.T) {
	sink := &recordingSink{}
	out := upstream.NewDeferredOutputContext(sink)
	var rawCalled bool
	d := New(out, nil, nil, Options{
		CommitHeadersBeforeRawTerminal: true,
		PrepareHeaders:                 func() { WriteStandardSSEHeaders(out, "", false, nil) },
		WriteRawTerminalSSE: func(status int, errType, code, msg string, data []byte) bool {
			rawCalled = true
			require.Equal(t, 1, sink.beginCount)
			require.Equal(t, http.StatusBadGateway, status)
			require.Equal(t, "api_error", errType)
			require.Equal(t, "err_code", code)
			require.Equal(t, "boom", msg)
			require.Contains(t, string(data), `"error"`)
			return true
		},
	})
	d.WriteClosingErrorFrames(
		[]sse.Frame{{Event: "error", Data: []byte(`{"error":"boom"}`), Terminal: true}},
		&ir.StreamError{Status: http.StatusBadGateway, Type: "api_error", Code: "err_code", Message: "boom"},
	)
	require.True(t, rawCalled)
	require.True(t, d.Started())
	require.Zero(t, sink.flushCount, "sole terminal frame handled by WriteRawTerminalSSE should not trigger extra flush")

	sink2 := &recordingSink{}
	out2 := upstream.NewDeferredOutputContext(sink2)
	d2 := New(out2, nil, nil, Options{
		PrepareHeaders: func() { WriteStandardSSEHeaders(out2, "", false, nil) },
		WriteRawTerminalSSE: func(int, string, string, string, []byte) bool {
			return false
		},
	})
	d2.WriteClosingErrorFrames(
		[]sse.Frame{
			{Event: "close", Data: []byte(`{"stop":true}`)},
			{Event: "error", Data: []byte(`{"error":"boom"}`), Terminal: true},
		},
		&ir.StreamError{Status: http.StatusBadGateway, Type: "api_error", Message: "boom"},
	)
	require.Equal(t, 1, sink2.flushCount)
	require.Contains(t, sink2.body(), `{"stop":true}`)
	require.Contains(t, sink2.body(), `{"error":"boom"}`)
}

func TestDeliverFailureAndInterruptionModes(t *testing.T) {
	// Unstarted fallback JSON envelope.
	sink := &recordingSink{}
	out := upstream.NewDeferredOutputContext(sink)
	ex := newTestExchange(t, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolAnthropicMessages)
	d := New(out, ex, ex.Stream(), Options{DefaultErrorType: "server_error"})
	d.DeliverFailure(0, "", "bad_gw", "upstream down")
	require.Equal(t, http.StatusBadGateway, sink.head.Status)
	var env struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(sink.body()), &env))
	require.Equal(t, "server_error", env.Error.Type)
	require.Equal(t, "bad_gw", env.Error.Code)
	require.Equal(t, "upstream down", env.Error.Message)

	// Pre-committed SSE routes interruption to WriteLocalTerminalError.
	sink2 := &recordingSink{}
	out2 := upstream.NewDeferredOutputContext(sink2)
	ex2 := newTestExchange(t, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolAnthropicMessages)
	localCalled := false
	d2 := New(out2, ex2, ex2.Stream(), Options{
		DefaultErrorType: "server_error",
		CommittedSSE:     func() bool { return true },
		WriteLocalTerminalError: func(status int, errType, code, msg string) {
			localCalled = true
			require.Equal(t, http.StatusGatewayTimeout, status)
			require.Equal(t, "server_error", errType)
			require.Equal(t, "timeout", code)
			require.Equal(t, "timed out", msg)
		},
	})
	d2.DeliverInterruption(ErrStreamIdle, http.StatusGatewayTimeout, "timeout", "timed out", true)
	require.True(t, localCalled)

	// CheckWriterUnwritten suppresses fallback JSON when writer already committed.
	sink3 := &recordingSink{}
	out3 := upstream.NewDeferredOutputContext(sink3)
	out3.Writer.WriteHeader(http.StatusOK)
	out3.Writer.WriteHeaderNow()
	WriteUnstartedError(out3, nil, http.StatusBadGateway, "server_error", "", "ignored", true)
	require.Empty(t, sink3.body())
}

func TestLogLossesAndScanSSEFrames(t *testing.T) {
	ex := newTestExchange(t, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolAnthropicMessages)
	ex.ReplaceRequestLosses([]ir.Loss{
		{Kind: ir.LossReplayTokenDropped, Path: "a"},
		{Kind: ir.LossReplayTokenDropped, Path: "b"},
		{Kind: ir.LossExtraDropped, Path: "c"},
	})
	var gotTotal int
	var gotByKind map[string]int
	LogLosses(ex, func(total int, byKind map[string]int) {
		gotTotal = total
		gotByKind = byKind
	})
	require.Equal(t, 3, gotTotal)
	require.Equal(t, 2, gotByKind[string(ir.LossReplayTokenDropped)])
	require.Equal(t, 1, gotByKind[string(ir.LossExtraDropped)])

	// Synchronous early stop.
	var frames []string
	err := ScanSSEFrames(io.NopCloser(strings.NewReader("data: one\n\ndata: two\n\ndata: three\n\n")), 1024, 0, func(f sse.Frame) bool {
		frames = append(frames, string(bytes.TrimSpace(f.Data)))
		return len(frames) == 2
	})
	require.NoError(t, err)
	require.Equal(t, []string{"one", "two"}, frames)

	// Timed idle timeout closes body and returns ErrStreamIdle.
	br := &blockingReader{closed: make(chan struct{})}
	err = ScanSSEFrames(br, 1024, 25*time.Millisecond, func(sse.Frame) bool { return false })
	require.ErrorIs(t, err, ErrStreamIdle)
	select {
	case <-br.closed:
	default:
		t.Fatal("expected blockingReader to be closed on idle timeout")
	}
}
