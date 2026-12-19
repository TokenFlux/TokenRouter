package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/egress/urlpolicy"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/plugin"
	"github.com/TokenFlux/TokenRouter/plugin-sdk/go/index"
	"github.com/TokenFlux/TokenRouter/plugin-sdk/go/pkgfmt"
)

// package_download.go retrieves bounded plugin archives and verifies their
// compressed identity before extraction. HTTPS is enforced on initial requests
// and redirects, while an optional configured prefix applies only to GitHub
// artifact hosts. Proxy credentials never enter public error metadata.

// DownloadOptions configures administrator-selected artifact transfer and proxy routing.
type DownloadOptions struct {
	URLPrefix string // optional GitHub artifact mirror prefix
	ProxyURL  string // optional HTTP HTTPS or SOCKS5 proxy
	// HTTPClient optionally overrides the shared httpclient pool (intended for
	// local integration-test fixtures supplying a custom TLS transport).
	HTTPClient *http.Client
	// AllowPrivateHosts permits localhost and nonpublic literal IP hosts in
	// URLPrefix, outbound requests, and redirects when HTTPClient is also set.
	AllowPrivateHosts bool
}

// downloader owns a bounded client and the permitted GitHub URL transformation.
type downloader struct {
	client *http.Client // bounded HTTPS request client
	prefix string       // configured artifact URL prefix
}

// contextReader stops copying local archive bytes after its request is canceled.
type contextReader struct {
	ctx    context.Context // archive operation cancellation context
	reader io.Reader       // underlying archive byte source
}

// pluginURLPolicyTransport enforces urlpolicy.ValidateHTTPSURL on every outbound
// request without rewriting req.URL, and forwards CloseIdleConnections when supported.
type pluginURLPolicyTransport struct {
	base    http.RoundTripper
	options urlpolicy.ValidationOptions
}

// newDownloader validates transfer options and constructs a shallow-cloned client
// backed by the shared httpclient pool. Direct requests enforce resolved-IP and
// URL-policy validation on every hop; proxied requests support http, https,
// socks5, and socks5h without exposing proxy credentials in returned errors.
func newDownloader(options DownloadOptions) (*downloader, error) {
	policyOpts := urlpolicy.ValidationOptions{AllowPrivate: options.AllowPrivateHosts && options.HTTPClient != nil}
	if options.URLPrefix != "" {
		if !index.HTTPSURL(options.URLPrefix) {
			return nil, fmt.Errorf("plugin download prefix must use HTTPS")
		}
		if _, err := urlpolicy.ValidateHTTPSURL(options.URLPrefix, policyOpts); err != nil {
			return nil, fmt.Errorf("plugin download prefix host is not allowed")
		}
	}
	baseClient := options.HTTPClient
	if baseClient == nil {
		proxyURL := strings.TrimSpace(options.ProxyURL)
		var err error
		baseClient, err = httpclient.GetClient(httpclient.Options{
			ProxyURL:           proxyURL,
			Timeout:            120 * time.Second,
			ValidateResolvedIP: proxyURL == "",
		})
		if err != nil {
			if proxyURL != "" {
				return nil, fmt.Errorf("invalid plugin download proxy")
			}
			return nil, fmt.Errorf("create plugin download client: %w", err)
		}
	}
	if baseClient.Transport == nil {
		return nil, fmt.Errorf("plugin download HTTPClient requires a non-nil transport")
	}
	client := *baseClient
	client.Transport = &pluginURLPolicyTransport{base: baseClient.Transport, options: policyOpts}
	client.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if len(via) >= 10 || request.URL == nil || !index.HTTPSURL(request.URL.String()) {
			return fmt.Errorf("plugin download redirect rejected")
		}
		if _, err := urlpolicy.ValidateHTTPSURL(request.URL.String(), policyOpts); err != nil {
			return fmt.Errorf("plugin download redirect rejected")
		}
		return nil
	}
	return &downloader{client: &client, prefix: options.URLPrefix}, nil
}

// archive copies an uploaded or indexed archive into a caller-owned staging file.
// The accepted digest is checked before unpacking. Upload resolution must still
// match plugin identity, version, and manifest digest from the installation request.
func (p *PackageFiles) archive(ctx context.Context, ref plugin.PackageRef, destination string) error {
	var source io.ReadCloser
	switch ref.Source {
	case plugin.SourceUpload:
		upload, err := p.ResolveUpload(ctx, ref.UploadToken)
		if err != nil {
			return err
		}
		if upload.Snapshot.Manifest.ID != ref.PluginID || upload.Snapshot.Version != ref.Version || upload.Snapshot.ManifestSHA256 != ref.ManifestSHA256 {
			return plugin.ErrPackageInvalid
		}
		source, err = os.Open(filepath.Join(p.root, "staging", "uploads", ref.UploadToken, "package.tar.gz"))
		if err != nil {
			return plugin.ErrPackageMissing.WithCause(err)
		}
	case plugin.SourceIndex:
		response, err := p.download.get(ctx, ref.Artifact.URL)
		if err != nil {
			return plugin.ErrDownloadFailed.WithCause(err)
		}
		source = response.Body
	default:
		return plugin.ErrPackageInvalid
	}
	defer func() { _ = source.Close() }()
	file, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	count, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(&contextReader{ctx: ctx, reader: source}, pkgfmt.MaxArchiveBytes+1))
	if err != nil {
		return plugin.ErrDownloadFailed.WithCause(err)
	}
	if count > pkgfmt.MaxArchiveBytes || count != ref.Artifact.Size {
		return plugin.ErrPackageInvalid.WithCause(fmt.Errorf("archive size does not match accepted metadata"))
	}
	if hex.EncodeToString(hash.Sum(nil)) != ref.Artifact.SHA256 {
		return plugin.ErrChecksumMismatch
	}
	return file.Close()
}

// get opens one HTTPS artifact response with the configured GitHub prefix policy.
// Non-success responses are closed before returning. Successful callers own the
// response body and enforce the archive size limit while consuming its contents.
func (d *downloader) get(ctx context.Context, location string) (*http.Response, error) {
	if !index.HTTPSURL(location) {
		return nil, fmt.Errorf("plugin downloads require HTTPS")
	}
	parsed, _ := url.Parse(location)
	host := strings.ToLower(parsed.Hostname())
	if d.prefix != "" && (host == "github.com" || host == "objects.githubusercontent.com") {
		location = d.prefix + location
	}
	if !index.HTTPSURL(location) {
		return nil, fmt.Errorf("invalid prefixed plugin URL")
	}
	if _, err := urlpolicy.ValidateURLFormat(location, false); err != nil {
		return nil, fmt.Errorf("invalid plugin URL: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return nil, err
	}
	response, err := d.client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK || response.ContentLength > pkgfmt.MaxArchiveBytes {
		_ = response.Body.Close()
		return nil, fmt.Errorf("plugin download returned status %d or exceeded the size limit", response.StatusCode)
	}
	return response, nil
}

// RoundTrip validates the destination URL against urlpolicy before forwarding
// the unmodified request to base.
func (t *pluginURLPolicyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("plugin download request URL is missing")
	}
	if _, err := urlpolicy.ValidateHTTPSURL(req.URL.String(), t.options); err != nil {
		return nil, fmt.Errorf("plugin download URL rejected: %w", err)
	}
	return t.base.RoundTrip(req)
}

// CloseIdleConnections forwards idle-connection cleanup to base when supported.
func (t *pluginURLPolicyTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// Read checks cancellation before forwarding one read to the archive source.
func (r *contextReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(data)
}
