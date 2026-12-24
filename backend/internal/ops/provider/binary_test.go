package provider

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// binary_test.go verifies release staging, integrity checks and executable replacement.

// binaryFixtureClient redirects trusted asset metadata to an HTTP fixture
// server.
type binaryFixtureClient struct {
	url string // local fixture server address
	// downloads optionally records requested asset URLs in the caller-owned slice.
	// Its pointer remains shared, and these fixtures use the client sequentially.
	downloads *[]string
}

// DownloadFile records the requested trusted URL when tracking is enabled, then
// reads the fixture server archive endpoint using context. It writes at most
// max bytes to dest; this fixture truncates excess bytes and does not validate
// response status or real asset redirects.
func (c binaryFixtureClient) DownloadFile(ctx context.Context, url, dest string, max int64) error {
	if c.downloads != nil {
		*c.downloads = append(*c.downloads, url)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url+"/archive", nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	// Close the fixture response after reading its payload. Close errors are
	// discarded so these helpers report request/read/write results observed by the
	// install scenario.
	defer func() { _ = res.Body.Close() }()
	// The fixture caps returned bytes at the installer limit.
	data, err := io.ReadAll(io.LimitReader(res.Body, max))
	if err != nil {
		return err
	}
	return os.WriteFile(dest, data, 0o600)
}

// FetchChecksumFile reads the fixture server checksum endpoint using context
// and ignores the requested checksum URL. It returns the entire response body,
// leaving size and status unchecked; trusted-host and redirect behavior belongs
// to separate client tests.
func (c binaryFixtureClient) FetchChecksumFile(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url+"/checksum", nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	// Close the fixture response after reading its payload. Close errors are
	// discarded so these helpers report request/read/write results observed by the
	// install scenario.
	defer func() { _ = res.Body.Close() }()
	return io.ReadAll(res.Body)
}

// TestBinaryInstallAndRollback serves a current-name archive containing a
// legacy binary and matching checksums. It checks current asset preference,
// install/rollback bytes, restoration after a failed second rename, checksum
// rejection, and installation of a legacy-name release.
func TestBinaryInstallAndRollback(t *testing.T) {
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	tw := tar.NewWriter(gz)
	// Use a legacy entry inside a current-name archive so selection of the asset
	// and compatibility of its contained executable are exercised independently.
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "sub2api", Mode: 0o755, Size: 3}))
	_, err := tw.Write([]byte("new"))
	require.NoError(t, err)
	// Finish the tar stream before the gzip wrapper so the compressed fixture
	// contains tar termination followed by the gzip trailer.
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	name := "tokenrouter_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
	sum := fmt.Sprintf("%x  %s\n", sha256.Sum256(buffer.Bytes()), name)
	// The handler serves fixed archive or checksum fixture data. Both response
	// write errors are ignored; client reads and resulting hash/install assertions
	// determine the scenario outcome.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/checksum" {
			_, _ = io.WriteString(w, sum)
		} else {
			_, _ = w.Write(buffer.Bytes())
		}
	}))
	defer server.Close()
	assets := []ops.Asset{{Name: name, DownloadURL: "https://github.com/fixture/" + name}, {Name: "checksums.txt", DownloadURL: "https://github.com/fixture/checksums.txt"}}
	exe := filepath.Join(t.TempDir(), "server")
	require.NoError(t, os.WriteFile(exe, []byte("old"), 0o755))
	var downloads []string
	installer := NewBinaryInstaller(binaryFixtureClient{url: server.URL, downloads: &downloads}, func() (string, error) { return exe, nil })
	legacyName := "sub2api_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
	assets = append(assets, ops.Asset{Name: legacyName, DownloadURL: "https://github.com/fixture/" + legacyName})
	require.NoError(t, installer.Apply(context.Background(), assets))
	require.Equal(t, "https://github.com/fixture/"+name, downloads[0])
	data, err := os.ReadFile(exe)
	require.NoError(t, err)
	require.Equal(t, "new", string(data))
	require.NoError(t, installer.Rollback())
	data, err = os.ReadFile(exe)
	require.NoError(t, err)
	require.Equal(t, "old", string(data))
	// Fail the replacement move after the original executable reached its backup.
	// Allow the subsequent restoration move so the assertion observes the
	// successful compensation path.
	calls := 0
	installer.rename = func(a, b string) error {
		calls++
		if calls == 2 {
			return errors.New("planned replace failure")
		}
		return os.Rename(a, b)
	}
	require.ErrorContains(t, installer.Apply(context.Background(), assets), "restored backup")
	data, err = os.ReadFile(exe)
	require.NoError(t, err)
	require.Equal(t, "old", string(data))
	installer.rename = os.Rename
	sum = "bad  " + name + "\n"
	err = installer.Apply(t.Context(), assets)
	require.ErrorContains(t, err, "checksum mismatch")
	require.Equal(t, "RELEASE_ASSET_CHECKSUM_FAILED", apperror.Reason(err))
	require.NotContains(t, apperror.Message(err), "bad")
	data, err = os.ReadFile(exe)
	require.NoError(t, err)
	require.Equal(t, "old", string(data))
	// Remove the current-name asset from this selection and recompute the checksum
	// filename for the historical archive. The trusted request record then
	// identifies the legacy asset used.
	sum = fmt.Sprintf("%x  %s\n", sha256.Sum256(buffer.Bytes()), legacyName)
	require.NoError(t, installer.Apply(context.Background(), assets[1:]))
	require.Equal(t, "https://github.com/fixture/"+legacyName, downloads[len(downloads)-1])
	require.NoError(t, installer.Rollback())
}

// Installation must communicate which step failed without returning filesystem
// paths, signed URLs or underlying transport errors to the administrator.
func TestBinaryInstallerFailureMessages(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "server")
	require.NoError(t, os.WriteFile(exe, []byte("old"), 0o755))
	client, ok := NewReleaseClient(ReleaseOptions{}).(*githubReleaseClient)
	require.True(t, ok)
	client.downloadHTTPClient.Transport = githubReleaseRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("private transport diagnostic")
	})
	installer := NewBinaryInstaller(client, func() (string, error) { return exe, nil })
	name := "tokenrouter_" + installer.getArchiveName() + ".tar.gz"
	assets := []ops.Asset{{Name: name, DownloadURL: "https://github.com/fixture/" + name}}
	err := installer.Apply(t.Context(), assets)
	require.Equal(t, "RELEASE_ASSET_DOWNLOAD_FAILED", apperror.Reason(err))
	require.NotContains(t, apperror.Message(err), "private")

	client.downloadHTTPClient.Transport = githubReleaseRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, &os.PathError{Op: "write", Path: exe, Err: syscall.ENOSPC}
	})
	err = installer.Apply(t.Context(), assets)
	require.ErrorIs(t, err, syscall.ENOSPC)
	require.Equal(t, "RELEASE_ASSET_STORAGE_FAILED", apperror.Reason(err))
	require.NotContains(t, apperror.Message(err), exe)

	assets[0].DownloadURL = "https://other.githubusercontent.com/asset?sig=private"
	err = installer.Apply(t.Context(), assets)
	require.Equal(t, "RELEASE_ASSET_URL_REJECTED", apperror.Reason(err))
	require.NotContains(t, apperror.Message(err), "private")
	data, err := os.ReadFile(exe)
	require.NoError(t, err)
	require.Equal(t, "old", string(data))
}

// TestBinaryArchiveNameCompatibility writes tar entries with either product
// name in both mixed orders and each name alone. It checks extraction chooses
// tokenrouter when present and accepts sub2api as the sole compatible payload.
func TestBinaryArchiveNameCompatibility(t *testing.T) {
	for _, names := range [][]string{{"sub2api"}, {"tokenrouter"}, {"sub2api", "tokenrouter"}, {"tokenrouter", "sub2api"}} {
		var buffer bytes.Buffer
		tw := tar.NewWriter(&buffer)
		for _, name := range names {
			require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(name))}))
			_, err := tw.Write([]byte(name))
			require.NoError(t, err)
		}
		require.NoError(t, tw.Close())
		dir := t.TempDir()
		archive := filepath.Join(dir, "fixture.tar")
		require.NoError(t, os.WriteFile(archive, buffer.Bytes(), 0o600))
		dest := filepath.Join(dir, "installed")
		installer := NewBinaryInstaller(nil, nil)
		require.NoError(t, installer.extractBinary(archive, dest))
		got, err := os.ReadFile(dest)
		require.NoError(t, err)
		want := "tokenrouter"
		if len(names) == 1 {
			want = names[0]
		}
		require.Equal(t, want, string(got))
	}
}

// ZIP extraction must select an executable, not install the ZIP bytes, and
// read through the checksum even when the declared entry size is correct.
func TestWindowsReleaseArchive(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries []string
		want    string
		corrupt bool
	}{
		{name: "current", entries: []string{"README.md", "tokenrouter.exe"}, want: "tokenrouter.exe"},
		{name: "legacy", entries: []string{"bin/sub2api.exe"}, want: "bin/sub2api.exe"},
		{name: "current preferred", entries: []string{"sub2api.exe", "tokenrouter.exe"}, want: "tokenrouter.exe"},
		{name: "legacy last", entries: []string{"tokenrouter.exe", "sub2api.exe"}, want: "tokenrouter.exe"},
		{name: "wrong file", entries: []string{"other.exe"}},
		{name: "parent path", entries: []string{"../tokenrouter.exe"}},
		{name: "bad CRC", entries: []string{"tokenrouter.exe"}, corrupt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			z := zip.NewWriter(&buf)
			for _, name := range tc.entries {
				w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
				require.NoError(t, err)
				_, err = io.WriteString(w, "MZ:"+name)
				require.NoError(t, err)
			}
			require.NoError(t, z.Close())
			if tc.corrupt {
				buf.Bytes()[bytes.Index(buf.Bytes(), []byte("MZ:"))] ^= 1
			}
			dir := t.TempDir()
			archive := filepath.Join(dir, "tokenrouter_1.0.0_windows_amd64.zip")
			dest := filepath.Join(dir, "server.exe")
			require.NoError(t, os.WriteFile(archive, buf.Bytes(), 0o600))
			err := NewBinaryInstaller(nil, nil).extractBinary(archive, dest)
			if tc.want == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			data, err := os.ReadFile(dest)
			require.NoError(t, err)
			require.Equal(t, "MZ:"+tc.want, string(data))
		})
	}
}
