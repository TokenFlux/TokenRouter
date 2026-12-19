package provider

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/moderation/contract"
)

// media.go retrieves moderation image snapshots under per-image and batch
// limits.
// Retained review images can come from inline data or untrusted HTTP locations,
// and failed retrievals still need their reference and input position. When a
// proxy resolver is supplied, remote downloads route exclusively through the
// shared httpclient.GetClient pool for that proxy and fail closed if proxy
// resolution or client construction fails, never falling back to direct egress.
// Direct downloads reject localhost and nonpublic IPv4/IPv6 ranges and pin
// DNS-resolved addresses at dial time.
//
// A batch copies entries and gives up to four workers one shared deadline. Each
// worker owns one entry, and atomic byte reservations decide which completed
// images fit the record budget. Cancellation stops dispatch and joins accepted
// work before exposing the result. The initial entry copy still shares caller
// pointers and existing content slices until individual results replace them.

// Snapshot limits bound individual image reads, completed content retained per
// record, worker concurrency, and HTTP or batch waiting budgets.
const (
	maxContentModerationSnapshotBytes      = 20 * 1024 * 1024
	maxContentModerationSnapshotTotalBytes = 256 * 1024 * 1024
	contentModerationSnapshotTimeout       = 15 * time.Second
	contentModerationSnapshotTotalTimeout  = 15 * time.Second
	contentModerationSnapshotConcurrency   = 4
	contentModerationSnapshotMaxRedirects  = 5
)

var (
	// directSnapshotTransportOnce initializes the shared direct-snapshot
	// RoundTripper that disables environment proxies and pins validated public
	// IP addresses at dial time.
	directSnapshotTransportOnce sync.Once
	directSnapshotTransport     http.RoundTripper

	// nonPublicSnapshotPrefixes lists IANA-reserved IPv4 and IPv6 blocks rejected
	// by snapshot fetches in addition to netip.Addr predicates. IPv4-mapped IPv6
	// addresses are unmapped before matching, so ::ffff:100.64.0.1 and similar
	// forms are rejected here. Wave 2 will converge this list into pkg/ipmatch.
	nonPublicSnapshotPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),       // "This network" (RFC 1122)
		netip.MustParsePrefix("10.0.0.0/8"),      // Private-use (RFC 1918)
		netip.MustParsePrefix("100.64.0.0/10"),   // Shared address space / CGNAT (RFC 6598)
		netip.MustParsePrefix("127.0.0.0/8"),     // Loopback (RFC 1122)
		netip.MustParsePrefix("169.254.0.0/16"),  // Link-local (RFC 3927)
		netip.MustParsePrefix("172.16.0.0/12"),   // Private-use (RFC 1918)
		netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments (RFC 6890)
		netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1 (RFC 5737)
		netip.MustParsePrefix("192.88.99.0/24"),  // Deprecated 6to4 relay anycast (RFC 7526)
		netip.MustParsePrefix("192.168.0.0/16"),  // Private-use (RFC 1918)
		netip.MustParsePrefix("198.18.0.0/15"),   // Benchmarking (RFC 2544)
		netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2 (RFC 5737)
		netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3 (RFC 5737)
		netip.MustParsePrefix("224.0.0.0/4"),     // Multicast (RFC 5771)
		netip.MustParsePrefix("240.0.0.0/4"),     // Reserved and broadcast (RFC 1112)
		netip.MustParsePrefix("::/96"),           // Unspecified, loopback, deprecated IPv4-compatible
		netip.MustParsePrefix("64:ff9b::/96"),    // NAT64 well-known prefix (RFC 6052)
		netip.MustParsePrefix("64:ff9b:1::/48"),  // NAT64 local-use prefix (RFC 8215)
		netip.MustParsePrefix("100::/64"),        // Discard-only (RFC 6666)
		netip.MustParsePrefix("2001::/32"),       // Teredo tunneling (RFC 4380)
		netip.MustParsePrefix("2001:2::/48"),     // Benchmarking (RFC 5180)
		netip.MustParsePrefix("2001:db8::/32"),   // Documentation (RFC 3849)
		netip.MustParsePrefix("2002::/16"),       // 6to4 (RFC 3056)
		netip.MustParsePrefix("fc00::/7"),        // Unique-local (RFC 4193)
		netip.MustParsePrefix("fe80::/10"),       // Link-local unicast (RFC 4291)
		netip.MustParsePrefix("fec0::/10"),       // Deprecated site-local (RFC 3879)
		netip.MustParsePrefix("ff00::/8"),        // Multicast (RFC 4291)
	}
)

// SnapshotMedia fetches images into copied slice entries and returns those
// entries in input order. Supply a nonnil context and keep input pointers and
// byte slices stable until it returns: the initial copy retains those
// references, while completed fetches replace Content. Errors mark an entry and
// clear its content, leaving other supplied metadata as it was.
//
// Up to four workers share one batch deadline and reserve completed bytes
// against a 256 MiB total with CAS. Reservation order determines which images
// fit that budget. Cancellation marks undispatched entries and reaches HTTP
// fetches; inline decoding already underway completes locally, and the function
// joins all workers before returning.
func SnapshotMedia(ctx context.Context, media []contract.ContentModerationMedia) []contract.ContentModerationMedia {
	return SnapshotMediaWithProxy(ctx, media, nil)
}

// SnapshotMediaWithProxy fetches images into copied slice entries using
// resolveProxy for remote HTTP(S) URLs when nonnil. Proxy resolution runs once
// per batch containing at least one remote URL; an error marks every remote
// entry failed without falling back to direct egress, while inline data
// references continue decoding locally.
func SnapshotMediaWithProxy(ctx context.Context, media []contract.ContentModerationMedia, resolveProxy func() (string, error)) []contract.ContentModerationMedia {
	out := append([]contract.ContentModerationMedia(nil), media...)
	if len(out) == 0 {
		return out
	}
	var proxyURL string
	var proxyErr error
	if resolveProxy != nil && ctx.Err() == nil && hasRemoteContentModerationMedia(out) {
		proxyURL, proxyErr = resolveProxy()
		if proxyErr == nil {
			proxyURL = strings.TrimSpace(proxyURL)
		}
	}
	// Give all workers the same batch context so later images use the remaining
	// time budget while each individual HTTP fetch also applies its own limit.
	snapshotCtx, cancel := context.WithTimeout(ctx, contentModerationSnapshotTotalTimeout)
	// Cancel releases timeout resources after this operation has finished; child
	// fetches inherit whichever caller or operation deadline expires first.
	defer cancel()
	jobs := make(chan int)
	var wg sync.WaitGroup
	var retainedBytes atomic.Int64
	workerCount := min(contentModerationSnapshotConcurrency, len(out))
	// Assign each index to one worker; writes stay within that entry, while the
	// shared CAS budget arbitrates which concurrently completed image bytes are retained.
	for range workerCount {
		wg.Go(func() {
			for index := range jobs {
				data, mimeType, err := fetchContentModerationImageWithProxy(snapshotCtx, out[index].OriginalRef, proxyURL, proxyErr)
				// Failed fetches retain the reference and position for review, but clear
				// binary content so an error entry cannot be served as a ready snapshot.
				if err != nil {
					out[index].SnapshotStatus = "error"
					out[index].SnapshotError = err.Error()
					out[index].Content = nil
					continue
				}
				// Reserve after fetching because the decoded size is now known. A failed
				// reservation keeps these bytes out of the returned retained-content entries.
				if !reserveContentModerationSnapshotBytes(&retainedBytes, int64(len(data))) {
					out[index].SnapshotStatus = "error"
					out[index].SnapshotError = "image snapshots for this record exceed the 256 MB limit"
					out[index].Content = nil
					continue
				}
				digest := sha256.Sum256(data)
				out[index].MIMEType = mimeType
				out[index].SHA256 = hex.EncodeToString(digest[:])
				out[index].ByteSize = int64(len(data))
				out[index].SnapshotStatus = "ready"
				out[index].SnapshotError = ""
				out[index].Content = data
			}
		})
	}
	// Stop undispatched indexes on cancellation; already handed-off indexes finish
	// through their workers before the result slice can be returned to its caller.
	enqueueStopped := false
	for index := range out {
		if err := snapshotCtx.Err(); err != nil {
			for pending := index; pending < len(out); pending++ {
				out[pending].SnapshotStatus = "error"
				out[pending].SnapshotError = err.Error()
				out[pending].Content = nil
			}
			break
		}
		select {
		case jobs <- index:
		case <-snapshotCtx.Done():
			for pending := index; pending < len(out); pending++ {
				out[pending].SnapshotStatus = "error"
				out[pending].SnapshotError = snapshotCtx.Err().Error()
				out[pending].Content = nil
			}
			enqueueStopped = true
		}
		if enqueueStopped {
			break
		}
	}
	// Closing jobs lets workers finish their assigned fetches, and joining them
	// prevents callers from reading entries while a snapshot worker still mutates them.
	close(jobs)
	wg.Wait()
	return out
}

// reserveContentModerationSnapshotBytes claims size bytes from the shared
// retained-content budget and reports whether the claim fits. Nil counters,
// negative sizes, or a claim larger than the total are rejected; zero is
// accepted for a usable counter.
//
// Concurrent fetches can observe the same remaining budget, so a failed CAS
// retries against the new total before making a decision. A successful claim
// stays counted for the batch, and the caller retains its image bytes only
// after that claim succeeds.
func reserveContentModerationSnapshotBytes(retained *atomic.Int64, size int64) bool {
	if retained == nil || size < 0 || size > maxContentModerationSnapshotTotalBytes {
		return false
	}
	for {
		current := retained.Load()
		if current > maxContentModerationSnapshotTotalBytes-size {
			return false
		}
		// Another image may consume budget after this read; retry a lost CAS so
		// both workers cannot retain bytes against the same observed remaining capacity.
		if retained.CompareAndSwap(current, current+size) {
			return true
		}
	}
}

// hasRemoteContentModerationMedia reports whether at least one entry references
// a non-data location requiring network egress.
func hasRemoteContentModerationMedia(media []contract.ContentModerationMedia) bool {
	for i := range media {
		if !strings.HasPrefix(strings.TrimSpace(media[i].OriginalRef), "data:") {
			return true
		}
	}
	return false
}

// fetchContentModerationImage returns bytes and a normalized image MIME label
// for a trimmed reference using direct egress with public-IP DNS pinning.
func fetchContentModerationImage(ctx context.Context, reference string) ([]byte, string, error) {
	return fetchContentModerationImageWithProxy(ctx, reference, "", nil)
}

// fetchContentModerationImageWithProxy returns bytes and a normalized image
// MIME label for a trimmed reference. Inline data URLs decode locally. When
// proxyErr is nonnil, remote references fail closed without dialing directly.
// When proxyURL is nonempty, remote references route through the shared
// httpclient.GetClient pool for that proxy.
func fetchContentModerationImageWithProxy(ctx context.Context, reference, proxyURL string, proxyErr error) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	reference = strings.TrimSpace(reference)
	if strings.HasPrefix(reference, "data:") {
		return decodeContentModerationDataImage(reference)
	}
	if proxyErr != nil {
		return nil, "", fmt.Errorf("resolve moderation snapshot proxy: %w", proxyErr)
	}
	parsed, err := url.Parse(reference)
	if err != nil {
		return nil, "", fmt.Errorf("invalid image reference: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, "", errors.New("only HTTP(S) or data image references are supported")
	}
	var client *http.Client
	if proxyURL != "" {
		if err := validateContentModerationProxiedURL(parsed); err != nil {
			return nil, "", err
		}
		client, err = getContentModerationProxiedSnapshotClient(proxyURL)
		if err != nil {
			return nil, "", fmt.Errorf("build moderation snapshot proxy client: %w", err)
		}
	} else {
		if err := validateContentModerationRemoteURL(ctx, parsed); err != nil {
			return nil, "", err
		}
		client = newContentModerationSnapshotClient()
	}
	requestCtx, cancel := context.WithTimeout(ctx, contentModerationSnapshotTimeout)
	// Cancel releases the fetch deadline timer after validation or reading returns,
	// keeping timeout resources bounded across repeated snapshot image downloads.
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("failed to download image: %w", err)
	}
	// Close the received body after header checks and bounded reading. Its close
	// error is suppressed because the fetch reports the earlier validation or read result.
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("image download returned HTTP %d", resp.StatusCode)
	}
	// Reject a declared oversized response before reading, then enforce the same
	// cap while reading because missing or incorrect length headers cannot bound allocation.
	if resp.ContentLength > maxContentModerationSnapshotBytes {
		return nil, "", errors.New("image exceeds the 20 MB limit")
	}
	mimeType, err := normalizeContentModerationImageMIME(resp.Header.Get("Content-Type"))
	if err != nil {
		return nil, "", err
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxContentModerationSnapshotBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("failed to read image: %w", err)
	}
	if len(data) > maxContentModerationSnapshotBytes {
		return nil, "", errors.New("image exceeds the 20 MB limit")
	}
	if err := validateContentModerationImageBytes(data, mimeType); err != nil {
		return nil, "", err
	}
	return data, mimeType, nil
}

// decodeContentModerationDataImage decodes a data reference already identified
// by the caller. A final case-insensitive base64 marker selects standard base64
// decoding; other payloads use path unescaping. Decoded content is capped at
// twenty MiB and checked for image-like bytes, while malformed payloads return
// an error.
func decodeContentModerationDataImage(reference string) ([]byte, string, error) {
	header, payload, ok := strings.Cut(strings.TrimPrefix(reference, "data:"), ",")
	if !ok {
		return nil, "", errors.New("data image has no content")
	}
	parts := strings.Split(header, ";")
	mimeType, err := normalizeContentModerationImageMIME(parts[0])
	if err != nil {
		return nil, "", err
	}
	var data []byte
	if len(parts) > 1 && strings.EqualFold(parts[len(parts)-1], "base64") {
		// Decode through a bounded reader so an untrusted base64 payload cannot
		// allocate its complete decoded size before the twenty-MiB check is applied.
		decoder := base64.NewDecoder(base64.StdEncoding, strings.NewReader(payload))
		data, err = io.ReadAll(io.LimitReader(decoder, maxContentModerationSnapshotBytes+1))
	} else {
		// Estimate unescaped bytes before allocating the decoded string; the later
		// PathUnescape call remains responsible for rejecting malformed percent sequences.
		if escapedContentModerationDataLength(payload) > maxContentModerationSnapshotBytes {
			return nil, "", errors.New("image exceeds the 20 MB limit")
		}
		var decoded string
		decoded, err = url.PathUnescape(payload)
		data = []byte(decoded)
	}
	if err != nil {
		return nil, "", fmt.Errorf("failed to decode data image: %w", err)
	}
	if len(data) > maxContentModerationSnapshotBytes {
		return nil, "", errors.New("image exceeds the 20 MB limit")
	}
	if err := validateContentModerationImageBytes(data, mimeType); err != nil {
		return nil, "", err
	}
	return data, mimeType, nil
}

// escapedContentModerationDataLength estimates bytes after path unescaping to
// bound allocation before decoding. Each percent sign with two following bytes
// counts as one even when those bytes are invalid escapes; PathUnescape
// subsequently rejects invalid sequences.
func escapedContentModerationDataLength(payload string) int {
	length := 0
	for index := 0; index < len(payload); {
		length++
		if payload[index] == '%' && index+2 < len(payload) {
			index += 3
		} else {
			index++
		}
	}
	return length
}

// normalizeContentModerationImageMIME parses and lowercases a supplied media
// type, discarding parameters. Any image/ subtype is accepted; malformed values
// and other media families return errors before the image body is retained.
func normalizeContentModerationImageMIME(value string) (string, error) {
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(value))
	if err != nil {
		return "", fmt.Errorf("invalid image MIME type: %w", err)
	}
	mediaType = strings.ToLower(mediaType)
	if !strings.HasPrefix(mediaType, "image/") {
		return "", errors.New("remote content is not image/*")
	}
	return mediaType, nil
}

// validateContentModerationImageBytes accepts nonempty content sniffed as any
// image subtype. A declared SVG also accepts an SVG or XML marker within the
// first 512 bytes; this check does not decode the full image or require
// equality between declared and detected subtypes.
func validateContentModerationImageBytes(data []byte, declaredMIME string) error {
	if len(data) == 0 {
		return errors.New("image content is empty")
	}
	detected := strings.ToLower(http.DetectContentType(data))
	if strings.HasPrefix(detected, "image/") {
		return nil
	}
	// SVG can be detected as text or XML by the standard sniffer; accept its
	// declared subtype when the short prefix contains an SVG or XML marker.
	if declaredMIME == "image/svg+xml" && (strings.Contains(string(data[:min(len(data), 512)]), "<svg") || strings.Contains(string(data[:min(len(data), 512)]), "<?xml")) {
		return nil
	}
	return errors.New("image content does not match its MIME type")
}

// getContentModerationProxiedSnapshotClient clones a cached shared client from
// httpclient.GetClient so callers can attach request-scoped redirect validation
// without mutating the pooled client or its transport.
func getContentModerationProxiedSnapshotClient(proxyURL string) (*http.Client, error) {
	baseClient, err := httpclient.GetClient(httpclient.Options{
		ProxyURL: proxyURL,
		Timeout:  contentModerationSnapshotTimeout,
	})
	if err != nil {
		return nil, err
	}
	cloned := *baseClient
	cloned.Timeout = contentModerationSnapshotTimeout
	cloned.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= contentModerationSnapshotMaxRedirects {
			return errors.New("too many image redirects")
		}
		return validateContentModerationProxiedURL(req.URL)
	}
	return &cloned, nil
}

// sharedDirectSnapshotTransport returns the singleton direct transport with
// environment proxies disabled and DNS-pinned public IP dialing.
func sharedDirectSnapshotTransport() http.RoundTripper {
	directSnapshotTransportOnce.Do(func() {
		dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
		transport := &http.Transport{
			// Ignore environment proxies on direct fetches because an unchecked proxy
			// resolves hostnames independently. Configured cfg.ProxyID traffic uses
			// getContentModerationProxiedSnapshotClient instead.
			Proxy:               nil,
			TLSHandshakeTimeout: 5 * time.Second,
			MaxIdleConns:        100,
			MaxIdleConnsPerHost: 10,
			IdleConnTimeout:     90 * time.Second,
			DialContext: func(ctx context.Context, network string, address string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(address)
				if err != nil {
					return nil, err
				}
				ips, err := resolveContentModerationPublicIPs(ctx, host)
				if err != nil {
					return nil, err
				}
				var lastErr error
				// Try remaining checked DNS addresses after a dial failure, keeping every
				// attempt tied to the request context and the dialer timeout policy.
				for _, ip := range ips {
					conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
					if err == nil {
						return conn, nil
					}
					lastErr = err
				}
				return nil, lastErr
			},
		}
		directSnapshotTransport = timing.WrapRoundTripper(transport)
	})
	return directSnapshotTransport
}

// newContentModerationSnapshotClient returns a direct HTTP client backed by the
// shared DNS-pinned public-IP transport and per-client redirect validation.
func newContentModerationSnapshotClient() *http.Client {
	return &http.Client{
		Transport: sharedDirectSnapshotTransport(),
		Timeout:   contentModerationSnapshotTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// Limit successive image locations before another redirect request.
			if len(via) >= contentModerationSnapshotMaxRedirects {
				return errors.New("too many image redirects")
			}
			return validateContentModerationRemoteURL(req.Context(), req.URL)
		},
	}
}

// validateContentModerationProxiedURL checks scheme, host presence, localhost
// names, and literal nonpublic IP addresses without issuing local DNS lookups,
// avoiding origin-side DNS leaks when egress is routed through a proxy.
func validateContentModerationProxiedURL(value *url.URL) error {
	if value == nil || (value.Scheme != "http" && value.Scheme != "https") {
		return errors.New("invalid remote image URL")
	}
	host := strings.ToLower(strings.TrimSpace(value.Hostname()))
	if host == "" {
		return errors.New("invalid remote image URL")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return errors.New("private or local image addresses are not allowed")
	}
	if addr, err := netip.ParseAddr(host); err == nil && !isContentModerationPublicAddr(addr) {
		return errors.New("private or local image addresses are not allowed")
	}
	return nil
}

// validateContentModerationRemoteURL accepts an HTTP(S) URL with a nonblank,
// non-localhost hostname after checking every resolved address. Nil URLs, other
// schemes, missing hosts, and any address rejected by
// resolveContentModerationPublicIPs produce an error.
func validateContentModerationRemoteURL(ctx context.Context, value *url.URL) error {
	if err := validateContentModerationProxiedURL(value); err != nil {
		return err
	}
	_, err := resolveContentModerationPublicIPs(ctx, value.Hostname())
	return err
}

// resolveContentModerationPublicIPs resolves a host using the supplied context
// and retains the resolver order. Literal IPs are checked directly without DNS.
// Empty replies, zoned addresses, and any address rejected by
// isContentModerationPublicAddr fail the entire lookup.
func resolveContentModerationPublicIPs(ctx context.Context, host string) ([]net.IP, error) {
	if addr, err := netip.ParseAddr(strings.TrimSpace(host)); err == nil {
		if !isContentModerationPublicAddr(addr) {
			return nil, errors.New("private or local image addresses are not allowed")
		}
		return []net.IP{net.IP(addr.Unmap().AsSlice())}, nil
	}
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve image host: %w", err)
	}
	if len(addresses) == 0 {
		return nil, errors.New("image host has no available addresses")
	}
	ips := make([]net.IP, 0, len(addresses))
	for _, address := range addresses {
		if address.Zone != "" {
			return nil, errors.New("private or local image addresses are not allowed")
		}
		addr, ok := netip.AddrFromSlice(address.IP)
		if !ok || !isContentModerationPublicAddr(addr) {
			return nil, errors.New("private or local image addresses are not allowed")
		}
		ips = append(ips, net.IP(addr.Unmap().AsSlice()))
	}
	return ips, nil
}

// isContentModerationPublicIP reports whether ip is a globally routable public
// unicast address, delegating to isContentModerationPublicAddr.
func isContentModerationPublicIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	return isContentModerationPublicAddr(addr)
}

// isContentModerationPublicAddr reports whether addr is an unzoned globally
// routable unicast address outside nonPublicSnapshotPrefixes. IPv4-mapped IPv6
// addresses are unmapped first so mapped private/reserved IPv4 literals are
// classified identically to their IPv4 form.
func isContentModerationPublicAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsUnspecified() || addr.IsMulticast() {
		return false
	}
	for _, prefix := range nonPublicSnapshotPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}
