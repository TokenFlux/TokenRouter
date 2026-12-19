package openai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
)

// TestCoderOpenAIWSClientDialer_ProxyHTTPClientReuse looks up two proxy
// addresses through one dialer. Matching addresses must return the same cached
// client, while a different address must select separate client storage.
func TestCoderOpenAIWSClientDialer_ProxyHTTPClientReuse(t *testing.T) {
	dialer := NewDefaultWSClientDialer()
	impl, ok := dialer.(*CoderWSClientDialer)
	require.True(t, ok)

	c1, err := impl.ProxyHTTPClient("http://127.0.0.1:8080", nil)
	require.NoError(t, err)
	c2, err := impl.ProxyHTTPClient("http://127.0.0.1:8080", nil)
	require.NoError(t, err)
	require.Same(t, c1, c2, "同一代理地址应复用同一个 HTTP 客户端")

	c3, err := impl.ProxyHTTPClient("http://127.0.0.1:8081", nil)
	require.NoError(t, err)
	require.NotSame(t, c1, c3, "不同代理地址应分离客户端")
}

// TestCoderOpenAIWSClientDialer_ProxyHTTPClientInvalidURL requests a client
// using malformed proxy text. The lookup must fail before a handshake client is
// returned, protecting proxy parsing at the cache entry point.
func TestCoderOpenAIWSClientDialer_ProxyHTTPClientInvalidURL(t *testing.T) {
	dialer := NewDefaultWSClientDialer()
	impl, ok := dialer.(*CoderWSClientDialer)
	require.True(t, ok)

	_, err := impl.ProxyHTTPClient("://bad", nil)
	require.Error(t, err)
}

// TestCoderOpenAIWSClientDialer_TransportMetricsSnapshot performs one repeated
// lookup and one different proxy lookup. It checks one hit, two created-client
// misses, and the derived one-third reuse ratio.
func TestCoderOpenAIWSClientDialer_TransportMetricsSnapshot(t *testing.T) {
	dialer := NewDefaultWSClientDialer()
	impl, ok := dialer.(*CoderWSClientDialer)
	require.True(t, ok)

	_, err := impl.ProxyHTTPClient("http://127.0.0.1:18080", nil)
	require.NoError(t, err)
	_, err = impl.ProxyHTTPClient("http://127.0.0.1:18080", nil)
	require.NoError(t, err)
	_, err = impl.ProxyHTTPClient("http://127.0.0.1:18081", nil)
	require.NoError(t, err)

	snapshot := impl.SnapshotTransportMetrics()
	require.Equal(t, int64(1), snapshot.ProxyClientCacheHits)
	require.Equal(t, int64(2), snapshot.ProxyClientCacheMisses)
	require.InDelta(t, 1.0/3.0, snapshot.TransportReuseRatio, 0.0001)
}

// TestCoderOpenAIWSClientDialer_DelegatesToSharedHTTP1Pool verifies that
// ProxyHTTPClient uses the shared httpclient pool with HTTP1Only enabled,
// stays distinct from non-HTTP1Only entries, and shares one entry for a TLS
// profile and its stripped HTTP/1-only counterpart.
func TestCoderOpenAIWSClientDialer_DelegatesToSharedHTTP1Pool(t *testing.T) {
	dialer := NewDefaultWSClientDialer()
	impl, ok := dialer.(*CoderWSClientDialer)
	require.True(t, ok)

	proxyAddr := "http://127.0.0.1:48080"
	wsClient, err := impl.ProxyHTTPClient(proxyAddr, nil)
	require.NoError(t, err)
	require.NotNil(t, wsClient)

	nonHTTP1Opts := openAIWSClientOptions(proxyAddr, nil)
	nonHTTP1Opts.HTTP1Only = false
	nonHTTP1Client, err := httpclient.GetClient(nonHTTP1Opts)
	require.NoError(t, err)
	require.NotSame(t, wsClient, nonHTTP1Client)

	profile := &tlsfingerprint.Profile{Name: "h2", ALPNProtocols: []string{"h2", "http/1.1"}}
	h2Client, err := impl.ProxyHTTPClient(proxyAddr, profile)
	require.NoError(t, err)
	h1Client, err := impl.ProxyHTTPClient(proxyAddr, tlsfingerprint.HTTP1OnlyProfile(profile))
	require.NoError(t, err)
	require.Same(t, h2Client, h1Client)
	require.NotSame(t, wsClient, h2Client)
}

// TestCoderOpenAIWSClientConn_DoesNotSupportIdlePingWithoutReader inspects the
// coder adapter capability without a live socket. It expects false, protecting
// the pool rule that avoids readerless idle pings for this transport.
func TestCoderOpenAIWSClientConn_DoesNotSupportIdlePingWithoutReader(t *testing.T) {
	require.False(t, (&coderOpenAIWSClientConn{}).SupportsIdlePingWithoutReader())
}

// TestCoderOpenAIWSClientConn_LiveIdlePingAndPeerClose dials a local WebSocket
// server that answers an idle ping, sends one text frame, and closes with 1008.
// It verifies live idle-ping support, ordered frame delivery before peer-close
// publication, and immediate WriteJSON rejection once peer closure is observed.
func TestCoderOpenAIWSClientConn_LiveIdlePingAndPeerClose(t *testing.T) {
	proceedClose := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serverConn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = serverConn.CloseNow() }()

		readDone := make(chan struct{})
		go func() {
			defer close(readDone)
			// Keep server Read active so coder/websocket replies to client Ping frames
			// until this test triggers the policy-violation close.
			_, _, _ = serverConn.Read(r.Context())
		}()

		<-proceedClose
		writeCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		_ = serverConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.created"}`))
		cancel()
		_ = serverConn.Close(coderws.StatusPolicyViolation, "missing first response.create message")
		<-readDone
	}))
	defer srv.Close()

	dialer := NewDefaultWSClientDialer()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	conn, _, _, err := dialer.Dial(dialCtx, wsURL, nil, "", nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	capable, ok := conn.(WSIdlePingCapable)
	require.True(t, ok)
	require.True(t, capable.SupportsIdlePingWithoutReader())

	pingCtx, cancelPing := context.WithTimeout(context.Background(), 2*time.Second)
	require.NoError(t, conn.Ping(pingCtx))
	cancelPing()

	observer, ok := conn.(WSPeerCloseObserver)
	require.True(t, ok)
	require.Nil(t, observer.PeerCloseErr())

	close(proceedClose)

	readCtx, cancelRead := context.WithTimeout(context.Background(), 2*time.Second)
	msg, err := conn.ReadMessage(readCtx)
	cancelRead()
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"response.created"}`, string(msg))

	require.Eventually(t, func() bool {
		select {
		case <-observer.PeerClosed():
			return true
		default:
			return false
		}
	}, 2*time.Second, 10*time.Millisecond)
	require.Equal(t, coderws.StatusPolicyViolation, coderws.CloseStatus(observer.PeerCloseErr()))

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), time.Second)
	writeErr := conn.WriteJSON(writeCtx, map[string]any{"type": "response.create"})
	cancelWrite()
	require.Error(t, writeErr)
	require.Equal(t, coderws.StatusPolicyViolation, coderws.CloseStatus(writeErr))
}

// TestCoderOpenAIWSClientConn_IdleErrorFrameBeforeClosePublishesPeerClosedImmediately
// sends an unsolicited error frame followed by a 1008 Close while no caller is
// reading from conn. PeerClosed must fire without waiting for ReadMessage, while
// subsequent reads still deliver the buffered error frame ahead of the 1008 close.
func TestCoderOpenAIWSClientConn_IdleErrorFrameBeforeClosePublishesPeerClosedImmediately(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serverConn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = serverConn.CloseNow() }()

		writeCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		_ = serverConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"error","error":{"message":"idle timeout"}}`))
		cancel()
		_ = serverConn.Close(coderws.StatusPolicyViolation, "missing first response.create message")
	}))
	defer srv.Close()

	dialer := NewDefaultWSClientDialer()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	conn, _, _, err := dialer.Dial(dialCtx, wsURL, nil, "", nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	observer, ok := conn.(WSPeerCloseObserver)
	require.True(t, ok)

	// PeerClosed must fire while the connection sits idle with no ReadMessage caller.
	require.Eventually(t, func() bool {
		select {
		case <-observer.PeerClosed():
			return true
		default:
			return false
		}
	}, 2*time.Second, 10*time.Millisecond)
	require.Equal(t, coderws.StatusPolicyViolation, coderws.CloseStatus(observer.PeerCloseErr()))

	readCtx, cancelRead := context.WithTimeout(context.Background(), time.Second)
	defer cancelRead()
	msg, err := conn.ReadMessage(readCtx)
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"error","error":{"message":"idle timeout"}}`, string(msg))

	_, closeErr := conn.ReadMessage(readCtx)
	require.Error(t, closeErr)
	require.Equal(t, coderws.StatusPolicyViolation, coderws.CloseStatus(closeErr))
}
