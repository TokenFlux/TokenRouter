package maintenance

import (
	"context"

	"github.com/TokenFlux/TokenRouter/internal/ops"
	infraerrors "github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// update.go selects release assets for updates and requested rollbacks, then
// delegates binary installation.
// Installing a selected version depends on available update or rollback candidates.
// The service delegates release selection to the shared query object, then passes
// only the selected asset metadata to its installer. Local previous-binary rollback
// is a separate installer operation that performs no release-candidate lookup.

// Only a successful release lookup can establish that no update is needed.
var (
	ErrNoUpdateAvailable         = infraerrors.Conflict("ALREADY_UP_TO_DATE", "no update available; current version is latest")
	ErrReleaseInfoUnavailable    = infraerrors.New(infraerrors.CategoryBadGateway, "RELEASE_INFO_UNAVAILABLE", "Could not verify the latest release. Check GitHub access and try again.")
	ErrContainerUpdate           = infraerrors.Conflict("RELEASE_CONTAINER_MANAGED", "Update or roll back the container image instead of replacing the running binary.")
	ErrRollbackVersionNotAllowed = infraerrors.BadRequest("ROLLBACK_VERSION_NOT_ALLOWED", "version is not in the allowed rollback list")
)

// ReleaseQueries provides current update information and eligible rollback release selection.
type ReleaseQueries interface {
	// FetchLatestRelease never returns a display fallback after a failed lookup.
	FetchLatestRelease(context.Context) (*ops.UpdateInfo, error)
	// CheckUpdate returns a nonnil comparison view on success. HasUpdate records
	// version ordering independently of ReleaseInfo presence; the shared query can
	// accept cached data with absent metadata. Force controls the initial cache
	// read, and a remote failure can still return a cached view with its warning.
	CheckUpdate(context.Context, bool) (*ops.UpdateInfo, error)
	// ListRollbackVersions returns display metadata for the allowed rollback choices.
	// Selection belongs to the query implementation, keeping the UI's choices and
	// RollbackToVersion's candidate lookup aligned with that same release policy.
	ListRollbackVersions(context.Context) ([]ops.RollbackVersion, error)
	// FetchRollbackCandidates returns eligible nonnil release records for rollback lookup.
	// The shared query filters stable versions older than the running version and
	// bounds its newest-first result to the allowed recent candidate count.
	FetchRollbackCandidates(context.Context) ([]*ops.GitHubRelease, error)
}

// Installer applies selected binary assets or restores the locally retained previous executable.
type Installer interface {
	// Apply installs an appropriate binary from the supplied release assets under ctx.
	// The technical installer owns download, optional checksum verification, extraction,
	// replacement, and compensation; errors return before maintenance reports completion.
	//
	// The binary adapter checks cancellation before replacing the executable, then
	// completes replacement or attempts restoration of its backup on failure. Success
	// means the selected binary is in place, while an error can include a failed
	// compensation outcome that the caller must inspect before requesting restart.
	Apply(context.Context, []ops.Asset) error
	// Rollback restores the installer-held previous executable and returns any failure.
	// It has no context parameter, so maintenance checks cancellation before invoking
	// it and leaves an already started local replacement to the installer.
	Rollback() error
}

// UpdateService checks release eligibility and delegates installation to the injected installer.
type UpdateService struct {
	// ReleaseQueries is the supplied shared query instance. Its embedded methods
	// provide the same candidate and update reads used by installation decisions here.
	ReleaseQueries
	installer Installer // only set for binary installations
	container bool      // deployment policy, independent of build provenance
}

// NewUpdateService retains the supplied nonnil release-query and installer
// dependencies without starting maintenance work. Release queries remain embedded,
// so callers also use that instance for update and rollback display information.
func NewUpdateService(query ReleaseQueries, installer Installer) *UpdateService {
	return &UpdateService{ReleaseQueries: query, installer: installer}
}

// NewContainerUpdateService keeps version discovery available without binding
// a filesystem installer to an image-managed deployment.
func NewContainerUpdateService(query ReleaseQueries) *UpdateService {
	return &UpdateService{ReleaseQueries: query, container: true}
}

// CheckUpdate attaches local deployment policy after the shared cache read.
func (s *UpdateService) CheckUpdate(ctx context.Context, force bool) (*ops.UpdateInfo, error) {
	info, err := s.ReleaseQueries.CheckUpdate(ctx, force)
	if err != nil || info == nil {
		return info, err
	}
	view := *info
	view.Container = s.container
	return &view, nil
}

// Rollback restores the local backup only for binary installations.
func (s *UpdateService) Rollback() error {
	if s.container {
		return ErrContainerUpdate
	}
	return s.installer.Rollback()
}

// PerformUpdate must not install a stale release or report an outage as success.
func (s *UpdateService) PerformUpdate(ctx context.Context) error {
	if s.container {
		return ErrContainerUpdate
	}
	info, err := s.FetchLatestRelease(ctx)
	if err != nil {
		return ErrReleaseInfoUnavailable.WithCause(err)
	}
	if info == nil || info.ReleaseInfo == nil {
		return ErrReleaseInfoUnavailable
	}
	if !info.HasUpdate {
		return ErrNoUpdateAvailable
	}
	return s.installer.Apply(ctx, info.ReleaseInfo.Assets)
}

// RollbackToVersion installs assets from a requested normalized version only when
// that version appears in the query's current rollback candidates. Invalid or
// unmatched targets return ErrRollbackVersionNotAllowed before installation; supported
// prefixes and version validation come from ops.NormalizeRollbackVersion.
func (s *UpdateService) RollbackToVersion(ctx context.Context, version string) error {
	if s.container {
		return ErrContainerUpdate
	}
	target, ok := ops.NormalizeRollbackVersion(version)
	if !ok {
		return ErrRollbackVersionNotAllowed
	}

	releases, err := s.fetchRollbackCandidates(ctx)
	if err != nil {
		return err
	}

	var match *ops.GitHubRelease
	for _, r := range releases {
		// Candidate tags use the same normalizer as the requested target. An unusable
		// tag produces an empty candidate and cannot match the already validated nonempty target.
		candidateVersion, _ := ops.NormalizeRollbackVersion(r.TagName)
		if candidateVersion == target {
			match = r
			break
		}
	}
	if match == nil {
		return ErrRollbackVersionNotAllowed
	}

	assets := make([]ops.Asset, len(match.Assets))
	for i, a := range match.Assets {
		assets[i] = ops.Asset{
			Name:        a.Name,
			DownloadURL: a.BrowserDownloadURL,
			Size:        a.Size,
		}
	}

	return s.installer.Apply(ctx, assets)
}

// fetchRollbackCandidates returns the retained query instance's allowed release records.
func (s *UpdateService) fetchRollbackCandidates(ctx context.Context) ([]*ops.GitHubRelease, error) {
	return s.FetchRollbackCandidates(ctx)
}
