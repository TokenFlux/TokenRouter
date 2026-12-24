package provider

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// binary.go downloads release archives, selects executable entries, and
// replaces or rolls back the installed binary.
// Release archives use current tokenrouter names and historical sub2api names
// for the same runtime platform. Installation prefers a current-name archive,
// checks its initial download host, and verifies an archive hash only when
// checksums.txt is supplied. Extraction similarly keeps a historical binary
// while looking for a current-name entry.
//
// Preparation takes place beside the symlink-resolved executable. Replacement
// moves the current binary to an adjacent backup before installing the staged
// one, so the executable path is temporarily absent and a failed second move
// needs restoration. Cancellation is checked before that sequence and is no
// longer consulted during its filesystem moves. A successful update retains the
// preceding executable, and local rollback consumes that backup.

// Large archives are bounded both before and after decompression.
const maxDownloadSize = 500 * 1024 * 1024

var (
	// The public messages must not contain signed URLs or local filesystem paths.
	errAssetURL      = apperror.New(apperror.CategoryBadGateway, "RELEASE_ASSET_URL_REJECTED", "The release download URL or redirect is not trusted.")
	errAssetDownload = apperror.New(apperror.CategoryBadGateway, "RELEASE_ASSET_DOWNLOAD_FAILED", "Could not download the release files. Check connectivity to GitHub.")
	errAssetChecksum = apperror.New(apperror.CategoryBadGateway, "RELEASE_ASSET_CHECKSUM_FAILED", "Release checksum verification failed. The installed binary was not changed.")
	errAssetStorage  = apperror.InternalServer("RELEASE_ASSET_STORAGE_FAILED", "Could not save the update files. Check disk space and file permissions.")
	errAssetArchive  = apperror.New(apperror.CategoryBadGateway, "RELEASE_ASSET_ARCHIVE_INVALID", "The release archive is invalid or does not contain a supported executable.")
	errAssetStaging  = apperror.InternalServer("RELEASE_ASSET_STAGING_FAILED", "Could not create the update directory. Check write permissions and free space. For Docker, update the image instead.")
)

// BinaryDownload supplies context-aware asset and checksum reads for a selected
// release.
type BinaryDownload interface {
	// DownloadFile writes the supplied asset URL to the destination under context
	// and a byte limit. BinaryInstaller passes its archive cap; the downloader
	// defines network policy and incomplete-file handling on failure.
	DownloadFile(context.Context, string, string, int64) error
	// FetchChecksumFile reads the supplied checksum URL under context and returns
	// its bytes or an error. BinaryInstaller parses filename/hash pairs itself;
	// the downloader defines redirects and checksum-response size policy.
	FetchChecksumFile(context.Context, string) ([]byte, error)
}

// BinaryInstaller stages a release executable and replaces its resolved
// installed path.
type BinaryInstaller struct {
	// rename performs replacement and restoration moves. NewBinaryInstaller uses
	// os.Rename, while fixtures replace it to reproduce specific failure
	// positions.
	rename func(string, string) error

	// githubClient is the supplied downloader used for archives and optional
	// checksums. It remains borrowed; callers provide a usable implementation
	// before Apply.
	githubClient BinaryDownload
	// executable identifies the installed program path before symlink resolution.
	// A nil constructor argument selects os.Executable; Apply and Rollback resolve
	// that path separately on each call.
	executable func() (string, error)
}

// NewBinaryInstaller retains the downloader and executable-path callback,
// selecting os.Executable when the callback is nil. It performs no installation
// or download. Callers provide a nonnil downloader for Apply and serialize
// operations that target the same executable.
func NewBinaryInstaller(client BinaryDownload, executable func() (string, error)) *BinaryInstaller {
	if executable == nil {
		executable = os.Executable
	}
	return &BinaryInstaller{githubClient: client, executable: executable, rename: os.Rename}
}

// Apply installs the first platform-matching tokenrouter archive, considering
// sub2api names only when no current-name URL was selected. It uses the last
// checksums.txt URL when present and permits installation without that asset.
// Supply a nonnil context/downloader and serialize maintenance of the same
// executable and backup paths.
//
// The executable path is resolved through symlinks, and staging beside that
// resolved file keeps rename moves on its filesystem. Downloads, optional hash
// checking, extraction, and permission changes precede the cancellation check.
// Once replacement begins, context is no longer consulted: the old file moves
// to .backup, then the staged file moves into place.
//
// The pair of renames leaves a gap at the executable path. Failure of the
// second move attempts restoration; restoration failure leaves the caller to
// inspect the combined error and remaining backup. Successful installation
// retains the backup for Rollback, while a later update attempts to remove it
// before creating another.
func (s *BinaryInstaller) Apply(ctx context.Context, releaseAssets []ops.Asset) error {
	archiveName := s.getArchiveName()
	var archive ops.Asset
	var checksumURL string

	// Current product archive names take precedence regardless of asset order.
	// Only absence of a selected current-name URL opens the historical
	// sub2api-name search.
	for _, prefix := range []string{"tokenrouter_", "sub2api_"} {
		for _, asset := range releaseAssets {
			if strings.HasPrefix(asset.Name, prefix) && strings.Contains(asset.Name, archiveName) && !strings.HasSuffix(asset.Name, ".txt") {
				archive = asset
				break
			}
		}
		if archive.DownloadURL != "" {
			break
		}
	}
	for _, asset := range releaseAssets {
		if asset.Name == "checksums.txt" {
			checksumURL = asset.DownloadURL
		}
	}

	if archive.DownloadURL == "" {
		return fmt.Errorf("no compatible release found for %s/%s", runtime.GOOS, runtime.GOARCH)
	}

	// Validate both selected initial URLs before downloading or staging. The bound
	// downloader remains responsible for redirected destinations and
	// request-header policy.
	if err := validateDownloadURL(archive.DownloadURL); err != nil {
		return fmt.Errorf("invalid download URL: %w", err)
	}
	if checksumURL != "" {
		if err := validateDownloadURL(checksumURL); err != nil {
			return fmt.Errorf("invalid checksum URL: %w", err)
		}
	}

	exePath, err := s.executable()
	if err != nil {
		return fmt.Errorf("failed to get executable path: %w", err)
	}
	exePath, err = filepath.EvalSymlinks(exePath)
	if err != nil {
		return fmt.Errorf("failed to resolve symlinks: %w", err)
	}

	exeDir := filepath.Dir(exePath)

	// Staging beside the symlink-resolved executable gives both replacement moves
	// that directory filesystem. Deferred removal is best effort and does not
	// change the install result.
	tempDir, err := os.MkdirTemp(exeDir, ".tokenrouter-update-*")
	if err != nil {
		return errAssetStaging.WithCause(err)
	}
	defer func() { _ = os.RemoveAll(tempDir) }()

	// Use the asset name for format and checksum selection, never a signed URL.
	if !filepath.IsLocal(archive.Name) || filepath.Base(archive.Name) != archive.Name {
		return errAssetArchive
	}
	archivePath := filepath.Join(tempDir, archive.Name)
	if err := s.githubClient.DownloadFile(ctx, archive.DownloadURL, archivePath, maxDownloadSize); err != nil {
		return assetFailure(err, errAssetDownload)
	}

	// A nonempty selected checksums.txt URL enables filename-specific hash
	// verification. Releases without this asset proceed directly to extraction and
	// carry no verified archive hash from this path.
	if checksumURL != "" {
		if err := s.verifyChecksum(ctx, archivePath, checksumURL); err != nil {
			return err
		}
	}

	newBinaryPath := filepath.Join(tempDir, "tokenrouter")
	if err := s.extractBinary(archivePath, newBinaryPath); err != nil {
		return assetFailure(err, errAssetArchive)
	}

	if err := os.Chmod(newBinaryPath, 0o755); err != nil {
		return errAssetStorage.WithCause(err)
	}

	// Move the installed file to .backup before moving the staged binary into
	// place. These separate moves temporarily remove the executable path; a
	// second-move failure requires compensation.
	backupPath := exePath + ".backup"

	// Honor cancellation after preparation and before any backup removal. After
	// this check, replacement and restoration use filesystem moves without another
	// context check.
	if err := ctx.Err(); err != nil {
		return err
	}
	// A later update replaces the prior rollback candidate. Ignore failure
	// removing that older backup and let the subsequent rename report any
	// inability to create its new backup.
	_ = os.Remove(backupPath)

	if err := s.rename(exePath, backupPath); err != nil {
		return errAssetStorage.WithCause(fmt.Errorf("backup failed: %w", err))
	}

	if err := s.rename(newBinaryPath, exePath); err != nil {
		// The first move already removed the installed path. Attempt to restore it
		// from the new backup, retaining both failure descriptions if compensation
		// also fails.
		if restoreErr := s.rename(backupPath, exePath); restoreErr != nil {
			return fmt.Errorf("replace failed and restore failed: %w (restore error: %v)", err, restoreErr)
		}
		return errAssetStorage.WithCause(fmt.Errorf("replace failed (restored backup): %w", err))
	}

	// The completed update leaves its immediately preceding executable in the
	// backup path. Rollback consumes it, and the next update attempts to replace
	// it with that update predecessor.
	return nil
}

// Rollback resolves the current executable and replaces it with its adjacent
// .backup through rename. Callers serialize it with installation and handle its
// error before restart. A missing backup fails; success consumes that backup,
// and no replacement backup of the current binary is retained. Resolving the
// current path happens first, so its absence fails even when a backup remains.
func (s *BinaryInstaller) Rollback() error {
	exePath, err := s.executable()
	if err != nil {
		return fmt.Errorf("failed to get executable path: %w", err)
	}
	exePath, err = filepath.EvalSymlinks(exePath)
	if err != nil {
		return fmt.Errorf("failed to resolve symlinks: %w", err)
	}

	backupFile := exePath + ".backup"
	// Only recognized backup absence stops at Stat. Other stat errors proceed to
	// rename, whose result decides whether the saved executable can replace the
	// current path.
	if _, err := os.Stat(backupFile); os.IsNotExist(err) {
		return fmt.Errorf("no backup found")
	}

	// A successful rename consumes the saved executable and replaces the installed
	// path. It does not save the displaced current binary as another rollback
	// candidate.
	if err := s.rename(backupFile, exePath); err != nil {
		return fmt.Errorf("rollback failed: %w", err)
	}

	return nil
}

// Local writes can fail during transfer or extraction. Preserve their cause
// without blaming the remote server or exposing a local path to the client.
func assetFailure(err error, fallback *apperror.ApplicationError) error {
	if errors.Is(err, errAssetURL) {
		return err
	}
	if _, ok := errors.AsType[*os.PathError](err); ok || errors.Is(err, syscall.ENOSPC) || errors.Is(err, os.ErrPermission) {
		return errAssetStorage.WithCause(err)
	}
	return fallback.WithCause(err)
}

// getArchiveName returns the runtime operating-system and architecture fragment
// used for asset selection.
func (s *BinaryInstaller) getArchiveName() string {
	osName := runtime.GOOS
	arch := runtime.GOARCH
	return fmt.Sprintf("%s_%s", osName, arch)
}

// validateDownloadURL checks release metadata before staging any files.
func validateDownloadURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return errAssetURL.WithCause(err)
	}
	return validateDownloadTarget(u)
}

// GitHub redirects public release downloads to a signed CDN URL. Trust that
// exact host, not sibling content hosts or arbitrary subdomains of the CDN.
// @project-doc docs/operations/deployment_and_migrations.md#maintenance_execution
func validateDownloadTarget(u *url.URL) error {
	if u == nil || u.Scheme != "https" || u.User != nil {
		return errAssetURL
	}
	host := strings.ToLower(u.Host)
	if host == "release-assets.githubusercontent.com" ||
		host == "github.com" || strings.HasSuffix(host, ".github.com") ||
		host == "objects.githubusercontent.com" || strings.HasSuffix(host, ".objects.githubusercontent.com") {
		return nil
	}
	return errAssetURL.WithCause(fmt.Errorf("download from untrusted host: %s", host))
}

// verifyChecksum compares the entire staged archive SHA-256 with the first
// two-field checksum line whose filename exactly matches its local basename. It
// fetches the checksum text through the bound downloader, using the supplied
// context, and returns a download, file-read, missing-entry, or mismatch error.
//
// Whitespace splitting permits spaces or tabs between the hash and filename,
// but hash spelling and filename are compared exactly. A matching filename ends
// the search even when its hash differs; later duplicate entries cannot
// override it. Scanner termination is reported as a missing checksum when no
// matching entry was found, including scanner failures because its error is not
// inspected.
func (s *BinaryInstaller) verifyChecksum(ctx context.Context, filePath, checksumURL string) error {
	checksumData, err := s.githubClient.FetchChecksumFile(ctx, checksumURL)
	if err != nil {
		return assetFailure(err, errAssetDownload)
	}

	f, err := os.Open(filePath)
	if err != nil {
		return errAssetStorage.WithCause(err)
	}
	// The digest is determined by io.Copy before the read handle closes. Ignore
	// the close error when returning the hash comparison result.
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return errAssetStorage.WithCause(err)
	}
	actualHash := hex.EncodeToString(h.Sum(nil))

	// Match the local archive basename against exactly two whitespace-separated
	// fields. The first named entry determines success or mismatch, even if later
	// duplicate entries differ.
	fileName := filepath.Base(filePath)
	scanner := bufio.NewScanner(strings.NewReader(string(checksumData)))
	for scanner.Scan() {
		line := scanner.Text()
		parts := strings.Fields(line)
		if len(parts) == 2 && parts[1] == fileName {
			if parts[0] == actualHash {
				return nil
			}
			return errAssetChecksum.WithCause(fmt.Errorf("checksum mismatch: expected %s, got %s", parts[0], actualHash))
		}
	}

	// End-of-input and scanner failure both reach the missing-entry result because
	// scanner.Err is not inspected. An earlier matching line can return before
	// later checksum lines are read.
	return errAssetChecksum.WithCause(fmt.Errorf("checksum not found for %s", fileName))
}

// extractBinary never treats an unrecognized archive as a runnable program.
// Both formats write only a selected regular file to the fixed staging path.
func (s *BinaryInstaller) extractBinary(archivePath, destPath string) error {
	if strings.HasSuffix(archivePath, ".zip") {
		return extractZipBinary(archivePath, destPath)
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var reader io.Reader = f
	switch {
	case strings.HasSuffix(archivePath, ".tar.gz"), strings.HasSuffix(archivePath, ".tgz"):
		gz, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer func() { _ = gz.Close() }()
		reader = gz
	case strings.HasSuffix(archivePath, ".tar"):
	default:
		return errors.New("unsupported release archive format")
	}
	return extractTarBinary(tar.NewReader(reader), destPath)
}

// Prefer the current product name regardless of entry order. ZIP supports
// random access, so an unused legacy executable need not be decompressed.
func extractZipBinary(archivePath, destPath string) error {
	z, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = z.Close() }()
	var selected *zip.File
	for _, entry := range z.File {
		if strings.Contains(entry.Name, "..") {
			return errors.New("invalid release entry path")
		}
		if !entry.Mode().IsRegular() {
			continue
		}
		switch filepath.Base(entry.Name) {
		case "tokenrouter.exe":
			selected = entry
		case "sub2api.exe":
			if selected == nil {
				selected = entry
			}
		}
	}
	if selected == nil {
		return errors.New("executable not found in ZIP")
	}
	if selected.UncompressedSize64 > maxDownloadSize {
		return errors.New("executable exceeds size limit")
	}
	r, err := selected.Open()
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	return writeExecutable(r, destPath)
}

// Tar is sequential: retain a legacy candidate until a current one is found.
func extractTarBinary(tr *tar.Reader, destPath string) error {
	legacy := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			if legacy {
				return nil
			}
			return errors.New("executable not found in tar archive")
		}
		if err != nil {
			return err
		}
		if strings.Contains(hdr.Name, "..") {
			return errors.New("invalid release entry path")
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base := filepath.Base(hdr.Name)
		switch base {
		case "tokenrouter", "tokenrouter.exe", "sub2api", "sub2api.exe":
			if hdr.Size > maxDownloadSize {
				return errors.New("executable exceeds size limit")
			}
			if err := writeExecutable(tr, destPath); err != nil {
				return err
			}
			if base == "tokenrouter" || base == "tokenrouter.exe" {
				return nil
			}
			legacy = true
		}
	}
}

// Reading through EOF verifies ZIP CRCs, including entries exactly at the cap.
func writeExecutable(r io.Reader, destPath string) error {
	out, err := os.Create(destPath)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(out, io.LimitReader(r, maxDownloadSize+1))
	if err := errors.Join(copyErr, out.Close()); err != nil {
		return err
	}
	if n == 0 || n > maxDownloadSize {
		return fmt.Errorf("invalid executable size: %d", n)
	}
	return nil
}
