package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/search/contract"
)

// executor.go selects supplier HTTP clients by proxy URL and dispatches
// searches to Brave or Tavily.
// A request can override the proxy resolved for its search supplier, so HTTP
// clients are cached by the complete selected proxy URL. The empty key selects
// direct transport. Brave and Tavily share these clients within one executor,
// while each supplier adapter supplies its own authentication fields.
//
// Cache lookup, construction, and replacement run under one mutex. A full cache
// is replaced before the next client is constructed; discarded clients can
// still serve exchanges already holding them, and that reset performs no idle
// close. Retirement closes idle connections reachable through the current map,
// and searches finishing after retirement close them again.

// These defaults bound supplier exchanges via the shared httpclient pool.
const (
	defaultMaxResults    = contract.DefaultMaxResults // default requested result count
	searchDataTimeout    = 60 * time.Second           // response-header wait after request writing
	searchRequestTimeout = 63 * time.Second           // whole HTTP request timeout
)

type (
	// SearchRequest is the shared query, result-count, and proxy-override input.
	SearchRequest = contract.SearchRequest
	// SearchResponse is the shared supplier result and submitted query output.
	SearchResponse = contract.SearchResponse
	// SearchResult is the shared link, title, snippet, and optional age value.
	SearchResult = contract.SearchResult
	// Provider is the shared supplier interface implemented by HTTP search
	// adapters.
	Provider = contract.Provider
	// ProviderConfig is the shared supplier credential and resolved proxy
	// configuration.
	ProviderConfig = contract.ProviderConfig
)

// Executor dispatches supplier searches through the shared httpclient pool and
// provides proxy-error classification across Manager calls.
type Executor struct{}

// NewExecutor constructs a stateless search executor backed by httpclient.GetClient.
func NewExecutor() *Executor { return &Executor{} }

// CloseIdle asks the shared HTTP client pool to close idle connections while
// keeping active exchanges intact.
func (m *Executor) CloseIdle() {
	httpclient.CloseSharedIdleConnections()
}

// Search executes one supplier with the request's selected proxy and normalizes
// its response. Nonempty req.ProxyURL overrides cfg.ProxyURL, invalid proxy
// setup returns an error, and unknown cfg.Type values are rejected.
func (m *Executor) Search(ctx context.Context, cfg ProviderConfig, req SearchRequest) (*SearchResponse, error) {
	proxyURL := strings.TrimSpace(cfg.ProxyURL)
	// Honor the request-level provider proxy across every supplier attempt;
	// Manager uses this shared choice to decide whether supplier failover is
	// useful.
	if trimmed := strings.TrimSpace(req.ProxyURL); trimmed != "" {
		proxyURL = trimmed
	}
	client, err := getSearchHTTPClient(proxyURL)
	if err != nil {
		return nil, fmt.Errorf("websearch: %w", err)
	}
	provider, err := m.buildProvider(cfg, client)
	if err != nil {
		return nil, fmt.Errorf("websearch: %w", err)
	}
	return provider.Search(ctx, req)
}

// getSearchHTTPClient obtains a pooled client for proxyURL with the search
// timeout settings. Proxy setup failures return a message without echoing raw
// proxy credentials.
func getSearchHTTPClient(proxyURL string) (*http.Client, error) {
	client, err := httpclient.GetClient(httpclient.Options{
		ProxyURL:              proxyURL,
		Timeout:               searchRequestTimeout,
		ResponseHeaderTimeout: searchDataTimeout,
	})
	if err != nil {
		if strings.TrimSpace(proxyURL) != "" {
			return nil, fmt.Errorf("invalid proxy URL: %w", err)
		}
		return nil, err
	}
	return client, nil
}

// buildProvider constructs the adapter selected by cfg.Type using the supplied
// client, rejecting unknown types instead of silently falling back to Brave.
func (m *Executor) buildProvider(cfg ProviderConfig, client *http.Client) (Provider, error) {
	switch cfg.Type {
	case braveProviderName:
		return NewBraveProvider(cfg.APIKey, client), nil
	case tavilyProviderName:
		return NewTavilyProvider(cfg.APIKey, client), nil
	default:
		return nil, fmt.Errorf("unknown provider type %q", cfg.Type)
	}
}

// isProxyError reports whether err represents a proxy-layer connectivity,
// authentication, or configuration failure. Ordinary upstream timeouts, TLS
// errors, DNS errors, and cancellation return false so failover can continue.
func isProxyError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "proxyconnect") ||
		strings.Contains(msg, "proxy authentication required") ||
		strings.Contains(msg, "error connecting to proxy") ||
		strings.Contains(msg, "connecting to proxy") ||
		strings.Contains(msg, "socks connect") ||
		strings.Contains(msg, "socks5") ||
		strings.Contains(msg, "invalid proxy url") ||
		strings.Contains(msg, "unsupported proxy scheme") ||
		strings.Contains(msg, "configure proxy") ||
		strings.Contains(msg, "proxy:")
}

// IsProxyError applies the connectivity heuristic used by Manager after failed
// searches. Nil returns false, and classified direct-connection failures follow
// the same proxy-handling branches when proxy configuration is present.
func (m *Executor) IsProxyError(err error) bool { return isProxyError(err) }
