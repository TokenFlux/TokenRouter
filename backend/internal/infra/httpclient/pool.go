package httpclient

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/imroc/req/v3"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/proxy"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	servertiming "github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/ipmatch"
)

// pool.go constructs and caches HTTP clients with optional host validation and
// request timing.
// Shared HTTP clients are cached in a bounded, idle-expiring map keyed by a
// SHA-256 digest of the trimmed proxy URL (so plaintext proxy credentials do
// not remain in cache keys) plus the supplied timing and connection settings.
// Callers keep the published client immutable. Optional host validation checks
// DNS before sending a request and caches successful host checks for thirty
// seconds; that lookup does not pin the address later selected by the transport
// or proxy.
//
// The validation cache is independent of connection reuse. Concurrent misses
// can validate the same host more than once, and lazy deletion removes
// expired or unusable entries on a later read. All clients are wrapped for
// request-context dependency timing before publication. Eviction and
// CloseSharedIdleConnections forward CloseIdleConnections through both the
// timing and host-validation wrappers to the underlying transport.

// Shared-client defaults bound retained idle connections, direct network/TLS
// phase durations, and the short lifetime of successful DNS host validation.
const (
	defaultMaxIdleConns           = 100              // Maximum idle connections across hosts
	defaultMaxIdleConnsPerHost    = 10               // Maximum idle connections per host
	defaultIdleConnTimeout        = 90 * time.Second // Idle connection lifetime for this shared transport
	defaultDialTimeout            = 5 * time.Second  // TCP dial timeout for the default transport dialer
	defaultTLSHandshakeTimeout    = 5 * time.Second  // TLS handshake timeout
	validatedHostTTL              = 30 * time.Second // Lifetime of cached DNS validation results
	defaultSharedClientMaxEntries = 256              // Maximum cached shared HTTP clients
	defaultSharedClientIdleTTL    = 10 * time.Minute // Idle lifetime before a shared client entry expires
)

var (
	// sharedClients caches constructed HTTP clients in a bounded idle-expiring
	// pool so requests with matching supplied options share one transport without
	// retaining unbounded proxy configurations or credentials in map keys.
	sharedClients = newSharedClientCache(defaultSharedClientMaxEntries, defaultSharedClientIdleTTL)

	// validateResolvedIP uses production DNS checks; serial tests replace it
	// while no concurrent request may read this package-level function value.
	validateResolvedIP = ValidateResolvedIP
)

// Options configures shared HTTP client construction and host-validation behavior.
type Options struct {
	ProxyURL              string        // HTTP, HTTPS, SOCKS5, or SOCKS5H proxy URL
	Timeout               time.Duration // Overall request timeout
	ResponseHeaderTimeout time.Duration // Timeout waiting for response headers
	TLSHandshakeTimeout   time.Duration // TLS handshake timeout; default 5s when nonpositive
	// HTTP1Only disables HTTP/2 negotiation (ForceAttemptHTTP2=false and empty
	// non-nil TLSNextProto) and strips HTTP/2 from TLSProfile so WebSocket
	// Upgrade handshakes stay on HTTP/1.1.
	HTTP1Only bool
	// DisableCompression disables net/http's automatic Accept-Encoding: gzip
	// header injection when callers must preserve wire headers verbatim.
	DisableCompression bool
	// TLSProfile configures an optional TLS fingerprint dialer. When HTTP1Only
	// is true, HTTP/2 ALPN entries are stripped before keying and dialing.
	TLSProfile *tlsfingerprint.Profile
	// InsecureSkipVerify requests disabled certificate verification and is
	// rejected by buildTransport. Callers install trusted certificates while
	// keeping upstream verification enabled.
	InsecureSkipVerify bool // Rejected when true; TLS certificate verification is required
	// ValidateResolvedIP enables a separate pre-request DNS check when
	// AllowPrivateHosts is false. Successful checks are cached by host and do
	// not pin actual dialing.
	ValidateResolvedIP bool // Check resolved addresses for nonpublic IPs before requests
	// AllowPrivateHosts suppresses this transport's DNS validation when true.
	// Target-format, literal-address, and allowlist policy remain with the
	// egress caller before transport execution.
	AllowPrivateHosts bool // Bypass resolved-IP validation when private hosts are allowed

	// MaxIdleConns and MaxIdleConnsPerHost select shared transport defaults when
	// nonpositive; MaxConnsPerHost passes through to net/http, where zero is unlimited
	// and negative values also select that library behavior.
	MaxIdleConns        int // Maximum total idle connections; default 100
	MaxIdleConnsPerHost int // Maximum idle connections per host; default 10
	MaxConnsPerHost     int // Maximum connections per host; zero means unlimited
}

// sharedClientCache stores constructed shared HTTP clients with a capacity cap
// and idle TTL, closing idle connections on evicted clients outside its lock.
type sharedClientCache struct {
	mu         sync.RWMutex
	entries    map[string]*sharedClientEntry
	maxEntries int
	idleTTL    time.Duration
	now        func() time.Time
	build      func(Options) (*http.Client, error)
}

// sharedClientEntry pairs one cached HTTP client with its last-access timestamp.
type sharedClientEntry struct {
	client   *http.Client // cached HTTP client
	lastUsed int64        // last access Unix nanoseconds
}

// validatedTransport caches successful host checks before delegating outbound HTTP requests.
type validatedTransport struct {
	// base supplies request execution and response cleanup after the separate
	// validation lookup; its actual dial or proxy can resolve the host again.
	base           http.RoundTripper
	validatedHosts sync.Map // host to successful-check expiry time
	// now samples validation-cache time before DNS checks; production uses time.Now
	// and serial tests inject a clock before issuing requests through this wrapper.
	now func() time.Time
}

// GetClient returns a cached HTTP client keyed by supplied options (with any
// proxy URL hashed via SHA-256). Callers keep the client and its shared
// transport configuration immutable; construction errors such as invalid proxy
// input or disabled certificate verification must be handled before sending
// requests. Expired or least-recently-used entries are evicted when the cache
// grows and their idle connections are closed.
func GetClient(opts Options) (*http.Client, error) {
	client, _, err := sharedClients.get(opts)
	return client, err
}

// GetClientWithHit behaves like GetClient and additionally reports whether the
// returned client was served from an existing cache entry.
func GetClientWithHit(opts Options) (*http.Client, bool, error) {
	return sharedClients.get(opts)
}

// buildClient constructs the transport, optionally adding DNS host validation
// when enabled and private hosts are disallowed. It then wraps
// request-context timing and sets the supplied overall timeout; callers
// retain client and response-body cleanup responsibility.
func buildClient(opts Options) (*http.Client, error) {
	transport, err := buildTransport(opts)
	if err != nil {
		return nil, err
	}

	var rt http.RoundTripper = transport
	if opts.ValidateResolvedIP && !opts.AllowPrivateHosts {
		rt = newValidatedTransport(transport)
	}
	rt = servertiming.WrapRoundTripper(rt)
	return &http.Client{
		Transport: rt,
		Timeout:   opts.Timeout,
	}, nil
}

// buildTransport creates a certificate-verifying HTTP transport and
// configures its selected proxy. Nonpositive idle limits use defaults, while
// connection and header settings pass through. InsecureSkipVerify is
// rejected; direct routing retains the five-second network and TLS phase
// limits.
func buildTransport(opts Options) (*http.Transport, error) {
	// Use defaults for nonpositive idle connection limits.
	maxIdleConns := opts.MaxIdleConns
	if maxIdleConns <= 0 {
		maxIdleConns = defaultMaxIdleConns
	}
	maxIdleConnsPerHost := opts.MaxIdleConnsPerHost
	if maxIdleConnsPerHost <= 0 {
		maxIdleConnsPerHost = defaultMaxIdleConnsPerHost
	}

	tlsHandshakeTimeout := opts.TLSHandshakeTimeout
	if tlsHandshakeTimeout <= 0 {
		tlsHandshakeTimeout = defaultTLSHandshakeTimeout
	}

	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout: defaultDialTimeout,
		}).DialContext,
		TLSHandshakeTimeout:   tlsHandshakeTimeout,
		MaxIdleConns:          maxIdleConns,
		MaxIdleConnsPerHost:   maxIdleConnsPerHost,
		MaxConnsPerHost:       opts.MaxConnsPerHost, // Zero means unlimited
		IdleConnTimeout:       defaultIdleConnTimeout,
		ResponseHeaderTimeout: opts.ResponseHeaderTimeout,
		DisableCompression:    opts.DisableCompression,
	}
	if opts.HTTP1Only {
		transport.ForceAttemptHTTP2 = false
		transport.TLSNextProto = make(map[string]func(string, *tls.Conn) http.RoundTripper)
	}

	if opts.InsecureSkipVerify {
		// Certificate verification authenticates the selected upstream. Reject a request
		// to disable it before the transport can be published to shared callers.
		return nil, fmt.Errorf("insecure_skip_verify is not allowed; install a trusted certificate instead")
	}

	_, parsed, err := proxy.Parse(opts.ProxyURL)
	if err != nil {
		return nil, err
	}

	profile := effectiveTLSProfile(opts)
	if profile != nil {
		switch {
		case parsed == nil:
			transport.DialTLSContext = tlsfingerprint.NewDialer(profile, nil).DialTLSContext
		case parsed.Scheme == "socks5" || parsed.Scheme == "socks5h":
			transport.DialTLSContext = tlsfingerprint.NewSOCKS5ProxyDialer(profile, parsed).DialTLSContext
		case parsed.Scheme == "http" || parsed.Scheme == "https":
			transport.DialTLSContext = tlsfingerprint.NewHTTPProxyDialer(profile, parsed).DialTLSContext
		default:
			return nil, fmt.Errorf("unsupported proxy scheme %q for TLS fingerprint", parsed.Scheme)
		}
		return transport, nil
	}
	if parsed == nil {
		return transport, nil
	}

	if err := proxy.ConfigureTransportProxy(transport, parsed); err != nil {
		return nil, err
	}

	return transport, nil
}

// effectiveTLSProfile returns the profile actually used for dialing and keying,
// removing HTTP/2 negotiation when HTTP1Only is set.
func effectiveTLSProfile(opts Options) *tlsfingerprint.Profile {
	if opts.TLSProfile == nil {
		return nil
	}
	if opts.HTTP1Only {
		return tlsfingerprint.HTTP1OnlyProfile(opts.TLSProfile)
	}
	return opts.TLSProfile
}

// buildClientKey encodes a SHA-256 digest of the trimmed proxy URL and every
// construction option into the shared-client identity. Hashing avoids keeping
// plaintext proxy credentials in cache keys. Raw nonpositive limits remain in
// the key even when construction selects equal defaults, so effective
// equivalence does not merge entries.
func buildClientKey(opts Options) string {
	return fmt.Sprintf("%s|%s|%s|%s|%t|%t|%t|%t|%t|%d|%d|%d|%s",
		hashProxyURL(opts.ProxyURL),
		opts.Timeout.String(),
		opts.ResponseHeaderTimeout.String(),
		opts.TLSHandshakeTimeout.String(),
		opts.HTTP1Only,
		opts.DisableCompression,
		opts.InsecureSkipVerify,
		opts.ValidateResolvedIP,
		opts.AllowPrivateHosts,
		opts.MaxIdleConns,
		opts.MaxIdleConnsPerHost,
		opts.MaxConnsPerHost,
		tlsfingerprint.CacheKey(effectiveTLSProfile(opts)),
	)
}

// hashProxyURL returns an empty string for blank proxy input and a lowercase
// hex SHA-256 digest prefixed with "sha256:" otherwise.
func hashProxyURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// newSharedClientCache constructs a bounded idle-expiring client cache using
// wall-clock time and buildClient by default.
func newSharedClientCache(maxEntries int, idleTTL time.Duration) *sharedClientCache {
	return &sharedClientCache{
		entries:    make(map[string]*sharedClientEntry),
		maxEntries: maxEntries,
		idleTTL:    idleTTL,
		now:        time.Now,
		build:      buildClient,
	}
}

func (c *sharedClientCache) currentTime() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *sharedClientCache) buildEntry(opts Options) (*http.Client, error) {
	if c != nil && c.build != nil {
		return c.build(opts)
	}
	return buildClient(opts)
}

func (c *sharedClientCache) get(opts Options) (*http.Client, bool, error) {
	key := buildClientKey(opts)
	now := c.currentTime()
	nowUnix := now.UnixNano()

	c.mu.RLock()
	if entry, ok := c.entries[key]; ok {
		if c.idleTTL <= 0 || atomic.LoadInt64(&entry.lastUsed) > now.Add(-c.idleTTL).UnixNano() {
			atomic.StoreInt64(&entry.lastUsed, nowUnix)
			client := entry.client
			c.mu.RUnlock()
			return client, true, nil
		}
	}
	c.mu.RUnlock()

	var evicted []*http.Client
	c.mu.Lock()
	now = c.currentTime()
	nowUnix = now.UnixNano()
	evicted = c.evictExpiredLocked(now, evicted)
	if entry, ok := c.entries[key]; ok {
		atomic.StoreInt64(&entry.lastUsed, nowUnix)
		client := entry.client
		c.mu.Unlock()
		closeIdleClients(evicted)
		return client, true, nil
	}

	client, err := c.buildEntry(opts)
	if err != nil {
		c.mu.Unlock()
		closeIdleClients(evicted)
		return nil, false, err
	}

	if c.maxEntries > 0 {
		for len(c.entries) >= c.maxEntries {
			evicted = c.evictOldestLocked(evicted)
		}
	}
	c.entries[key] = &sharedClientEntry{
		client:   client,
		lastUsed: nowUnix,
	}
	c.mu.Unlock()
	closeIdleClients(evicted)
	return client, false, nil
}

func (c *sharedClientCache) evictExpiredLocked(now time.Time, evicted []*http.Client) []*http.Client {
	if c.idleTTL <= 0 {
		return evicted
	}
	cutoff := now.Add(-c.idleTTL).UnixNano()
	for key, entry := range c.entries {
		if entry == nil || atomic.LoadInt64(&entry.lastUsed) <= cutoff {
			delete(c.entries, key)
			if entry != nil && entry.client != nil {
				evicted = append(evicted, entry.client)
			}
		}
	}
	return evicted
}

func (c *sharedClientCache) evictOldestLocked(evicted []*http.Client) []*http.Client {
	var (
		oldestKey   string
		oldestEntry *sharedClientEntry
		oldestTime  int64
	)
	for key, entry := range c.entries {
		var lastUsed int64
		if entry != nil {
			lastUsed = atomic.LoadInt64(&entry.lastUsed)
		}
		if oldestKey == "" || lastUsed < oldestTime {
			oldestKey = key
			oldestEntry = entry
			oldestTime = lastUsed
		}
	}
	if oldestKey == "" {
		return evicted
	}
	delete(c.entries, oldestKey)
	if oldestEntry != nil && oldestEntry.client != nil {
		evicted = append(evicted, oldestEntry.client)
	}
	return evicted
}

func (c *sharedClientCache) closeIdle() {
	c.mu.RLock()
	clients := make([]*http.Client, 0, len(c.entries))
	for _, entry := range c.entries {
		if entry != nil && entry.client != nil {
			clients = append(clients, entry.client)
		}
	}
	c.mu.RUnlock()
	closeIdleClients(clients)
}

func closeIdleClients(clients []*http.Client) {
	for _, client := range clients {
		if client != nil {
			client.CloseIdleConnections()
		}
	}
}

// newValidatedTransport wraps base with an empty successful-host validation
// cache and wall clock. Callers provide a usable base before sending
// requests; tests can replace the clock and package validator serially.
func newValidatedTransport(base http.RoundTripper) *validatedTransport {
	return &validatedTransport{
		base: base,
		now:  time.Now,
	}
}

// isValidatedHost reports whether host has a stored expiry strictly after
// now. Nil receivers and misses return false; unusable values and expired
// entries are deleted, allowing a subsequent request to perform validation
// again.
func (t *validatedTransport) isValidatedHost(host string, now time.Time) bool {
	if t == nil {
		return false
	}
	raw, ok := t.validatedHosts.Load(host)
	if !ok {
		return false
	}
	expireAt, ok := raw.(time.Time)
	if !ok {
		// Treat unexpected cache data as absent so the next request can obtain
		// a real DNS validation decision before its base transport sends the request.
		t.validatedHosts.Delete(host)
		return false
	}
	if now.Before(expireAt) {
		return true
	}
	// Expiry removes this remembered validation decision; connection reuse remains
	// independent, and the next request must perform its own host validation lookup.
	t.validatedHosts.Delete(host)
	return false
}

// RoundTrip validates a nonempty request hostname unless its cached check
// remains valid, then delegates to base. The validator uses its own bounded
// background lookup, and success caches from the sampled prelookup time;
// transport dialing resolves separately. Construct a non-nil wrapper before
// requests, and retain the base's body cleanup obligations.
func (t *validatedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req != nil && req.URL != nil {
		host := strings.ToLower(strings.TrimSpace(req.URL.Hostname()))
		if host != "" {
			now := time.Now()
			if t != nil && t.now != nil {
				now = t.now()
			}
			if !t.isValidatedHost(host, now) {
				if err := validateResolvedIP(host); err != nil {
					return nil, err
				}
				// Remember the successful decision from the prelookup clock sample. This
				// cache avoids repeat validation but does not choose the base transport's dialed IP.
				t.validatedHosts.Store(host, now.Add(validatedHostTTL))
			}
		}
	}
	if t == nil || t.base == nil {
		return nil, fmt.Errorf("validated transport base is nil")
	}
	return t.base.RoundTrip(req)
}

// CloseIdleConnections forwards idle-connection cleanup to the wrapped
// transport when it implements CloseIdleConnections. Nil receivers and bases
// without that method are no-ops.
func (t *validatedTransport) CloseIdleConnections() {
	if t == nil {
		return
	}
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// CloseSharedIdleConnections asks cached HTTP and req clients to close idle
// connections while retaining cache entries. Both the timing and host-validation
// wrappers forward CloseIdleConnections to the underlying transport. Active
// response bodies remain caller-owned.
func CloseSharedIdleConnections() {
	sharedClients.closeIdle()
	sharedReqClients.Range(func(_, value any) bool {
		if client, ok := value.(*req.Client); ok {
			client.GetClient().CloseIdleConnections()
		}
		return true
	})
}

// ValidateResolvedIP resolves host with a five-second background budget and
// rejects lookup errors or any nonpublic address. Validation is separate from
// later transport or proxy DNS lookup, so callers cannot rely on it to pin
// the subsequently dialed address.
func ValidateResolvedIP(host string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("dns resolution failed: %w", err)
	}

	for _, ip := range ips {
		if ipmatch.IsNonPublic(ip) {
			return fmt.Errorf("resolved ip %s is not allowed", ip.String())
		}
	}
	return nil
}
