package openai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"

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

// TestCoderOpenAIWSClientDialer_ProxyClientCacheCapacity creates more proxy
// clients than the configured entry budget. It reads cache size under its mutex
// and checks capacity enforcement leaves at most the allowed number.
func TestCoderOpenAIWSClientDialer_ProxyClientCacheCapacity(t *testing.T) {
	dialer := NewDefaultWSClientDialer()
	impl, ok := dialer.(*CoderWSClientDialer)
	require.True(t, ok)

	total := openAIWSProxyClientCacheMaxEntries + 32
	for i := range total {
		_, err := impl.ProxyHTTPClient(fmt.Sprintf("http://127.0.0.1:%d", 20000+i), nil)
		require.NoError(t, err)
	}

	impl.proxyMu.Lock()
	cacheSize := len(impl.proxyClients)
	impl.proxyMu.Unlock()

	require.LessOrEqual(t, cacheSize, openAIWSProxyClientCacheMaxEntries, "代理客户端缓存应受容量上限约束")
}

// TestCoderOpenAIWSClientDialer_ProxyClientCacheIdleTTL ages a cached entry
// past idle TTL, then performs a different-key lookup. The cache miss must
// trigger cleanup and remove the aged entry.
func TestCoderOpenAIWSClientDialer_ProxyClientCacheIdleTTL(t *testing.T) {
	dialer := NewDefaultWSClientDialer()
	impl, ok := dialer.(*CoderWSClientDialer)
	require.True(t, ok)

	oldProxy := "http://127.0.0.1:28080"
	_, err := impl.ProxyHTTPClient(oldProxy, nil)
	require.NoError(t, err)
	oldCacheKey := oldProxy + "|tls:none"

	impl.proxyMu.Lock()
	oldEntry := impl.proxyClients[oldCacheKey]
	require.NotNil(t, oldEntry)
	oldEntry.lastUsedUnixNano = time.Now().Add(-openAIWSProxyClientCacheIdleTTL - time.Minute).UnixNano()
	impl.proxyMu.Unlock()

	// Look up another key to trigger the miss cleanup path; a hit only updates
	// its own timestamp and would not sweep this deliberately aged cached client.
	_, err = impl.ProxyHTTPClient("http://127.0.0.1:28081", nil)
	require.NoError(t, err)

	impl.proxyMu.Lock()
	_, exists := impl.proxyClients[oldCacheKey]
	impl.proxyMu.Unlock()

	require.False(t, exists, "超过空闲 TTL 的代理客户端应被回收")
}

// TestCoderOpenAIWSClientDialer_ProxyTransportTLSHandshakeTimeout obtains a
// proxy handshake client and inspects its concrete transport. It checks the
// ten-second TLS handshake timeout configured for Upgrade transport.
func TestCoderOpenAIWSClientDialer_ProxyTransportTLSHandshakeTimeout(t *testing.T) {
	dialer := NewDefaultWSClientDialer()
	impl, ok := dialer.(*CoderWSClientDialer)
	require.True(t, ok)

	client, err := impl.ProxyHTTPClient("http://127.0.0.1:38080", nil)
	require.NoError(t, err)
	require.NotNil(t, client)

	transport, ok := client.Transport.(*http.Transport)
	require.True(t, ok)
	require.NotNil(t, transport)
	require.Equal(t, 10*time.Second, transport.TLSHandshakeTimeout)
}

// TestBuildOpenAIWSHTTPTransport_TLSProfileForcesHTTP1 builds transports for
// profiles with and without advertised HTTP/2. It checks automatic HTTP/2 stays
// disabled and the effective WS profile removes HTTP/2 support.
func TestBuildOpenAIWSHTTPTransport_TLSProfileForcesHTTP1(t *testing.T) {
	t.Run("without h2", func(t *testing.T) {
		transport, err := buildOpenAIWSHTTPTransport("", nil, &tlsfingerprint.Profile{Name: "h1"})
		require.NoError(t, err)
		require.False(t, transport.ForceAttemptHTTP2)
		require.NotNil(t, transport.TLSNextProto)
	})

	t.Run("with h2", func(t *testing.T) {
		profile := &tlsfingerprint.Profile{
			Name:          "h2",
			ALPNProtocols: []string{"h2", "http/1.1"},
		}
		transport, err := buildOpenAIWSHTTPTransport("", nil, profile)
		require.NoError(t, err)
		require.False(t, transport.ForceAttemptHTTP2)
		require.NotNil(t, transport.TLSNextProto)
		require.False(t, tlsfingerprint.SupportsHTTP2(tlsfingerprint.HTTP1OnlyProfile(profile)))
	})
}

// TestCoderOpenAIWSClientDialer_ProxyHTTPClientCacheUsesHTTP1TLSProfile starts
// with a profile advertising HTTP/2. It checks cache insertion uses the
// HTTP/1-only profile key and rejects reuse under the unmodified profile key.
func TestCoderOpenAIWSClientDialer_ProxyHTTPClientCacheUsesHTTP1TLSProfile(t *testing.T) {
	dialer := NewDefaultWSClientDialer()
	impl, ok := dialer.(*CoderWSClientDialer)
	require.True(t, ok)

	profile := &tlsfingerprint.Profile{Name: "h2", ALPNProtocols: []string{"h2", "http/1.1"}}
	client, err := impl.ProxyHTTPClient("http://127.0.0.1:48080", profile)
	require.NoError(t, err)
	require.NotNil(t, client)

	wsProfileKey := tlsfingerprint.CacheKey(tlsfingerprint.HTTP1OnlyProfile(profile))
	rawProfileKey := tlsfingerprint.CacheKey(profile)
	require.NotEqual(t, rawProfileKey, wsProfileKey)

	impl.proxyMu.Lock()
	_, hasWSKey := impl.proxyClients["http://127.0.0.1:48080|tls:"+wsProfileKey]
	_, hasRawKey := impl.proxyClients["http://127.0.0.1:48080|tls:"+rawProfileKey]
	impl.proxyMu.Unlock()

	require.True(t, hasWSKey, "WS 缓存键应使用剥离 h2 后的 TLS 模板")
	require.False(t, hasRawKey, "WS 缓存键不应使用仍声明 h2 的 TLS 模板")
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
