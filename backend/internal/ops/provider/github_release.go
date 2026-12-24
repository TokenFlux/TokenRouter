package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/ops"
)

// github_release.go fetches GitHub release metadata, checksum lists, and
// bounded archive downloads through configured HTTP clients.
// The update API token is attached only to trusted HTTPS api.github.com
// requests without user information or an explicit port. API redirects remove
// Authorization before applying any earlier redirect policy when the target
// leaves that authority. Archive and checksum constructors make generic GET
// requests and do not consult the update token.
//
// Archives and checksums use the same per-hop trust policy. Only archive
// transfers receive the longer ten-minute deadline. Proxy setup fails closed.

const (
	// Small release metadata and checksum requests share the shorter budget.
	releaseMetadataTimeout       = 30 * time.Second
	maxChecksumFileBytes   int64 = 1 << 20
)

// githubReleaseClient queries GitHub metadata and downloads assets with
// separately configured clients.
type githubReleaseClient struct {
	// httpClient handles release metadata requests. NewReleaseClient
	// assigns its timeout and redirect policy; shallow cloning retains a provided
	// transport or the nil default, while fixtures can replace this client.
	httpClient *http.Client
	// downloadHTTPClient handles archives and checksums. NewReleaseClient assigns its
	// longer timeout and shallow copies the selected client, retaining a provided
	// transport or the nil default; fixtures can supply other settings.
	downloadHTTPClient *http.Client
	// updateGitHubToken is the supplied token text, retained without trimming.
	// newAPIRequest uses it for trusted API URLs; asset and checksum request
	// constructors do not consult it.
	updateGitHubToken string
}

// githubReleaseClientError returns a construction failure from every
// release-client operation.
type githubReleaseClientError struct {
	// err is the recorded initialization failure returned unchanged by all
	// methods. Those methods perform no network or destination-file work.
	err error
}

// ReleaseOptions supplies the proxy URL and authentication text for
// release requests.
type ReleaseOptions struct {
	// ProxyURL configures the outbound proxy passed to the shared httpclient pool.
	// Release client initialization always fails closed on proxy setup errors.
	ProxyURL string // release request proxy URL
	// GitHubToken supplies the update API token copied into the client. Requests
	// attach it only for an HTTPS api.github.com authority without user
	// information or an explicit port.
	GitHubToken string
}

// ReleaseClient reads GitHub release metadata and supplies archive/checksum
// downloads for maintenance.
type ReleaseClient interface {
	// release metadata query methods
	ops.ReleaseQueryClient
	// DownloadFile writes a successful asset response to the supplied destination
	// under context and a positive byte cap. Errors can leave existing or partial
	// output according to rejection timing and best-effort cleanup; callers
	// serialize writes to that path.
	DownloadFile(context.Context, string, string, int64) error
	// FetchChecksumFile applies the download redirect policy, metadata timeout
	// and checksum size limit before the installer parses the manifest.
	FetchChecksumFile(context.Context, string) ([]byte, error)
}

// NewReleaseClient isolates authenticated metadata requests from anonymous
// release downloads without mutating the shared HTTP clients. A proxy setup
// failure prevents both operations rather than falling back to direct access.
func NewReleaseClient(options ReleaseOptions) ReleaseClient {
	proxyURL := options.ProxyURL
	sharedClient, err := httpclient.GetClient(httpclient.Options{
		Timeout:  releaseMetadataTimeout,
		ProxyURL: proxyURL,
	})
	if err != nil {
		slog.Warn("release API client init failed, all requests will fail", "service", "github_release", "error", err)
		return &githubReleaseClientError{err: fmt.Errorf("release API client init failed: %w", err)}
	}
	apiClient := cloneHTTPClient(sharedClient)
	apiClient.CheckRedirect = githubAPICheckRedirect(apiClient.CheckRedirect)

	downloadClient, err := httpclient.GetClient(httpclient.Options{
		Timeout:  10 * time.Minute,
		ProxyURL: proxyURL,
	})
	if err != nil {
		slog.Warn("release download client init failed, all requests will fail", "service", "github_release", "error", err)
		return &githubReleaseClientError{err: fmt.Errorf("release download client init failed: %w", err)}
	}
	downloadClient = cloneHTTPClient(downloadClient)
	downloadClient.CheckRedirect = githubDownloadCheckRedirect(downloadClient.CheckRedirect)

	return &githubReleaseClient{
		httpClient:         apiClient,
		downloadHTTPClient: downloadClient,
		updateGitHubToken:  options.GitHubToken,
	}
}

// cloneHTTPClient returns a shallow copy of a nonnil HTTP client so
// redirect-field assignments stay local to that copy. The transport, cookie
// jar, and other referenced values remain shared; callers retain their normal
// ownership rules.
func cloneHTTPClient(client *http.Client) *http.Client {
	cloned := *client
	return &cloned
}

// isGitHubAPIURL reports whether a URL is HTTPS api.github.com with no user
// information or explicit port, using case-insensitive scheme/host comparison.
// Nil URLs and other authority spellings are untrusted for attaching or
// retaining the update API token.
func isGitHubAPIURL(url *url.URL) bool {
	return url != nil && strings.EqualFold(url.Scheme, "https") && url.User == nil &&
		strings.EqualFold(url.Host, "api.github.com")
}

// githubAPICheckRedirect returns a callback that deletes Authorization before
// redirect-policy evaluation when the target is outside isGitHubAPIURL trust.
// net/http supplies the nonnil request; returning nil permits its redirect,
// while a previous policy can reject, stop, or mutate it after observing the
// stripped header.
//
// A supplied previous policy controls its own redirect count and its result is
// returned directly. Without one, the callback rejects a chain at ten previous
// requests because installing CheckRedirect replaces net/http default checking.
// The callback clears the header before prior policy, whose later mutations
// remain its own responsibility; destination reachability and status belong to
// request execution.
func githubAPICheckRedirect(previous func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		// A redirected authority may differ from the token target. Delete
		// Authorization before previous policy so it observes the cleared header; any
		// later header mutation remains that policy responsibility.
		if !isGitHubAPIURL(req.URL) {
			req.Header.Del("Authorization")
		}
		if previous != nil {
			return previous(req, via)
		}
		// With no previous policy, this callback owns redirect admission. Retain a
		// ten-hop cap after replacing the default net/http callback so the chain
		// remains bounded.
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
}

// githubDownloadCheckRedirect strips Authorization and enforces the trusted
// GitHub release download URL allowlist on every redirect hop.
func githubDownloadCheckRedirect(previous func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		req.Header.Del("Authorization")
		if err := validateDownloadTarget(req.URL); err != nil {
			return fmt.Errorf("download redirect rejected: %w", err)
		}
		if previous != nil {
			return previous(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
}

// newAPIRequest constructs a context-bound GET with the GitHub JSON Accept and
// updater User-Agent headers. Nonempty update token text is attached only when
// isGitHubAPIURL trusts the target; other targets remain constructible, and
// malformed URLs or nil context return request-construction errors.
func (c *githubReleaseClient) newAPIRequest(ctx context.Context, url string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("User-Agent", "TokenRouter-Updater")
	if c.updateGitHubToken != "" && isGitHubAPIURL(req.URL) {
		req.Header.Set("Authorization", "Bearer "+c.updateGitHubToken)
	}
	return req, nil
}

// FetchLatestRelease returns the recorded release-client construction error
// without requesting GitHub metadata.
func (c *githubReleaseClientError) FetchLatestRelease(ctx context.Context, repo string) (*ops.GitHubRelease, error) {
	return nil, c.err
}

// FetchRecentReleases returns the recorded construction error without
// requesting any release-list page.
func (c *githubReleaseClientError) FetchRecentReleases(ctx context.Context, repo string, perPage int) ([]*ops.GitHubRelease, error) {
	return nil, c.err
}

// DownloadFile returns the recorded client construction error without creating
// or downloading a destination file.
func (c *githubReleaseClientError) DownloadFile(ctx context.Context, url, dest string, maxSize int64) error {
	return c.err
}

// FetchChecksumFile returns the recorded client construction error without
// reading a checksum response.
func (c *githubReleaseClientError) FetchChecksumFile(ctx context.Context, url string) ([]byte, error) {
	return nil, c.err
}

// FetchLatestRelease requests the latest-release endpoint for the supplied
// owner/repository text using context and the API client. HTTP status must be
// 200, then one JSON object is decoded without required-field validation; JSON
// null can yield an empty release object.
func (c *githubReleaseClient) FetchLatestRelease(ctx context.Context, repo string) (*ops.GitHubRelease, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", repo)

	req, err := c.newAPIRequest(ctx, url)
	if err != nil {
		return nil, err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	// Release the API response after status and decoding determine the result. Its
	// close error is discarded and does not replace a request or decoding outcome.
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned %d", resp.StatusCode)
	}

	var release ops.GitHubRelease
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return nil, err
	}

	return &release, nil
}

// FetchRecentReleases requests one release-list page for the supplied
// owner/repository text under context. Nonpositive page sizes select ten, and
// values above one hundred are capped. Status/decode errors are returned;
// records remain in response order, and JSON null can return a nil slice.
func (c *githubReleaseClient) FetchRecentReleases(ctx context.Context, repo string, perPage int) ([]*ops.GitHubRelease, error) {
	if perPage <= 0 {
		perPage = 10
	}
	if perPage > 100 {
		// Bound one request by the client page-size cap.
		perPage = 100
	}
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases?per_page=%d", repo, perPage)

	req, err := c.newAPIRequest(ctx, url)
	if err != nil {
		return nil, err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	// Release the API response after status and decoding determine the result. Its
	// close error is discarded and does not replace a request or decoding outcome.
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned %d", resp.StatusCode)
	}

	var releases []*ops.GitHubRelease
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return nil, err
	}

	return releases, nil
}

// fetchAsset shares redirect validation for both files. Discard the URL from
// transport errors because redirected requests can contain signed queries.
func (c *githubReleaseClient) fetchAsset(ctx context.Context, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.downloadHTTPClient.Do(req)
	if err != nil {
		if requestErr, ok := errors.AsType[*url.Error](err); ok {
			return nil, requestErr.Err
		}
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("download returned %d", resp.StatusCode)
	}
	return resp, nil
}

// DownloadFile rejects oversized archives and removes incomplete downloads.
func (c *githubReleaseClient) DownloadFile(ctx context.Context, url, dest string, maxSize int64) error {
	resp, err := c.fetchAsset(ctx, url)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	// A declared oversized response is rejected before os.Create can truncate an
	// existing destination. Missing or inaccurate lengths are checked by the later
	// bounded stream.
	if resp.ContentLength > maxSize {
		return fmt.Errorf("file too large: %d bytes (max %d)", resp.ContentLength, maxSize)
	}

	out, err := os.Create(dest)
	if err != nil {
		return err
	}

	// Read one extra byte so streamed overflow can be distinguished from an
	// exactly capped body when Content-Length is absent or inaccurate.
	limited := io.LimitReader(resp.Body, maxSize+1)
	written, err := io.Copy(out, limited)

	// Release the output handle before either failure path attempts removal,
	// allowing cleanup after writing. Its close error is ignored even when the
	// copy otherwise succeeded.
	_ = out.Close()

	if err != nil {
		// Copy failure can leave bytes at dest. Attempt removal, keeping the original
		// copy error when that cleanup also fails.
		_ = os.Remove(dest)
		return err
	}

	// An extra copied byte establishes streamed overflow after the output has
	// closed. Remove that partial destination best effort and report the
	// configured size cap.
	if written > maxSize {
		_ = os.Remove(dest)
		return fmt.Errorf("download exceeded maximum size of %d bytes", maxSize)
	}

	return nil
}

// FetchChecksumFile limits the checksum manifest independently of the archive.
func (c *githubReleaseClient) FetchChecksumFile(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, releaseMetadataTimeout)
	defer cancel()
	resp, err := c.fetchAsset(ctx, url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	return httpclient.ReadResponseBodyLimited(resp.Body, maxChecksumFileBytes)
}
